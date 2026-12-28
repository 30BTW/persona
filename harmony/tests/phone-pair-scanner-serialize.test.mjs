import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const state = {
  customActive: false,
  systemActiveCount: 0,
  maxConcurrentSystem: 0,
  overlapDetected: false,
  actions: [],
  callbacks: [],
  onInit: null,
  onStart: null,
  onStop: null,
  onRelease: null,
  onSystemScan: null
};

function resetState() {
  state.customActive = false;
  state.systemActiveCount = 0;
  state.maxConcurrentSystem = 0;
  state.overlapDetected = false;
  state.actions = [];
  state.callbacks = [];
  state.onInit = null;
  state.onStart = null;
  state.onStop = null;
  state.onRelease = null;
  state.onSystemScan = null;
}

const scanFixture = {
  init() {
    state.actions.push('init');
    if (state.systemActiveCount > 0) state.overlapDetected = true;
    state.customActive = true;
    if (state.onInit) state.onInit();
  },
  start(surface, callback) {
    state.actions.push('start:' + surface.surfaceId);
    if (state.systemActiveCount > 0) state.overlapDetected = true;
    state.callbacks.push(callback);
    if (state.onStart) state.onStart(surface, callback);
  },
  rescan() {
    state.actions.push('rescan');
  },
  async stop() {
    state.actions.push('stop');
    if (state.onStop) await state.onStop();
  },
  async release() {
    state.actions.push('release');
    if (state.onRelease) await state.onRelease();
    state.customActive = false;
  }
};

const barcodeFixture = {
  async startScanForResult(ctx, opts) {
    state.actions.push('system:begin');
    if (state.customActive) state.overlapDetected = true;
    state.systemActiveCount++;
    if (state.systemActiveCount > state.maxConcurrentSystem) {
      state.maxConcurrentSystem = state.systemActiveCount;
    }
    try {
      return await state.onSystemScan(ctx, opts);
    } finally {
      state.systemActiveCount--;
      state.actions.push('system:end');
    }
  }
};

globalThis.__ppsScanFixture = scanFixture;
globalThis.__ppsBarcodeFixture = barcodeFixture;

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/PhonePairScanner.ets')) {
      return { url: 'pps:' + specifier, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('/PhonePairScanner.ets')) {
      const src = readFileSync(new URL(url), 'utf8');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    if (url === 'pps:@kit.ScanKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export const customScan = __ppsScanFixture, scanCore = { ScanType: { QR_CODE: 1 } }, scanBarcode = __ppsBarcodeFixture;'
      };
    }
    if (url === 'pps:@kit.PerformanceAnalysisKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export const hilog = { info() {}, warn() {}, error() {}, debug() {} };'
      };
    }
    if (url === 'pps:./Pairing') {
      return {
        format: 'module',
        shortCircuit: true,
        source: "export class Pairing { static parse(code) { if (code !== 'fixture-pair') throw new Error('invalid_pairing'); } }"
      };
    }
    return next(url, context);
  }
});

const { PhonePairScanner } = await import('../entry/src/main/ets/platform/PhonePairScanner.ets');

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flush(n = 8) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('concurrent scanWithSystemUI does not overlap startScanForResult or prematurely clear systemScanActive', async () => {
  resetState();
  const scan1 = createDeferred();
  const scan2 = createDeferred();
  let scanCalls = 0;
  state.onSystemScan = () => {
    scanCalls++;
    return scanCalls === 1 ? scan1.promise : scan2.promise;
  };

  const scanner = new PhonePairScanner();
  const p1 = scanner.scanWithSystemUI({});
  await flush();
  assert.equal(scanCalls, 1, 'first system scan must be running');

  // Rapid second tap while first system scan is still active.
  let p2Settled = false;
  let p2Value = 'UNSET';
  const p2 = scanner.scanWithSystemUI({}).then((v) => { p2Settled = true; p2Value = v; return v; });
  await flush();
  assert.equal(scanCalls, 1, 'must never invoke a second overlapping startScanForResult');
  assert.equal(state.maxConcurrentSystem, 1);
  assert.equal(p2Settled, true, 'second concurrent system scan must settle immediately');
  assert.equal(p2Value, '', 'second concurrent system scan must bail out cleanly');
  await p2;

  // While scan1 is still open, inline start() must remain blocked.
  const dropped = scanner.start({ surfaceId: 's1', width: 300, height: 300 }, () => {}, () => {});
  assert.equal(dropped, 0, 'inline camera must stay blocked while first system scan owns camera');
  await flush();
  assert.equal(state.overlapDetected, false);

  scan1.resolve({ originalValue: 'fixture-pair' });
  assert.equal(await p1, 'fixture-pair');

  // After scan1 finishes, inline start works again.
  const gen = scanner.start({ surfaceId: 's2', width: 300, height: 300 }, () => {}, () => {});
  assert.ok(gen > 0);
  await flush();
  assert.equal(state.customActive, true);
  scanner.stop(gen);
  await flush();
});

test('inline start during system scan release handoff does not steal camera or cancel system scan', async () => {
  resetState();
  const releaseGate = createDeferred();
  const sysGate = createDeferred();
  state.onRelease = () => releaseGate.promise;
  state.onSystemScan = () => sysGate.promise;

  const scanner = new PhonePairScanner();
  const g1 = scanner.start({ surfaceId: 'pre', width: 300, height: 300 }, () => {}, () => {});
  assert.ok(g1 > 0);
  await flush();
  assert.equal(state.customActive, true);

  // Begin system scan: it must release customScan first.
  const sysPromise = scanner.scanWithSystemUI({});
  await flush();

  // While customScan.release() is still pending, an inline preview surface retries start().
  const g2 = scanner.start({ surfaceId: 'race', width: 300, height: 300 }, () => {}, () => {});
  assert.equal(g2, 0, 'inline start must be rejected as soon as system scan is requested');

  releaseGate.resolve();
  await flush();
  assert.equal(state.systemActiveCount, 1, 'system scan must proceed after customScan finishes releasing');
  assert.equal(state.overlapDetected, false);

  sysGate.resolve({ originalValue: 'fixture-pair' });
  assert.equal(await sysPromise, 'fixture-pair');
});

test('throwing unavailable callback in start() does not poison pending queue for future scans', async () => {
  resetState();
  state.onStart = () => {
    throw Object.assign(new Error('camera_busy'), { code: 1000500003 });
  };
  state.onSystemScan = async () => ({ originalValue: 'fixture-pair' });

  const scanner = new PhonePairScanner();
  scanner.start(
    { surfaceId: 'boom', width: 300, height: 300 },
    () => {},
    () => {
      throw new Error('ui_unavailable_handler_crash');
    }
  );
  await flush();

  // Queue must remain healthy for subsequent system UI scan and inline camera starts.
  const value = await scanner.scanWithSystemUI({});
  assert.equal(value, 'fixture-pair', 'subsequent scanWithSystemUI must succeed after callback throw');

  state.onStart = null;
  const codes = [];
  const g2 = scanner.start({ surfaceId: 'ok', width: 300, height: 300 }, (v) => codes.push(v), assert.fail);
  assert.ok(g2 > 0);
  await flush();
  assert.equal(state.customActive, true);
  state.callbacks[state.callbacks.length - 1](null, [{ originalValue: 'fixture-pair' }]);
  await flush();
  assert.deepEqual(codes, ['fixture-pair']);
});

function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

test('40-seed deterministic interleaving: customScan and systemScan never contend and queue never poisons', async () => {
  for (let seed = 1; seed <= 40; seed++) {
    resetState();
    const rng = mulberry32(seed);
    const pendingReleases = [];
    const pendingSystem = [];
    state.onRelease = () => {
      const d = createDeferred();
      pendingReleases.push(d);
      return d.promise;
    };
    state.onSystemScan = () => {
      const d = createDeferred();
      pendingSystem.push(d);
      return d.promise;
    };

    const scanner = new PhonePairScanner();
    let lastGen = 0;
    const systemPromises = [];

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.25) {
        const shouldFailStart = rng() < 0.2;
        state.onStart = shouldFailStart ? () => { throw new Error('start_err'); } : null;
        const g = scanner.start(
          { surfaceId: `s-${step}`, width: 300, height: 300 },
          () => {},
          () => { if (rng() < 0.3) throw new Error('cb_err'); }
        );
        if (g > 0) lastGen = g;
      } else if (r < 0.45) {
        systemPromises.push(scanner.scanWithSystemUI({}).catch(() => ''));
      } else if (r < 0.6) {
        if (lastGen > 0) scanner.stop(lastGen);
      } else if (r < 0.75 && pendingReleases.length > 0) {
        pendingReleases.shift().resolve();
      } else if (r < 0.9 && pendingSystem.length > 0) {
        const d = pendingSystem.shift();
        if (rng() < 0.7) d.resolve({ originalValue: 'fixture-pair' });
        else d.reject(Object.assign(new Error('cancel'), { code: 1000500002 }));
      } else if (state.callbacks.length > 0) {
        const cb = state.callbacks[Math.floor(rng() * state.callbacks.length)];
        cb(null, [{ originalValue: rng() < 0.5 ? 'fixture-pair' : 'other' }]);
      }
      await flush(4);
      assert.equal(state.overlapDetected, false, `seed=${seed} step=${step}: customScan and systemScan overlapped`);
      assert.ok(state.maxConcurrentSystem <= 1, `seed=${seed} step=${step}: concurrent systemScan > 1`);
    }

    // Drain all pending work cleanly.
    state.onStart = null;
    state.onRelease = null;
    state.onSystemScan = async () => ({ originalValue: '' });
    while (pendingReleases.length > 0 || pendingSystem.length > 0) {
      while (pendingReleases.length > 0) pendingReleases.shift().resolve();
      while (pendingSystem.length > 0) pendingSystem.shift().resolve({ originalValue: '' });
      await flush(16);
    }
    await Promise.all(systemPromises);

    // Final health check: scanner must still accept a fresh system scan.
    state.onSystemScan = async () => ({ originalValue: 'fixture-pair' });
    assert.equal(await scanner.scanWithSystemUI({}), 'fixture-pair', `seed=${seed}: scanner must recover cleanly`);
    assert.equal(state.overlapDetected, false);
    assert.ok(state.maxConcurrentSystem <= 1);
  }
});
