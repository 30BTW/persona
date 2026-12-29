import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const mockNet = {
  getDefaultNet: () => ({ netId: 100, bindSocket: async () => {} }),
  getCapabilities: () => ({ bearerTypes: [1] }),
  isMetered: () => false
};

const mockStore = {
  disk: new Map(),
  openCount: 0,
  closeCount: 0,
  onOpen: null,
  onGet: null,
  onPut: null
};

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.AbilityKit') return { url: 'man:ability', shortCircuit: true };
    if (specifier === '@kit.NetworkKit') return { url: 'man:netkit', shortCircuit: true };
    if (specifier === './LocalStore') return { url: 'man:localstore', shortCircuit: true };
    if (specifier === './HubTransport') return { url: 'man:transport', shortCircuit: true };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'man:ability') return { format: 'module', shortCircuit: true, source: 'export const common = {};' };
    if (url === 'man:transport') return { format: 'module', shortCircuit: true, source: 'export {};' };
    if (url === 'man:netkit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const connection = {
            NetBearType: { BEARER_CELLULAR: 0, BEARER_WIFI: 1, BEARER_ETHERNET: 3, BEARER_VPN: 4 },
            getDefaultNetSync() { return globalThis.__manMockNet.getDefaultNet(); },
            getNetCapabilitiesSync(net) { return globalThis.__manMockNet.getCapabilities(net); },
            isDefaultNetMeteredSync() { return globalThis.__manMockNet.isMetered(); }
          };
          export const socket = {};
        `
      };
    }
    if (url === 'man:localstore') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class LocalStore {
            async open(ctx) {
              globalThis.__manMockStore.openCount++;
              if (globalThis.__manMockStore.onOpen) return globalThis.__manMockStore.onOpen(ctx);
            }
            async get(k) {
              if (globalThis.__manMockStore.onGet) return globalThis.__manMockStore.onGet(k);
              return globalThis.__manMockStore.disk.get(k) || '';
            }
            async put(k, v) {
              if (globalThis.__manMockStore.onPut) return globalThis.__manMockStore.onPut(k, v);
              globalThis.__manMockStore.disk.set(k, v);
            }
            async close() {
              globalThis.__manMockStore.closeCount++;
            }
          }
        `
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      let src = readFileSync(new URL(url), 'utf8');
      if (url.endsWith('.ets')) {
        src = src.replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      }
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return next(url, context);
  }
});

globalThis.__manMockNet = mockNet;
globalThis.__manMockStore = mockStore;

const { MeetingAudioNetwork } = await import('../entry/src/main/ets/platform/MeetingAudioNetwork.ets');

function resetMocks() {
  mockStore.disk = new Map();
  mockStore.openCount = 0;
  mockStore.closeCount = 0;
  mockStore.onOpen = null;
  mockStore.onGet = null;
  mockStore.onPut = null;
  mockNet.getDefaultNet = () => ({ netId: 100, bindSocket: async () => {} });
  mockNet.getCapabilities = () => ({ bearerTypes: [1] });
  mockNet.isMetered = () => false;
}

test('MeetingAudioNetwork rolls back optimistic wifiOnly on put/init failure and closes prefs on get failure', async () => {
  resetMocks();
  const net = new MeetingAudioNetwork();

  // 1. initialize() opens prefs, then prefs.get() fails -> must close prefs so handle does not leak.
  mockStore.onGet = async () => { throw new Error('rdb_corrupt'); };
  await assert.rejects(() => net.initialize({}), /rdb_corrupt/);
  assert.equal(mockStore.openCount, 1);
  assert.equal(mockStore.closeCount, 1, 'failed initialize after prefs.open must close prefs');

  // 2. Retry initialize() succeeds with stored='false'.
  mockStore.onGet = null;
  await net.initialize({});
  assert.equal(net.wifiOnly, false);

  // 3. setWifiOnly(true) optimistically sets wifiOnly=true, then prefs.put() fails -> MUST roll back to false!
  mockStore.onPut = async () => { throw new Error('disk_full'); };
  await assert.rejects(() => net.setWifiOnly(true), /disk_full/);
  assert.equal(net.wifiOnly, false, 'failed setWifiOnly(true) must roll back optimistic wifiOnly to persisted false');

  // 4. Subsequent setWifiOnly(true) succeeds, then setWifiOnly(false) fails -> stays true (matches persisted value).
  mockStore.onPut = null;
  await net.setWifiOnly(true);
  assert.equal(net.wifiOnly, true);
  assert.equal(mockStore.disk.get('phone.meeting.transcription.wifi'), 'true');

  mockStore.onPut = async () => { throw new Error('disk_full_2'); };
  await assert.rejects(() => net.setWifiOnly(false), /disk_full_2/);
  assert.equal(net.wifiOnly, true, 'failed setWifiOnly(false) must preserve persisted true');
});

test('BoundMeetingNetwork.bind refuses missing/invalid/switched default net without TypeError or cellular bind leak', async () => {
  resetMocks();
  const net = new MeetingAudioNetwork();
  await net.initialize({});
  const key = net.key(true);
  assert.equal(key, 'wifi:100');

  // Case 1: default net flips from wifi:100 to cellular:200 between current() check and getDefaultNetSync() inside bind().
  const boundSockets = [];
  let callCount = 0;
  mockNet.getDefaultNet = () => {
    callCount++;
    if (callCount === 1) {
      return { netId: 100, bindSocket: async () => { boundSockets.push(100); } };
    }
    return { netId: 200, bindSocket: async () => { boundSockets.push(200); } };
  };
  mockNet.getCapabilities = (n) => ({ bearerTypes: n.netId === 100 ? [1] : [0] });

  const binding = net.binding(key, true);
  await assert.rejects(() => binding.bind({}), /network_changed/);
  assert.deepEqual(boundSockets, [], 'bind() must NEVER bindSocket onto a switched cellular netId');

  // Case 2: default net vanishes (undefined) between current() and getDefaultNetSync() -> throws network_changed, not TypeError.
  callCount = 0;
  mockNet.getDefaultNet = () => {
    callCount++;
    return callCount === 1 ? { netId: 100, bindSocket: async () => {} } : undefined;
  };
  await assert.rejects(() => binding.bind({}), /network_changed/);
});

test('seeded interleaving property: concurrent setWifiOnly writes/failures keep wifiOnly aligned with disk and bind never leaks to wrong netId', async () => {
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
    resetMocks();
    const rng = mulberry32(seed * 6997);
    const pendingPuts = [];
    let diskWifiOnly = rng() < 0.5;
    mockStore.disk.set('phone.meeting.transcription.wifi', String(diskWifiOnly));

    mockStore.onPut = (k, v) => {
      const d = createDeferred();
      pendingPuts.push({ d, k, v });
      return d.promise;
    };

    const net = new MeetingAudioNetwork();
    await net.initialize({});
    assert.equal(net.wifiOnly, diskWifiOnly);

    const writePromises = [];
    let activeNetId = 100;
    let activeBearer = 1; // Wi-Fi
    const boundPairs = [];

    mockNet.getDefaultNet = () => {
      if (activeNetId <= 0) return undefined;
      const snapId = activeNetId;
      const snapBearer = activeBearer;
      return {
        netId: snapId,
        async bindSocket() {
          boundPairs.push({ netId: snapId, bearer: snapBearer });
        }
      };
    };
    mockNet.getCapabilities = () => ({ bearerTypes: [activeBearer] });

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.35) {
        const nextVal = rng() < 0.5;
        writePromises.push(net.setWifiOnly(nextVal).catch(() => {}));
      } else if (r < 0.65 && pendingPuts.length > 0) {
        // Resolve the front serialized put (LocalStore/prefWrite executes sequentially).
        const item = pendingPuts.shift();
        if (rng() < 0.35) {
          item.d.reject(new Error('io_err'));
        } else {
          mockStore.disk.set(item.k, item.v);
          diskWifiOnly = item.v === 'true';
          item.d.resolve();
        }
        await Promise.resolve();
        await Promise.resolve();
      } else if (r < 0.85) {
        // Flip network state and test BoundMeetingNetwork.bind safety.
        const states = [
          { id: 100, bearer: 1 },
          { id: 101, bearer: 1 },
          { id: 200, bearer: 0 },
          { id: 0, bearer: 1 }
        ];
        const prev = states[Math.floor(rng() * states.length)];
        activeNetId = prev.id;
        activeBearer = prev.bearer;
        const key = net.key(true);
        if (key) {
          const binding = net.binding(key, true);
          const beforeCount = boundPairs.length;
          // Possibly flip network right during bind() check.
          const flipDuringBind = rng() < 0.5;
          if (flipDuringBind) {
            let calls = 0;
            const origGet = mockNet.getDefaultNet;
            mockNet.getDefaultNet = () => {
              calls++;
              if (calls === 2) {
                return { netId: 200, async bindSocket() { boundPairs.push({ netId: 200, bearer: 0 }); } };
              }
              return origGet();
            };
            await binding.bind({}).catch(() => {});
            mockNet.getDefaultNet = origGet;
          } else {
            await binding.bind({}).catch(() => {});
          }
          for (let i = beforeCount; i < boundPairs.length; i++) {
            assert.equal(
              'wifi:' + String(boundPairs[i].netId),
              key,
              `seed=${seed} step=${step}: bindSocket called on wrong netId ${boundPairs[i].netId} for ${key}`
            );
            assert.equal(boundPairs[i].bearer, 1, `seed=${seed} step=${step}: bindSocket leaked onto non-WiFi bearer`);
          }
        }
      }
    }

    let writesDone = false;
    const allWrites = Promise.all(writePromises).finally(() => { writesDone = true; });
    for (let guard = 0; guard < 200 && !writesDone; guard++) {
      while (pendingPuts.length > 0) {
        const item = pendingPuts.shift();
        mockStore.disk.set(item.k, item.v);
        diskWifiOnly = item.v === 'true';
        item.d.resolve();
      }
      await Promise.resolve();
    }
    await allWrites;
    assert.equal(
      net.wifiOnly,
      diskWifiOnly,
      `seed=${seed}: final wifiOnly=${net.wifiOnly} diverged from persisted disk=${diskWifiOnly}`
    );
  }
});
