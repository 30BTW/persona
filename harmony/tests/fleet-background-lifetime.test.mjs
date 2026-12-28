import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { setImmediate as nextTurn } from 'node:timers/promises';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import {
  FLEET_LIVE_VIEW_ID as FLEET, RECORDING_LIVE_VIEW_ID as RECORDING, LIVE_VIEW_BACKGROUND_GRACE_MS as GRACE
} from '../entry/src/main/ets/core/FleetLiveState.ts';

// Only replace device APIs. Track the effect at IPC completion independently of the
// client's own active flags: rejecting a late promise cannot undo a published card.
const kit = {
  LayoutType: { LAYOUT_TYPE_CUSTOM: 100 }, ExtensionType: {}, LineType: {}, IndicatorType: {},
  CapsuleType: {}, LifeCycleMode: {}, isLiveViewEnabled: async () => true,
  startLiveView(view) { return this.submit('start', view); },
  updateLiveView(view) { return this.submit('update', view); },
  stopLiveView(view) { return this.submit('stop', view); }
};
globalThis.__liveWindowKit = kit;
const kits = new Map([
  ['@kit.AbilityKit', "export const common = {}, bundleManager = { BundleFlag: {}, getBundleInfoForSelfSync: () => ({ name: 'test' }) }, " +
    "wantAgent = { OperationType: {}, WantAgentFlags: {}, getWantAgent: async info => info.wants[0] };"],
  ['@kit.LiveViewKit', 'export const liveViewManager = globalThis.__liveWindowKit;'],
  ['../design/Strings', 'export const tr = key => key;']
]);
registerHooks({
  resolve(name, context, next) {
    if (kits.has(name)) return { url: 'live-window:' + name, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && name.startsWith('.')) {
      return resolveArkTSImport(name, context.parentURL);
    }
    return next(name, context);
  },
  load(url, context, next) {
    if (url.startsWith('live-window:')) return { format: 'module', shortCircuit: true, source: kits.get(url.slice(12)) };
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source, { mode: 'transform' }) };
  }
});
const { NativeLiveView } = await import('../entry/src/main/ets/platform/NativeLiveView.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

const START = 1_800_000_000_000;
const first = { id: 'A', manager: 'one' };
const tick = async (t, ms) => { t.mock.timers.tick(ms); await nextTurn(); };
async function rig(t, grace = GRACE, start = true) {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: START });
  const live = new NativeLiveView();
  live.enabled = live.lockDetails = true;
  live.setBackgroundGraceMs(grace);
  const shown = new Map(), events = [];
  let gate, failures = [], partialStart = false;
  kit.submit = async (method, view) => {
    const id = view.id;
    if (id === FLEET) events.push({ method, at: Date.now() - START });
    if (gate && method === gate.method && id === FLEET) {
      const hold = gate;
      gate = undefined;
      hold.entered.resolve();
      await hold.release.promise;
    }
    if (id === FLEET && method === 'start' && partialStart) {
      partialStart = false;
      shown.set(id, view);
      return { resultCode: 4 };
    }
    if (id === FLEET && method === 'stop' && failures.length) {
      const mode = failures.shift();
      if (mode === 'throw') throw new Error('temporarily unavailable');
      if (mode === 'partial') shown.delete(id);
      return { resultCode: 4 };
    }
    if (method === 'update' && !shown.has(id)) throw Object.assign(new Error('expired'), { code: 1003500009 });
    if (method === 'start' && shown.has(id)) throw Object.assign(new Error('exists'), { code: 1003500006 });
    if (method === 'stop') shown.delete(id);
    else shown.set(id, view);
    return { resultCode: 0 };
  };
  t.after(async () => {
    gate?.release.resolve();
    failures = [];
    await live.setEnabled(false);
  });
  const send = (n, profile = first) => live.receiveFleetEvent({ profile }, {
    fleet: { phase: 'working', working: n, items: [{ id: 'mac/session', kind: 'working', title: 'title-' + n }] }
  });
  const local = n => live.syncFromModel({
    profile: first, machineName: id => id, assistantReplyWorking: () => false,
    sessions: [ResourceRow.from({ id: 'session', machine_id: 'mac', state: 'working', title: 'fallback-' + n }, 'session')]
  });
  if (start) {
    await send(1);
    assert.match(JSON.stringify(shown.get(FLEET)), /title-1/);
  }
  return {
    live, events, shown, send, local,
    operations: () => events.map(e => e.method),
    fail(...modes) { failures.push(...modes); },
    partialStart() { partialStart = true; },
    pause(method) {
      const entered = Promise.withResolvers(), release = Promise.withResolvers();
      gate = { method, entered, release };
      return { entered: entered.promise, release: release.resolve };
    }
  };
}

for (const source of ['identical frame', 'changed frame', 'catalog fallback', 'privacy change', 'preview', 'partial stop']) {
  test('R41 no-push expiry owns the retry despite a later ' + source, async t => {
    const grace = source === 'identical frame' ? 0 : GRACE;
    const { live, fail, send, local, shown, operations } = await rig(t, grace);
    fail(source === 'catalog fallback' ? 'throw' : source === 'partial stop' ? 'partial' : 'nonzero');
    live.setForeground(false, false, false);
    await tick(t, grace);
    assert.deepEqual(operations(), ['start', 'stop']);
    await tick(t, 500);
    if (source === 'privacy change') await live.setLockDetails(false);
    else if (source === 'catalog fallback') await local(2);
    else if (source === 'preview') await live.publishSample('needsYou');
    else await send(source === 'changed frame' ? 2 : 1);
    await tick(t, 4500);
    assert.deepEqual({ operations: operations(), visible: shown.has(FLEET), active: live.active },
      { operations: ['start', 'stop', 'stop'], visible: false, active: false });
  });
}

test('R41 Fleet traffic during a late rejected stop cannot replace the stop revision', async t => {
  const { live, fail, pause, send, shown, operations } = await rig(t);
  const stop = pause('stop');
  fail('nonzero');
  live.setForeground(false, false, false);
  await tick(t, GRACE);
  await stop.entered;
  const pending = Promise.all([send(2), send(3)]);
  stop.release();
  await pending;
  await nextTurn();
  await tick(t, 5000);
  assert.deepEqual({ operations: operations(), visible: shown.has(FLEET) },
    { operations: ['start', 'stop', 'stop'], visible: false });
});

test('R41 background repeats and voice frames preserve the original deadline and retry backoff', async t => {
  const { live, fail, send, events, shown } = await rig(t);
  fail('throw', 'nonzero');
  live.setForeground(false, false, false);
  await tick(t, GRACE - 1);
  live.setForeground(false, false, false);
  await send(2);
  assert.match(JSON.stringify(shown.get(FLEET)), /title-2/, 'during grace Fleet still updates');
  await tick(t, 1);
  live.setForeground(false, false, false);
  await send(3);
  await tick(t, 5000);
  await send(4);
  await tick(t, 10000);
  assert.deepEqual(events.map(event => [event.method, event.at]), [
    ['start', 0], ['update', GRACE - 1], ['stop', GRACE], ['stop', GRACE + 5000], ['stop', GRACE + 15000]
  ]);
  assert.equal(shown.has(FLEET), false);
});

for (const profile of [{ id: 'B', manager: 'one' }, { id: 'A', manager: 'two' }]) {
  test('R41 switching to ' + profile.id + '/' + profile.manager + ' cannot inherit another background grace', async t => {
    const { live, fail, send, shown, operations } = await rig(t);
    fail('nonzero');
    live.setForeground(false, false, false);
    await tick(t, 1000);
    await send(2, profile);
    await send(3);
    await tick(t, 5000);
    assert.deepEqual({ operations: operations(), visible: shown.has(FLEET) },
      { operations: ['start', 'stop', 'stop'], visible: false });
    live.setForeground(true);
    await send(4, profile);
    assert.match(JSON.stringify(shown.get(FLEET)), /title-4/);
  });
}

for (const policy of ['foreground', 'push', 'demo']) {
  test('R41 switching to ' + policy + ' before expiry cancels only the old grace', async t => {
    const { live, send, shown, operations } = await rig(t);
    live.setForeground(false, false, false);
    await tick(t, GRACE - 1);
    live.setForeground(policy === 'foreground', policy === 'push', policy === 'demo');
    await tick(t, GRACE + 1);
    await send(2);
    assert.deepEqual(operations(), ['start', 'update']);
    assert.match(JSON.stringify(shown.get(FLEET)), /title-2/);
    live.setForeground(false, false, false);
    await tick(t, GRACE);
    assert.equal(shown.has(FLEET), false);
  });
}

test('R41 foreground takes over after a failed background stop without a late retry deleting the new title', async t => {
  const { live, send, shown, fail } = await rig(t);
  fail('nonzero');
  live.setForeground(false, false, false);
  await tick(t, GRACE);
  live.setForeground(true);
  await send(2);
  await tick(t, 75000);
  assert.match(JSON.stringify(shown.get(FLEET)), /title-2/);
});

test('R41 a failed scoped stop remains authoritative when background begins afterwards', async t => {
  const { live, send, fail, operations, shown } = await rig(t);
  fail('nonzero');
  await live.stopNow('A');
  live.setForeground(false, false, false);
  await send(2, { id: 'B', manager: 'one' });
  await tick(t, 5000);
  assert.deepEqual({ operations: operations(), visible: shown.has(FLEET) },
    { operations: ['start', 'stop', 'stop'], visible: false });
});
test('R41 a slow start crossing background expiry is stopped after completion and recording survives', async t => {
  const { live, send, pause, operations, shown } = await rig(t, GRACE, false);
  await live.startOrUpdateRecording({ phase: 'recording', recordingId: 'r', topic: 'Meeting',
    statusText: '', startedAtMs: START, elapsedMs: 0, participantMode: false });
  const start = pause('start');
  const earlier = send(1);
  await start.entered;
  live.setForeground(false, false, false);
  await tick(t, GRACE);
  const later = send(2);
  start.release();
  await Promise.all([earlier, later]);
  await nextTurn();
  assert.deepEqual(operations(), ['start', 'stop']);
  assert.equal(shown.has(FLEET), false);
  assert.equal(shown.has(RECORDING), true);
});

test('R41 a pending capability lookup cannot dispatch a first start after backgrounding', async t => {
  const { live, send, operations } = await rig(t, GRACE, false);
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  const original = kit.isLiveViewEnabled;
  kit.isLiveViewEnabled = async () => { entered.resolve(); await release.promise; return true; };
  t.after(() => { kit.isLiveViewEnabled = original; });
  const publish = send(1);
  await entered.promise;
  live.setForeground(false, false, false);
  release.resolve();
  await publish;
  await tick(t, GRACE);
  assert.deepEqual(operations(), []);
});

test('R41 a partial start crossing into grace keeps the compensating stop ahead of more frames', async t => {
  const { live, send, operations, shown, pause, partialStart, fail } = await rig(t, GRACE, false);
  const start = pause('start');
  partialStart();
  fail('nonzero', 'nonzero');
  const earlier = send(1);
  await start.entered;
  live.setForeground(false, false, false);
  start.release();
  await earlier;
  await nextTurn();
  await send(2);
  await tick(t, 5000);
  await tick(t, 10000);
  assert.deepEqual({ operations: operations(), visible: shown.has(FLEET), active: live.active },
    { operations: ['start', 'stop', 'stop', 'stop'], visible: false, active: false });
});

test('R41 a frame delivered before the overdue timer still observes the deadline', async t => {
  const { live, send, operations, shown } = await rig(t);
  live.setForeground(false, false, false);
  t.mock.timers.setTime(START + GRACE + 1);
  await send(2);
  await tick(t, 0);
  assert.deepEqual({ operations: operations(), visible: shown.has(FLEET) },
    { operations: ['start', 'stop'], visible: false });
});

test('R41 an in-flight compensating stop cannot be superseded by a push-backed background frame', async t => {
  const { live, send, operations, shown, pause, partialStart, fail } = await rig(t, GRACE, false);
  const stop = pause('stop');
  partialStart();
  fail('nonzero');
  const earlier = send(1);
  await stop.entered;
  live.setForeground(false, true, false);
  const later = send(2);
  stop.release();
  await Promise.all([earlier, later]);
  await nextTurn();
  await tick(t, 5000);
  assert.deepEqual({ operations: operations(), visible: shown.has(FLEET) },
    { operations: ['start', 'stop', 'stop'], visible: false });
});

test('R41 failed partial-start cleanup under push-backed background privacy revocation retries and removes sensitive card', async t => {
  const { live, send, operations, shown, pause, partialStart, fail } = await rig(t, GRACE, false);
  const start = pause('start');
  partialStart();
  fail('nonzero', 'nonzero');
  const earlier = send(1);
  await start.entered;
  // Enter push-backed background and revoke lock-screen details while detailed start is in flight.
  live.setForeground(false, true, false);
  const privacy = live.setLockDetails(false);
  start.release();
  await Promise.all([earlier, privacy]);
  await nextTurn();
  // Compensating stop failed on first two tries; backoff retry must still run and remove the exposed card!
  await tick(t, 5000);
  await tick(t, 10000);
  assert.equal(shown.has(FLEET), false, 'sensitive card must not linger after failed partial-start cleanup + privacy revocation');
  assert.equal(live.active, false);
  assert.ok(operations().filter(m => m === 'stop').length >= 2, 'compensating stop and retry must execute');
});

function fleetRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (s + 0x6D2B79F5) >>> 0;
    let r = Math.imul(s ^ (s >>> 15), 1 | s);
    r = (r + Math.imul(r ^ (r >>> 7), 61 | r)) ^ r;
    return ((r ^ (r >>> 14)) >>> 0) / 4294967296;
  };
}

test('R41 64-seed background fleet retirement and fail-closed privacy model', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: START });
  const coverage = {
    bgRetiredBlocked: 0,
    privacyFailClosedStops: 0,
    hubSwitchesInBg: 0,
    foregroundRecoveries: 0,
    partialStartOrUpdate: 0,
    explicitStops: 0
  };

  for (let seed = 1; seed <= 64; seed++) {
    const rng = fleetRng(seed * 6151 + 29);
    const live = new NativeLiveView();
    live.enabled = true;
    live.lockDetails = true;
    live.setBackgroundGraceMs(GRACE);
    const shown = new Map();
    const events = [];
    let nextFailure = '';

    kit.submit = async (method, view) => {
      const id = view.id;
      if (id === FLEET) events.push({ method, payload: JSON.stringify(view) });
      if (id === FLEET && nextFailure) {
        const mode = nextFailure;
        nextFailure = '';
        if (mode === 'partial' && method !== 'stop') {
          shown.set(id, view);
          return { resultCode: 4 };
        }
        if (mode === 'throw') throw new Error('ipc_unavailable');
        return { resultCode: 4 };
      }
      if (method === 'update' && !shown.has(id)) throw Object.assign(new Error('expired'), { code: 1003500009 });
      if (method === 'start' && shown.has(id)) throw Object.assign(new Error('exists'), { code: 1003500006 });
      if (method === 'stop') shown.delete(id);
      else shown.set(id, view);
      return { resultCode: 0 };
    };

    const sendFrame = (n, profile = first) => live.receiveFleetEvent({ profile }, {
      fleet: { phase: 'working', working: n, items: [{ id: 'mac/session', kind: 'working', title: 'secret-title-' + n }] }
    });

    let seq = 0;
    let foreground = true;
    let push = true;
    let demo = false;
    let lockDetails = true;
    let retiredInBg = false;
    let activeBgProfile = first;

    if (seed % 2 === 0) {
      await sendFrame(++seq, first);
    }

    for (let step = 0; step < 18; step++) {
      const roll = rng();
      if (roll < 0.28) {
        // Fleet event (sometimes on secondary Hub, sometimes with partial/failing IPC)
        const prof = rng() < 0.25 ? { id: 'B', manager: 'one' } : first;
        if (!foreground && prof.id !== activeBgProfile.id) coverage.hubSwitchesInBg++;
        const opsBefore = events.length;
        if (rng() < 0.22) {
          nextFailure = rng() < 0.5 ? 'partial' : 'nonzero';
          coverage.partialStartOrUpdate++;
        }
        await sendFrame(++seq, prof);
        if (retiredInBg) {
          const added = events.slice(opsBefore).filter(e => e.method === 'start' || e.method === 'update');
          assert.deepEqual(added, [], `seed ${seed} step ${step}: background retirement must block start/update`);
          coverage.bgRetiredBlocked++;
        }
        if (!foreground && prof.id !== activeBgProfile.id) retiredInBg = true;
      } else if (roll < 0.48) {
        // Foreground / background policy transition
        if (foreground) {
          foreground = false;
          push = rng() < 0.4;
          demo = false;
          activeBgProfile = { id: live.ownerProfile || first.id, manager: live.ownerManager || first.manager };
          const hadSurface = live.active || live.fleetSurface.outstanding;
          const wasRetiring = live.fleetSurface.retiring;
          live.setForeground(false, push, demo);
          if (!hadSurface || wasRetiring) retiredInBg = true;
        } else if (rng() < 0.5) {
          foreground = true;
          retiredInBg = false;
          live.setForeground(true);
          coverage.foregroundRecoveries++;
        } else {
          // Repeated background callback must never undo retirement
          live.setForeground(false, rng() < 0.5, false);
        }
      } else if (roll < 0.66) {
        // Lockscreen privacy toggle (inject update failure on downgrade and assert fail-closed IMMEDIATELY)
        lockDetails = !lockDetails;
        const wasDisclosed = shown.has(FLEET) && /secret-title-/.test(JSON.stringify(shown.get(FLEET)));
        const opsBefore = events.length;
        let injectedFault = false;
        if (!lockDetails && wasDisclosed && rng() < 0.75) {
          nextFailure = rng() < 0.5 ? 'partial' : 'throw';
          injectedFault = true;
        }
        await live.setLockDetails(lockDetails);
        if (!lockDetails) {
          const stoppedNow = events.slice(opsBefore).some(e => e.method === 'stop');
          if (injectedFault && stoppedNow) coverage.privacyFailClosedStops++;
          // Immediate post-downgrade fail-closed invariant: never leave sensitive title exposed
          // without an active stop-retry barrier already armed!
          if (shown.has(FLEET) && /secret-title-/.test(JSON.stringify(shown.get(FLEET)))) {
            assert.equal(live.fleetSurface.retiring, true,
              `seed ${seed} step ${step}: sensitive title left visible after setLockDetails(false) without active stop retry`);
          }
        }
      } else if (roll < 0.78) {
        // Explicit stopNow (scoped or global), sometimes failing first stop IPC
        if (rng() < 0.4) nextFailure = 'nonzero';
        await live.stopNow(rng() < 0.5 ? 'A' : '');
        if (!foreground) retiredInBg = true;
        coverage.explicitStops++;
      } else if (roll < 0.86) {
        // Preview sample (must never fire while retired in background)
        const opsBefore = events.length;
        await live.publishSample('needsYou');
        if (retiredInBg) {
          const added = events.slice(opsBefore).filter(e => e.method === 'start' || e.method === 'update');
          assert.deepEqual(added, [], `seed ${seed} step ${step}: publishSample must not bypass background retirement`);
        }
      } else {
        // Advance clock (grace expiry / stop retry backoff)
        const delta = rng() < 0.5 ? GRACE + 1 : 5000;
        await tick(t, delta);
        if (!foreground && !push && !demo && delta >= GRACE) retiredInBg = true;
      }
    }

    // Quiescence: clear fault injection and drain all grace/retry/end timers.
    nextFailure = '';
    for (let i = 0; i < 6; i++) await tick(t, 60_000);

    // Post-quiescence invariants:
    if (!lockDetails && shown.has(FLEET)) {
      const visiblePayload = JSON.stringify(shown.get(FLEET));
      assert.doesNotMatch(visiblePayload, /secret-title-/,
        `seed ${seed}: sensitive title leaked on lockscreen while lockDetails=false`);
    }
    if (!foreground && (!push && !demo || retiredInBg)) {
      assert.equal(shown.has(FLEET), false, `seed ${seed}: retired/no-push background surface must be removed`);
      assert.equal(live.active, false, `seed ${seed}: live.active must be false after background retirement`);
    }
    assert.equal(live.active, shown.has(FLEET), `seed ${seed}: live.active must match native visibility at quiescence`);

    await live.setEnabled(false);
    for (let i = 0; i < 4; i++) await tick(t, 60_000);
    assert.equal(shown.has(FLEET), false, `seed ${seed}: setEnabled(false) must remove native card`);
  }

  for (const [metric, count] of Object.entries(coverage)) {
    assert.ok(count > 0, `anti-vacuity: expected ${metric} > 0 across 64 seeds, got ${count}`);
  }
});
