import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

function loadRunInterrupt() {
  const src = readFileSync(new URL('../entry/src/main/ets/pages/IndexRouteHelpers.ets', import.meta.url), 'utf8');
  const start = src.indexOf('export async function runInterruptSessionFromWorkbench(');
  const end = src.indexOf('export interface IndexXiaoYiRouteHost', start);
  assert.ok(start >= 0 && end > start, 'runInterruptSessionFromWorkbench must exist in IndexRouteHelpers.ets');
  const body = stripTypeScriptTypes(src.slice(start, end).replace('export ', ''));
  const toasts = [];
  const toastCenter = {
    show(msg, tone) { toasts.push(['show', msg, tone]); },
    error(msg) { toasts.push(['error', msg]); }
  };
  const Wire = { payload() { return {}; } };
  const tr = (k) => k;
  const trError = (k) => k;
  const fn = new Function('toastCenter', 'Wire', 'tr', 'trError', body + '\nreturn runInterruptSessionFromWorkbench;')(
    toastCenter, Wire, tr, trError
  );
  return { fn, toasts };
}

function makeModel(overrides = {}) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const calls = [];
  const reported = [];
  const model = {
    profile: { id: 'hub-a', manager: 'mgr-1' },
    connected: true,
    error: '',
    selected: { key: () => 'other-row' },
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    canInterruptSession: () => true,
    canStop: () => false,
    operationBlocked: () => false,
    repo: () => ({
      call: async (path, method, body, op, admit) => {
        calls.push({ path, method, admitResult: admit ? admit() : true });
        if (overrides.onCall) return await overrides.onCall(path, admit);
        return {};
      }
    }),
    refresh: async () => {
      if (overrides.onRefresh) return await overrides.onRefresh();
    },
    stop: async (admit) => {
      if (overrides.onStop) return await overrides.onStop(admit);
      return true;
    },
    viewFor: async (row) => {
      if (overrides.onViewFor) return await overrides.onViewFor(row);
      return model;
    },
    reportError: (err) => {
      reported.push(err?.message || String(err));
      model.error = err?.message || 'failed';
    },
    switchScope(nextScope) {
      gen++;
      scope = nextScope;
    },
    calls,
    reported,
    ...overrides
  };
  return model;
}

function makeRow(overrides = {}) {
  return {
    kind: 'session',
    id: 's1',
    session: 's1',
    machine: 'm1',
    group: 'hub-a',
    manager: '',
    key: () => 'm1/s1',
    ...overrides
  };
}

function makeRng(seed) {
  let state = seed >>> 0;
  return () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state / 0x100000000;
  };
}

test('runInterruptSessionFromWorkbench suppresses stale error/toast when Hub switches during in-flight interrupt or viewFor', async () => {
  // Case 1: repo().call rejects AFTER scope switch -> must NOT reportError or show error toast
  const { fn, toasts } = loadRunInterrupt();
  let rejectCall;
  const model = makeModel({
    onCall: () => new Promise((_, reject) => { rejectCall = reject; })
  });
  let busy = '';
  const pending = fn(model, makeRow(), () => busy, (k) => { busy = k; });
  await Promise.resolve();
  assert.equal(busy, 'm1/s1');
  model.switchScope('hub-b:mgr-2');
  rejectCall(new Error('network_reset'));
  await pending;
  assert.equal(busy, '');
  assert.deepEqual(model.reported, [], 'stale interrupt failure must not call owner.reportError after scope switch');
  assert.deepEqual(toasts, [], 'stale interrupt failure must not emit error toast after scope switch');

  // Case 2: root model switches Hub while model.viewFor(row) is resolving -> must NOT dispatch /interrupt on stale owner
  const { fn: fn2, toasts: toasts2 } = loadRunInterrupt();
  const childOwner = makeModel({ profile: { id: 'hub-a', manager: 'mgr-sub' } });
  let resolveViewFor;
  const rootModel = makeModel({
    onViewFor: () => new Promise((resolve) => { resolveViewFor = resolve; })
  });
  let busy2 = '';
  const p2 = fn2(rootModel, makeRow({ manager: 'mgr-sub' }), () => busy2, (k) => { busy2 = k; });
  await Promise.resolve();
  rootModel.switchScope('hub-b:mgr-other');
  resolveViewFor(childOwner);
  await p2;
  assert.equal(busy2, '');
  assert.equal(childOwner.calls.length, 0, 'interrupt must not fire after root model switched scope during viewFor');
  assert.deepEqual(toasts2, []);
});

test('seeded interleaving: scope switches at viewFor/call/refresh boundaries never leak stale errors, toasts, or busy keys', async () => {
  for (let seed = 1; seed <= 64; seed++) {
    const rng = makeRng(seed);
    const switchAt = Math.floor(rng() * 3); // 0=during viewFor, 1=during call, 2=during refresh
    const failAt = rng() < 0.65;
    const remoteOwner = rng() < 0.5;
    const { fn, toasts } = loadRunInterrupt();
    const child = makeModel({
      onCall: async () => {
        if (switchAt === 1) root.switchScope(`hub-next-${seed}`);
        if (failAt && switchAt === 1) throw new Error('call_err');
      },
      onRefresh: async () => {
        if (switchAt === 2) root.switchScope(`hub-next-${seed}`);
        if (failAt && switchAt === 2) throw new Error('refresh_err');
      }
    });
    const root = makeModel({
      onViewFor: async () => {
        if (switchAt === 0) root.switchScope(`hub-next-${seed}`);
        if (failAt && switchAt === 0) throw new Error('viewfor_err');
        return child;
      },
      onCall: async () => {
        if (switchAt === 1) root.switchScope(`hub-next-${seed}`);
        if (failAt && switchAt === 1) throw new Error('call_err');
      },
      onRefresh: async () => {
        if (switchAt === 2) root.switchScope(`hub-next-${seed}`);
        if (failAt && switchAt === 2) throw new Error('refresh_err');
      }
    });
    let busy = '';
    const row = makeRow(remoteOwner ? { manager: 'mgr-child' } : {});
    await fn(root, row, () => busy, (k) => { busy = k; });
    assert.equal(busy, '', `seed=${seed} busy key must always clear`);
    if (switchAt === 0 && remoteOwner) {
      assert.equal(child.calls.length, 0, `seed=${seed} must not send interrupt after viewFor scope switch`);
    }
    if (switchAt !== 0 || remoteOwner) {
      assert.deepEqual(root.reported, [], `seed=${seed} must not report stale error on root`);
      assert.deepEqual(child.reported, [], `seed=${seed} must not report stale error on child`);
      assert.deepEqual(toasts, [], `seed=${seed} must not emit stale toast`);
    }
  }
});
