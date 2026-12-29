import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const HOST_PATH = new URL('../entry/src/main/ets/components/MarkdownRenderHost.ets', import.meta.url);

function extractBalancedBlock(src, startIdx, openChar, closeChar) {
  let depth = 0;
  let inSingle = false;
  let inDouble = false;
  let inTemplate = false;
  let escaped = false;
  for (let i = startIdx; i < src.length; i++) {
    const ch = src[i];
    if (escaped) {
      escaped = false;
      continue;
    }
    if (ch === '\\' && (inSingle || inDouble || inTemplate)) {
      escaped = true;
      continue;
    }
    if (!inDouble && !inTemplate && ch === '\'') {
      inSingle = !inSingle;
      continue;
    }
    if (!inSingle && !inTemplate && ch === '"') {
      inDouble = !inDouble;
      continue;
    }
    if (!inSingle && !inDouble && ch === '`') {
      inTemplate = !inTemplate;
      continue;
    }
    if (inSingle || inDouble || inTemplate) continue;
    if (ch === openChar) depth++;
    else if (ch === closeChar) {
      depth--;
      if (depth === 0) return src.slice(startIdx, i + 1);
    }
  }
  throw new Error(`unterminated ${openChar}...${closeChar} block at ${startIdx}`);
}

function extractCallbackExpr(src, modifierName) {
  const marker = `.${modifierName}(`;
  const idx = src.indexOf(marker);
  assert.notEqual(idx, -1, `missing ${marker} in MarkdownRenderHost.ets`);
  const callParens = extractBalancedBlock(src, idx + modifierName.length + 1, '(', ')');
  return callParens.slice(1, -1).trim();
}

function createTimerHarness() {
  let nextId = 1;
  const timers = new Map();
  return {
    timers,
    setTimeout(fn, delay) {
      const id = nextId++;
      timers.set(id, { fn, delay });
      return id;
    },
    clearTimeout(id) {
      timers.delete(id);
    },
    fireOne(idx = 0) {
      const entries = Array.from(timers.entries());
      if (entries.length === 0) return false;
      const [id, entry] = entries[idx % entries.length];
      timers.delete(id);
      entry.fn();
      return true;
    },
    fireAll() {
      const entries = Array.from(timers.entries());
      timers.clear();
      for (const [, entry] of entries) entry.fn();
    }
  };
}

function makePixelMap({ settled = true, onRelease } = {}) {
  let released = 0;
  return {
    get released() { return released; },
    async getImageInfo() {
      return { size: { width: 64, height: 24 }, pixelFormat: 3 };
    },
    readPixelsSync({ pixels }) {
      const view = new Uint8Array(pixels);
      if (settled) view.set([255, 255, 255, 255]);
      else view.set([120, 120, 120, 255]);
    },
    async crop() {},
    getBytesNumberPerRow() { return 64 * 4; },
    getPixelBytesNumber() { return 64 * 24 * 4; },
    async readAllPixelsToBuffer() {},
    async release() {
      released++;
      if (onRelease) onRelease();
    }
  };
}

function loadHost({ onRunJavaScript, onWebPageSnapshot, hasForeground = () => true, timers }) {
  const src = readFileSync(HOST_PATH, 'utf8');
  const bridgeIdx = src.indexOf('class MarkdownRenderBridgeHost');
  const structIdx = src.indexOf('export struct MarkdownRenderHost {');
  const buildIdx = src.indexOf('  build() {', structIdx);
  const onPageEndExpr = extractCallbackExpr(src.slice(buildIdx), 'onPageEnd');
  const onRenderExitedExpr = extractCallbackExpr(src.slice(buildIdx), 'onRenderExited');

  const helperDefs = src.slice(bridgeIdx, structIdx).replace(/@ComponentV2\s*/g, '');
  const structHeaderAndMethods = src
    .slice(structIdx, buildIdx)
    .replace('export struct MarkdownRenderHost {', 'class MarkdownRenderHost {')
    .replace(/@Local\s+/g, '');

  const tsCode = [
    helperDefs,
    structHeaderAndMethods,
    '  getUIContext(): { getHostContext(): Object } { return { getHostContext: () => ({}) }; }',
    `  triggerOnPageEnd(): void { (${onPageEndExpr})(); }`,
    `  triggerOnRenderExited(): void { (${onRenderExitedExpr})(); }`,
    '}'
  ].join('\n');

  const controllers = [];
  let ctrlSeq = 0;
  class FakeWebviewController {
    constructor() {
      this.id = ++ctrlSeq;
      this.stopped = 0;
      this.jsCalls = [];
      this.snapshotCalls = [];
      controllers.push(this);
    }
    static enableWholeWebPageDrawing() {}
    stop() { this.stopped++; }
    runJavaScript(script, cb) {
      this.jsCalls.push({ script, hasCb: typeof cb === 'function' });
      if (onRunJavaScript) return onRunJavaScript(this, script, cb);
      if (typeof cb === 'function') { cb(undefined, ''); return undefined; }
      return Promise.resolve('');
    }
    webPageSnapshot(opts, cb) {
      this.snapshotCalls.push(opts);
      if (onWebPageSnapshot) {
        onWebPageSnapshot(this, opts, cb);
        return;
      }
      cb(new Error('not_implemented'), undefined);
    }
  }

  const queue = {
    executor: undefined,
    ensureHostDir() {},
    registerExecutor(fn) { this.executor = fn; },
    unregisterExecutor(fn) { if (this.executor === fn) this.executor = undefined; }
  };

  const createdOutMaps = [];
  const image = {
    PixelMapFormat: { RGBA_8888: 3, BGRA_8888: 4 },
    AlphaType: { PREMUL: 2 },
    async createPixelMapFromPixels() {
      const pm = { released: 0, async release() { this.released++; } };
      createdOutMaps.push(pm);
      return pm;
    },
    createImagePacker: () => ({
      async packToData() { return new Uint8Array([137, 80, 78, 71]).buffer; },
      async release() {}
    })
  };

  const jsCode = stripTypeScriptTypes(tsCode) + '\nreturn MarkdownRenderHost;';
  const Host = new Function(
    'setTimeout',
    'clearTimeout',
    'webview',
    'image',
    'markdownRenderQueue',
    'extractMathAlphaFromWhiteMatte',
    'extractRgbaFromWhiteBlackMatte',
    'hasMatteForegroundPixels',
    'isAllowedMarkdownRenderUrl',
    'RENDER_MAX_WIDTH_VP',
    jsCode
  )(
    timers.setTimeout,
    timers.clearTimeout,
    { WebviewController: FakeWebviewController },
    image,
    queue,
    () => new Uint8Array(4),
    () => new Uint8Array(4),
    hasForeground,
    () => true,
    680
  );

  return { Host, controllers, queue, createdOutMaps };
}

async function flushMicrotasks(n = 8) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('onRenderExited aborts hung webPageSnapshot immediately and releases late PixelMap', async () => {
  const timers = createTimerHarness();
  let host;
  let pendingSnapshotCb;
  const { Host } = loadHost({
    timers,
    onRunJavaScript(_ctrl, script, cb) {
      if (typeof cb === 'function') {
        const id = script.match(/"(job-\d+)"/)?.[1] || 'job-1';
        cb(undefined, '');
        queueMicrotask(() => host.bridgeProxy.onDone(JSON.stringify({ id, rect: [0, 0, 64, 24] })));
        return undefined;
      }
      return Promise.resolve('');
    },
    onWebPageSnapshot(_ctrl, _opts, cb) {
      pendingSnapshotCb = cb;
    }
  });

  host = new Host();
  host.aboutToAppear();
  host.triggerOnPageEnd();

  let settled = false;
  let rejection;
  const jobPromise = host.executor({
    key: 'k-hung',
    kind: 'inlineMath',
    source: 'x^2',
    points: 16,
    dark: false
  }).then(
    () => { settled = true; },
    (err) => { settled = true; rejection = err; }
  );

  await flushMicrotasks();
  assert.equal(typeof pendingSnapshotCb, 'function', 'snapshot call must be in flight');

  // ArkWeb renderer exits without ever firing webPageSnapshot callback.
  host.triggerOnRenderExited();
  await flushMicrotasks();

  assert.equal(settled, true, 'onRenderExited must reject hung webPageSnapshot instead of deadlocking queue');
  assert.match(rejection.message, /web_process_exited/);
  await jobPromise;

  // If ArkWeb later delivers a PixelMap for the aborted snapshot, it must be released immediately.
  const latePm = makePixelMap({ settled: true });
  pendingSnapshotCb(undefined, { status: true, imagePixelMap: latePm });
  await flushMicrotasks();
  assert.equal(latePm.released, 1, 'late PixelMap from aborted snapshot must be released');
});

test('fast onRenderExited + onPageEnd during settle delay aborts stale epoch without touching new WebView', async () => {
  const timers = createTimerHarness();
  let host;
  const allocatedMaps = [];
  const { Host, controllers } = loadHost({
    timers,
    onRunJavaScript(_ctrl, script, cb) {
      if (typeof cb === 'function') {
        const id = script.match(/"(job-\d+)"/)?.[1] || 'job-1';
        cb(undefined, '');
        queueMicrotask(() => host.bridgeProxy.onDone(JSON.stringify({ id, rect: [0, 0, 64, 24] })));
        return undefined;
      }
      return Promise.resolve('');
    },
    onWebPageSnapshot(ctrl, _opts, cb) {
      // First controller returns unsettled matte so captureSettledMatteSnapshot enters delayMs(120).
      const pm = makePixelMap({ settled: ctrl.id > 1 });
      allocatedMaps.push(pm);
      cb(undefined, { status: true, imagePixelMap: pm });
    }
  });

  host = new Host();
  host.aboutToAppear();
  host.triggerOnPageEnd();
  assert.equal(controllers.length, 1);

  let settled = false;
  let rejection;
  const jobPromise = host.executor({
    key: 'k-epoch',
    kind: 'inlineMath',
    source: 'a+b',
    points: 16,
    dark: false
  }).then(
    () => { settled = true; },
    (err) => { settled = true; rejection = err; }
  );

  await flushMicrotasks(16);
  assert.equal(timers.timers.size, 1, 'job should be waiting in settle delayMs(120)');
  assert.equal(controllers[0].snapshotCalls.length, 1);

  // Renderer crashes and restarts quickly (webEpoch 0 -> 1, pageReady true again).
  host.triggerOnRenderExited();
  host.triggerOnPageEnd();
  assert.equal(controllers.length, 2);
  assert.equal(host.webEpoch, 1);
  assert.equal(host.pageReady, true);

  // Fire any remaining timers if the bug left delayMs armed.
  timers.fireAll();
  await flushMicrotasks(16);

  assert.equal(settled, true, 'stale epoch job must settle as rejected');
  assert.ok(rejection instanceof Error, 'stale epoch job must not succeed on restarted WebView');
  assert.equal(controllers[1].snapshotCalls.length, 0, 'stale epoch job must never capture from restarted controller');
  const clearCallsOnNewCtrl = controllers[1].jsCalls.filter((c) => c.script.includes('clearOut'));
  assert.equal(clearCallsOnNewCtrl.length, 0, 'stale epoch finally must never clearOut restarted controller');
  for (const pm of allocatedMaps) {
    assert.equal(pm.released, 1, 'every intermediate PixelMap must be released');
  }
  await jobPromise;
});

test('aboutToDisappear aborts pending webPageSnapshot immediately and releases late PixelMap', async () => {
  const timers = createTimerHarness();
  let host;
  let pendingSnapshotCb;
  const { Host } = loadHost({
    timers,
    onRunJavaScript(_ctrl, script, cb) {
      if (typeof cb === 'function') {
        const id = script.match(/"(job-\d+)"/)?.[1] || 'job-1';
        cb(undefined, '');
        queueMicrotask(() => host.bridgeProxy.onDone(JSON.stringify({ id, rect: [0, 0, 64, 24] })));
        return undefined;
      }
      return Promise.resolve('');
    },
    onWebPageSnapshot(_ctrl, _opts, cb) {
      pendingSnapshotCb = cb;
    }
  });

  host = new Host();
  host.aboutToAppear();
  host.triggerOnPageEnd();

  let settled = false;
  let rejection;
  const jobPromise = host.executor({
    key: 'k-dispose',
    kind: 'inlineMath',
    source: 'c+d',
    points: 16,
    dark: false
  }).then(
    () => { settled = true; },
    (err) => { settled = true; rejection = err; }
  );

  await flushMicrotasks();
  host.aboutToDisappear();
  await flushMicrotasks();

  assert.equal(settled, true, 'aboutToDisappear must immediately unblock hung snapshot');
  assert.match(rejection.message, /host_disposed/);
  assert.equal(timers.timers.size, 0, 'all snapshot timers must be cleared on disposal');

  const latePm = makePixelMap({ settled: true });
  pendingSnapshotCb(undefined, { status: true, imagePixelMap: latePm });
  await flushMicrotasks();
  assert.equal(latePm.released, 1, 'late PixelMap after disposal must be released');
  await jobPromise;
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

test('40-seed deterministic interleaving: render/snapshot/delay/crash/restart/dispose never leaks or crosses epochs', async () => {
  for (let seed = 1; seed <= 40; seed++) {
    const rng = mulberry32(seed);
    const timers = createTimerHarness();
    const pendingJs = [];
    const pendingSnaps = [];
    const allMaps = [];
    let host;

    const { Host, controllers, createdOutMaps } = loadHost({
      timers,
      onRunJavaScript(ctrl, script, cb) {
        if (typeof cb === 'function') {
          const id = script.match(/"(job-\d+(?:-bg)?)"/)?.[1] || '';
          cb(undefined, '');
          pendingJs.push({ ctrl, id });
          return undefined;
        }
        return Promise.resolve('');
      },
      onWebPageSnapshot(ctrl, opts, cb) {
        pendingSnaps.push({ ctrl, opts, cb });
      }
    });

    host = new Host();
    host.aboutToAppear();
    host.triggerOnPageEnd();

    const activeJobs = [];
    let jobCounter = 0;

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.22 && activeJobs.every((j) => j.done) && !host.disposed && host.pageReady) {
        const startEpoch = host.webEpoch;
        const startCtrl = host.controller;
        const spec = {
          key: `s${seed}-j${++jobCounter}`,
          kind: rng() < 0.4 ? 'mermaid' : 'inlineMath',
          source: 'graph TD; A-->B;',
          points: 16,
          dark: false
        };
        const rec = { startEpoch, startCtrl, done: false, ok: false, err: null, epochViolation: null };
        activeJobs.push(rec);
        host.executor(spec).then(
          () => {
            rec.done = true;
            rec.ok = true;
            if (host.webEpoch !== startEpoch || host.controller !== startCtrl || host.disposed) {
              rec.epochViolation = `epoch=${host.webEpoch}/${startEpoch} disposed=${host.disposed}`;
            }
          },
          (err) => {
            rec.done = true;
            rec.err = err;
          }
        );
      } else if (r < 0.44 && pendingJs.length > 0) {
        const idx = Math.floor(rng() * pendingJs.length);
        const item = pendingJs.splice(idx, 1)[0];
        if (rng() < 0.8) {
          host.bridgeProxy.onDone(JSON.stringify({ id: item.id, rect: [0, 0, 64, 24] }));
        } else {
          host.bridgeProxy.onError(JSON.stringify({ id: item.id, error: 'eval_err' }));
        }
      } else if (r < 0.66 && pendingSnaps.length > 0) {
        const idx = Math.floor(rng() * pendingSnaps.length);
        const item = pendingSnaps.splice(idx, 1)[0];
        if (rng() < 0.85) {
          const pm = makePixelMap({ settled: rng() < 0.6 });
          allMaps.push(pm);
          item.cb(undefined, { status: true, imagePixelMap: pm });
        } else {
          item.cb(new Error('snap_err'), undefined);
        }
      } else if (r < 0.78 && timers.timers.size > 0) {
        timers.fireOne(Math.floor(rng() * timers.timers.size));
      } else if (r < 0.88 && !host.disposed) {
        host.triggerOnRenderExited();
      } else if (r < 0.96 && !host.disposed && !host.pageReady) {
        host.triggerOnPageEnd();
      } else if (!host.disposed && step > 20) {
        host.aboutToDisappear();
      }
      await flushMicrotasks(6);
    }

    // Drain cleanly by disposing and delivering any lingering callbacks.
    if (!host.disposed) host.aboutToDisappear();
    await flushMicrotasks(8);
    for (const item of pendingSnaps.splice(0)) {
      const pm = makePixelMap({ settled: true });
      allMaps.push(pm);
      item.cb(undefined, { status: true, imagePixelMap: pm });
    }
    timers.fireAll();
    await flushMicrotasks(12);

    for (const job of activeJobs) {
      assert.equal(job.done, true, `seed=${seed}: job must never hang`);
      assert.equal(job.epochViolation, null, `seed=${seed}: ${job.epochViolation}`);
    }
    assert.equal(timers.timers.size, 0, `seed=${seed}: all timers must be cleared after disposal`);
    for (const pm of allMaps) {
      assert.equal(pm.released, 1, `seed=${seed}: every snapshot PixelMap must be released exactly once`);
    }
    for (const pm of createdOutMaps) {
      assert.equal(pm.released, 1, `seed=${seed}: every output PixelMap must be released exactly once`);
    }
    assert.ok(controllers.length >= 1);
  }
});
