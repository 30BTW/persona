import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { existsSync, readFileSync } from 'node:fs';

const state = {
  granted: true,
  requests: 0,
  published: [],
  wants: [],
  cancelled: 0,
  cancelledIds: [],
  wantImpl: null,
  publishImpl: null,
  cancelError: null
};
globalThis.__nnFenceTest = state;

registerHooks({
  resolve(specifier, context, next) {
    if (
      specifier.endsWith('/core/StorageOwnership') ||
      specifier.endsWith('/core/NotificationSettings') ||
      specifier.endsWith('/core/MeetingGuard') ||
      specifier === './BundleInfoCache'
    ) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (specifier === '@kit.NotificationKit') return { url: 'nn-fence:notifications', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'nn-fence:ability', shortCircuit: true };
    if (specifier.endsWith('/design/Strings')) return { url: 'nn-fence:strings', shortCircuit: true };
    if ((context.parentURL?.endsWith('.ets') || context.parentURL?.endsWith('.ts')) && specifier.startsWith('.') &&
      !specifier.endsWith('.ets') && !specifier.endsWith('.ts')) {
      const base = new URL(specifier, context.parentURL);
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(base.href + ext);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'nn-fence:notifications') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const s = globalThis.__nnFenceTest;
          export const notificationManager = {
            isNotificationEnabled: async () => s.granted,
            requestEnableNotification: async () => { s.requests++; },
            cancelAll: async () => { s.cancelled++; s.published = []; },
            cancel: async (id) => {
              s.cancelledIds.push(id);
              if (s.cancelError) throw Object.assign(new Error('cancel_err'), { code: s.cancelError });
              s.published = s.published.filter((item) => item.id !== id);
            },
            getActiveNotifications: async () => s.published.slice(),
            publish: async (req) => {
              if (s.publishImpl) await s.publishImpl(req);
              s.published.push(req);
            },
            SlotType: { SOCIAL_COMMUNICATION: 1 },
            ContentType: { NOTIFICATION_CONTENT_BASIC_TEXT: 0 }
          };
        `
      };
    }
    if (url === 'nn-fence:ability') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const s = globalThis.__nnFenceTest;
          export const common = {};
          export const bundleManager = {
            BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
            getBundleInfoForSelfSync: () => ({ name: 'synthetic.bundle' })
          };
          export const wantAgent = {
            OperationType: { START_ABILITY: 0 },
            WantAgentFlags: { UPDATE_PRESENT_FLAG: 0 },
            getWantAgent: async (info) => {
              s.wants.push(info);
              if (s.wantImpl) await s.wantImpl(info);
              return info;
            }
          };
        `
      };
    }
    if (url === 'nn-fence:strings') {
      return { format: 'module', shortCircuit: true, source: 'export const tr = (k) => k;' };
    }
    if (url.endsWith('.ets')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: stripTypeScriptTypes(
          readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, ''),
          { mode: 'transform' }
        )
      };
    }
    return next(url, context);
  }
});

const { NativeNotifications } = await import('../entry/src/main/ets/platform/NativeNotifications.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function setup(hubId = 'hub-1', manager = 'personal') {
  Object.assign(state, {
    granted: true,
    requests: 0,
    published: [],
    wants: [],
    cancelled: 0,
    cancelledIds: [],
    wantImpl: null,
    publishImpl: null,
    cancelError: null
  });
  const row = new ResourceRow('session', 'Agent', 'session');
  row.machine = 'm1';
  row.session = 's1';
  const scopeVal = () => JSON.stringify([client.profile.id, client.profile.manager]);
  const client = {
    alerts: true,
    demo: false,
    connected: true,
    generation: 1,
    profile: { id: hubId, manager },
    sessions: [row],
    conversations: [],
    scope: scopeVal,
    connectionGeneration: () => client.generation,
    owns: (g, sc) => g === client.generation && sc === scopeVal(),
    resolveSessionByIds: async () => undefined,
    setAlerts: async (enabled) => { client.alerts = enabled; },
    repo: () => ({ transport: { hello: () => {} } })
  };
  return { client, notifications: new NativeNotifications() };
}

const sampleFrame = {
  type: 'notify',
  kind: 'interaction',
  interaction_id: 'ix-1',
  machine_id: 'm1',
  session_id: 's1',
  title: 'Approval needed',
  body: 'Please confirm action'
};

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

test('stale flight finishing after clear() does not delete a newer flight inFlight guard and cause duplicate publish', async () => {
  const { client, notifications } = setup();
  await notifications.initialize({});

  const wantGates = [];
  state.wantImpl = () => {
    const d = Promise.withResolvers();
    wantGates.push(d);
    return d.promise;
  };

  // Flight 1 starts and pauses inside getWantAgent.
  const flight1 = notifications.receive(client, sampleFrame);
  await new Promise((r) => setImmediate(r));
  assert.equal(wantGates.length, 1);

  // clear() wipes dedup/inFlight and bumps epoch.
  await notifications.clear();

  // Flight 2 for the exact same frame starts and pauses inside getWantAgent.
  const flight2 = notifications.receive(client, sampleFrame);
  await new Promise((r) => setImmediate(r));
  assert.equal(wantGates.length, 2);

  // Flight 1 wakes up, sees stale epoch, exits via finally -> MUST NOT delete flight 2's inFlight guard!
  wantGates[0].resolve();
  await flight1;

  // Duplicate flight 3 arrives while flight 2 is still in flight -> must be deduped!
  const flight3 = notifications.receive(client, sampleFrame);
  await new Promise((r) => setImmediate(r));
  assert.equal(
    wantGates.length,
    2,
    'stale flight1 finally must not erase flight2 inFlight entry and allow duplicate flight3'
  );

  wantGates[1].resolve();
  await Promise.all([flight2, flight3]);
  assert.equal(state.published.length, 1, 'exactly one notification should be published');
});

test('failed publish() removes uncommitted id from published map so later clear(hub) does not attempt ghost cancel', async () => {
  const { client, notifications } = setup();
  await notifications.initialize({});

  state.publishImpl = async () => {
    throw new Error('notification_service_busy');
  };

  await notifications.receive(client, sampleFrame);
  assert.equal(state.published.length, 0);

  // Later clear('hub-1') must NOT attempt to cancel the failed, never-published ID!
  await notifications.clear('hub-1');
  assert.deepEqual(
    state.cancelledIds,
    [],
    'failed publish() must not leak an unpublished notification id into published map'
  );
});

test('failure after clear(hub) does not surface notifications_unavailable error on UI', async () => {
  const { client, notifications } = setup();
  await notifications.initialize({});

  const gate = Promise.withResolvers();
  state.publishImpl = async () => {
    await gate.promise;
    throw new Error('post_clear_failure');
  };

  const flight = notifications.receive(client, sampleFrame);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  await notifications.clear('hub-1');
  gate.resolve();
  await flight;

  assert.equal(
    notifications.error,
    '',
    'error from a notification retired by clear(hub) must not poison notifications.error'
  );
});

test('receive() aborts before getWantAgent when clear(hub) or scope switch happens during resolveSessionByIds', async () => {
  const { client, notifications } = setup();
  await notifications.initialize({});

  const resolveGate = Promise.withResolvers();
  client.resolveSessionByIds = async () => {
    await resolveGate.promise;
    return undefined;
  };

  const flight = notifications.receive(client, { ...sampleFrame, session_id: 'unknown-session' });
  await new Promise((r) => setImmediate(r));

  await notifications.clear('hub-1');
  resolveGate.resolve();
  await flight;

  assert.equal(
    state.wants.length,
    0,
    'receive() must check cancellation after resolveSessionByIds before calling getWantAgent'
  );
});

test('seeded interleaving: 40 seeds of receive, duplicates, clear(), clear(hub), and publish failures never duplicate or leak', async () => {
  for (let seed = 1; seed <= 40; seed++) {
    const rng = makeRng(seed);
    const { client, notifications } = setup('hub-1', 'personal');
    await notifications.initialize({});

    const pendingWants = [];
    const pendingPublishes = [];
    state.wantImpl = () => {
      const d = Promise.withResolvers();
      pendingWants.push({ ...d, settled: false });
      return d.promise;
    };
    state.publishImpl = () => {
      const d = Promise.withResolvers();
      pendingPublishes.push({ ...d, settled: false });
      return d.promise;
    };

    const frames = [
      { ...sampleFrame, interaction_id: 'ix-1' },
      { ...sampleFrame, interaction_id: 'ix-2' },
      { ...sampleFrame, interaction_id: 'ix-3' }
    ];
    const flights = [];

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.35) {
        const f = frames[Math.floor(rng() * frames.length)];
        flights.push(notifications.receive(client, f));
      } else if (r < 0.45) {
        flights.push(notifications.clear());
      } else if (r < 0.55) {
        flights.push(notifications.clear('hub-1'));
      } else if (r < 0.78) {
        const open = pendingWants.filter((w) => !w.settled);
        if (open.length > 0) {
          const picked = open[Math.floor(rng() * open.length)];
          picked.settled = true;
          if (rng() < 0.15) picked.reject(new Error('want_err'));
          else picked.resolve();
        }
      } else {
        const open = pendingPublishes.filter((p) => !p.settled);
        if (open.length > 0) {
          const picked = open[Math.floor(rng() * open.length)];
          picked.settled = true;
          if (rng() < 0.25) picked.reject(new Error('pub_err'));
          else picked.resolve();
        }
      }
      await new Promise((res) => setImmediate(res));
    }

    for (const w of pendingWants) { if (!w.settled) { w.settled = true; w.resolve(); } }
    await new Promise((res) => setImmediate(res));
    for (const p of pendingPublishes) { if (!p.settled) { p.settled = true; p.resolve(); } }
    await Promise.allSettled(flights);

    // Every currently active published notification must have a unique ID and no duplicates for same interaction_id after clear.
    await notifications.clear('hub-1');
    assert.deepEqual(state.published, [], `seed=${seed}: hub-1 cards remained published after final clear`);

    // Final send of ix-1 after clear must succeed cleanly (no stuck inFlight guard!).
    state.wantImpl = null;
    state.publishImpl = null;
    await notifications.receive(client, frames[0]);
    assert.equal(state.published.length, 1, `seed=${seed}: stuck inFlight blocked fresh notification after clear`);
  }
});
