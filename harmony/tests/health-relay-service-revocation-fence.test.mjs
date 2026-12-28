import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier.startsWith('./') && !specifier.endsWith('.ts') && !specifier.endsWith('.mjs') && context.parentURL?.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return nextResolve(specifier, context);
  }
});

const { HealthRelayService } = await import('../entry/src/main/ets/core/HealthRelayService.ts');

const NOW = 1_765_000_000_000;

function makeOrigin(overrides = {}) {
  return {
    version: 1,
    operation: 'device_relay_call',
    channel: 'health.v1',
    account_key: 'acct-1',
    manager_id: 'mgr-1',
    device_id: 'dev-1',
    installation_id: 'inst-1',
    installation_generation: 1,
    issued_at_ms: NOW,
    expires_at_ms: NOW + 60_000,
    ...overrides
  };
}

function makeRow(id, endMs) {
  return { id, endMs, source: 'watch', value: { id, type: 'steps', value: 42 } };
}

function makeRng(seed) {
  let state = seed >>> 0;
  return () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state / 0x100000000;
  };
}

test('HealthRelayService rejects reads cancelled during cache.remember and blocks stale writes across clearAccount/clearInstallation', async () => {
  // Case 1: cancellation flips while cache.remember is in flight -> must reject cancelled (never return rows or commit cursors)
  let cancelled = false;
  const source1 = {
    async capabilities() { return { permission: 'granted', availability: 'ready', types: [] }; },
    async read() { return { rows: [makeRow('r1', NOW - 1000)], snapshotAtMs: NOW }; }
  };
  const cache1 = {
    remembered: 0,
    async remember() {
      this.remembered++;
      cancelled = true;
    },
    async clearInstallation() {},
    async clearAccount() {}
  };
  const svc1 = new HealthRelayService(source1, cache1, () => NOW);
  await assert.rejects(
    () => svc1.handle({ protocol_version: 1, op: 'records' }, makeOrigin(), () => cancelled),
    (err) => err.code === 'cancelled'
  );

  // Case 2: clearAccount() runs while source.read() is in flight -> must NOT call cache.remember() and must reject cancelled
  let releaseRead;
  const readGate = new Promise((r) => { releaseRead = r; });
  const source2 = {
    async capabilities() { return { permission: 'granted', availability: 'ready', types: [] }; },
    async read() {
      await readGate;
      return { rows: [makeRow('r2', NOW - 500)], snapshotAtMs: NOW };
    }
  };
  const cache2 = {
    remembered: 0,
    async remember() { this.remembered++; },
    async clearInstallation() {},
    async clearAccount() {}
  };
  const svc2 = new HealthRelayService(source2, cache2, () => NOW);
  const inFlight = svc2.handle({ protocol_version: 1, op: 'records' }, makeOrigin());
  await svc2.clearAccount('acct-1');
  releaseRead();
  await assert.rejects(() => inFlight, (err) => err.code === 'cancelled');
  assert.equal(cache2.remembered, 0, 'cleared account must not receive stale cache.remember writes');

  // Case 3: capabilities() cancelled while source.capabilities() is in flight -> must reject cancelled
  let capCancelled = false;
  const source3 = {
    async capabilities() {
      capCancelled = true;
      return { permission: 'granted', availability: 'ready', types: [] };
    },
    async read() { return { rows: [], snapshotAtMs: NOW }; }
  };
  const svc3 = new HealthRelayService(source3, undefined, () => NOW);
  await assert.rejects(
    () => svc3.handle({ protocol_version: 1, op: 'capabilities' }, makeOrigin(), () => capCancelled),
    (err) => err.code === 'cancelled'
  );
});

test('seeded interleaving: concurrent handle(), clearInstallation(), clearAccount(), and cancellation never resurrect stale cache or cursor state', async () => {
  const SEEDS = 64;
  for (let seed = 1; seed <= SEEDS; seed++) {
    const rng = makeRng(seed);
    const event = Math.floor(rng() * 3); // 0=clearAccount, 1=clearInstallation, 2=cancel
    const timing = Math.floor(rng() * 2); // 0=during source.read, 1=during cache.remember
    const origin = makeOrigin({ installation_id: `inst-${seed}` });
    let cancelled = false;
    let cacheWritesAfterInvalidation = 0;
    let invalidated = false;

    const triggerInvalidation = async (svc) => {
      invalidated = true;
      if (event === 0) await svc.clearAccount(origin.account_key);
      else if (event === 1) await svc.clearInstallation(origin);
      else cancelled = true;
    };

    let svc;
    const source = {
      async capabilities() { return { permission: 'granted', availability: 'ready', types: [] }; },
      async read() {
        if (timing === 0) await triggerInvalidation(svc);
        return { rows: [makeRow(`row-${seed}`, NOW - 1000)], snapshotAtMs: NOW };
      }
    };
    const cache = {
      async remember() {
        if (invalidated) cacheWritesAfterInvalidation++;
        if (timing === 1) await triggerInvalidation(svc);
      },
      async clearInstallation() {},
      async clearAccount() {}
    };
    svc = new HealthRelayService(source, cache, () => NOW);

    await assert.rejects(
      () => svc.handle({ protocol_version: 1, op: 'records' }, origin, () => cancelled),
      (err) => err.code === 'cancelled',
      `seed=${seed} event=${event} timing=${timing} must fail closed as cancelled`
    );
    assert.equal(
      cacheWritesAfterInvalidation,
      0,
      `seed=${seed} must not write cache after prior invalidation`
    );
  }
});
