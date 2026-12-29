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

const {
  DetachedWindowSyncHub,
  runForgetProfileLifecycle,
  runReconcileScopeLifecycle
} = await import('../entry/src/main/ets/core/DetachedWindowSync.ts');

function makeRng(seed) {
  let state = seed >>> 0;
  return () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state / 0x100000000;
  };
}

test('runForgetProfileLifecycle closes remaining subwindows and float window even when one closeTarget rejects', async () => {
  const hub = new DetachedWindowSyncHub();
  hub.publishMainSelection('scope-a', 'hub-a', 'm1', 's1', 'A', 0, 100);
  const attempted = [];
  let floatClosed = 0;

  await runForgetProfileLifecycle(
    hub,
    'hub-a',
    ['win-1', 'win-2', 'win-3'],
    true,
    () => {},
    () => true,
    async (win) => {
      attempted.push(win);
      if (win === 'win-1') throw new Error('window_already_destroyed');
    },
    () => true,
    async () => { floatClosed++; }
  );

  assert.deepEqual(attempted, ['win-1', 'win-2', 'win-3']);
  assert.equal(floatClosed, 1);
});

test('runReconcileScopeLifecycle continues closing remaining stale subwindows when an earlier closeTarget rejects', async () => {
  const hub = new DetachedWindowSyncHub();
  hub.publishMainSelection('scope-a', 'hub-a', 'm1', 's1', 'A', 0, 100);
  const attempted = [];

  await runReconcileScopeLifecycle(
    hub,
    'scope-b',
    'hub-b',
    true,
    ['stale-1', 'stale-2', 'stale-3'],
    () => {},
    () => true,
    async (win) => {
      attempted.push(win);
      if (win === 'stale-1') throw new Error('window_destroyed');
    },
    () => true
  );

  assert.deepEqual(attempted, ['stale-1', 'stale-2', 'stale-3']);
});

test('seeded interleaving: random closeTarget/closeFloat failures never abandon owned windows across forget or scope reconcile', async () => {
  for (let seed = 1; seed <= 64; seed++) {
    const rng = makeRng(seed);
    const hub = new DetachedWindowSyncHub();
    hub.publishMainSelection('scope-a', 'hub-a', 'm1', 's1', 'A', 0, 100);
    const count = 2 + Math.floor(rng() * 4);
    const targets = Array.from({ length: count }, (_, idx) => ({
      id: `w${idx}`,
      owned: rng() < 0.75,
      throws: rng() < 0.5
    }));
    const shouldCloseFloat = rng() < 0.8;
    const floatOwned = rng() < 0.8;
    const floatThrows = rng() < 0.5;
    const closedIds = [];
    let floatAttempts = 0;

    if (seed % 2 === 0) {
      await runForgetProfileLifecycle(
        hub,
        'hub-a',
        targets,
        shouldCloseFloat,
        () => {},
        (t) => t.owned,
        async (t) => {
          closedIds.push(t.id);
          await Promise.resolve();
          if (t.throws) throw new Error('teardown_err');
        },
        () => floatOwned,
        async () => {
          floatAttempts++;
          await Promise.resolve();
          if (floatThrows) throw new Error('float_err');
        }
      );
      assert.deepEqual(
        closedIds,
        targets.filter((t) => t.owned).map((t) => t.id),
        `seed=${seed} must attempt every owned target`
      );
      assert.equal(
        floatAttempts,
        shouldCloseFloat && floatOwned ? 1 : 0,
        `seed=${seed} must attempt float close iff owned`
      );
    } else {
      await runReconcileScopeLifecycle(
        hub,
        'scope-b',
        'hub-b',
        true,
        targets,
        () => {},
        (t) => t.owned,
        async (t) => {
          closedIds.push(t.id);
          await Promise.resolve();
          if (t.throws) throw new Error('reconcile_close_err');
        },
        () => true
      );
      assert.deepEqual(
        closedIds,
        targets.filter((t) => t.owned).map((t) => t.id),
        `seed=${seed} must attempt every stale target`
      );
    }
  }
});
