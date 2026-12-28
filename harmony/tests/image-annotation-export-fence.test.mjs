import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as ImageAnnotation from '../entry/src/main/ets/core/ImageAnnotation.ts';
import * as PenkitStroke from '../entry/src/main/ets/core/PenkitStroke.ts';

const editorPath = new URL('../entry/src/main/ets/components/ImageAnnotationEditor.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function loadEditorHarness({
  onCreatePixelMap,
  onPackToData,
  onCreateImagePacker,
  onPackerRelease,
  onSourceRelease,
  onFileWrite,
  onShareShow
} = {}) {
  const source = readFileSync(editorPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct ImageAnnotationEditor {');
  const bodyStart = source.indexOf('  @Local private env:', structStart);
  const helperEnd = source.indexOf('  private shapeLabel(', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && helperEnd > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, helperEnd)
    .replace(/@Local\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const allocatedPixelMaps = [];
  const events = [];
  const toasts = [];
  const writtenFiles = new Set();
  const unlinkedFiles = [];
  let uuidSeq = 1;

  const makePixelMap = (tag, track = true) => {
    const pm = {
      tag,
      released: false,
      release() {
        pm.released = true;
        return Promise.resolve();
      }
    };
    if (track) allocatedPixelMaps.push(pm);
    return pm;
  };

  const image = {
    createImageSource(buf) {
      const tag = `src-${buf.byteLength}`;
      return {
        getImageInfo: () => Promise.resolve({ size: { width: 100, height: 80 } }),
        createPixelMap() {
          if (onCreatePixelMap) {
            const pm = makePixelMap(tag, false);
            return onCreatePixelMap(pm, buf).then((resolved) => {
              allocatedPixelMaps.push(resolved);
              return resolved;
            });
          }
          return Promise.resolve(makePixelMap(tag, true));
        },
        release() {
          if (onSourceRelease) return onSourceRelease();
          return Promise.resolve();
        }
      };
    },
    createImagePacker() {
      if (onCreateImagePacker) {
        const custom = onCreateImagePacker();
        if (custom) return custom;
      }
      return {
        packToData(outPixels) {
          if (onPackToData) return onPackToData(outPixels);
          return Promise.resolve(new Uint8Array([137, 80, 78, 71]).buffer);
        },
        release() {
          if (onPackerRelease) return onPackerRelease();
          return Promise.resolve();
        }
      };
    }
  };

  class OffscreenCanvasRenderingContext2D {
    fillStyle = '';
    fillRect() {}
    save() {}
    restore() {}
    translate() {}
    rotate() {}
    drawImage(pm) { this._sourceTag = pm?.tag || 'unknown'; }
    getPixelMap() {
      return makePixelMap('export:' + (this._sourceTag || 'unknown'));
    }
  }

  class RenderingContextSettings {}
  class CanvasRenderingContext2D {
    clearRect() {}
    save() {}
    restore() {}
    beginPath() {}
    rect() {}
    clip() {}
    translate() {}
    scale() {}
    rotate() {}
    drawImage() {}
  }

  class NativePenkitSession {
    subscribeBarrelEvents() {}
    release() {}
    boostFrame() {}
    processTouchForInstantShape() {}
    predictPoint() { return undefined; }
  }

  const fileIo = {
    OpenMode: { CREATE: 1, WRITE_ONLY: 2, TRUNC: 4 },
    access: () => Promise.resolve(true),
    mkdir: () => Promise.resolve(),
    open: (path) => {
      writtenFiles.add(path);
      return Promise.resolve({ fd: 42, path });
    },
    write: (_fd, buf) => {
      if (onFileWrite) return onFileWrite(buf);
      return Promise.resolve(buf.byteLength);
    },
    close: () => Promise.resolve(),
    unlink: (path) => {
      unlinkedFiles.push(path);
      writtenFiles.delete(path);
      return Promise.resolve();
    }
  };

  const systemShare = {
    SharedData: class { constructor(rec) { this.rec = rec; } },
    ShareController: class {
      constructor(data) { this.data = data; }
      show() {
        events.push({ kind: 'shareShow', uri: this.data.rec.uri });
        if (onShareShow) return onShareShow(this.data.rec.uri);
        return Promise.resolve();
      }
    }
  };

  const wrapped = `class Harness {
  sourceBytes;
  sourceName = 'photo-a.png';
  sourceMime = 'image/png';
  initialState = undefined;
  onCancel = () => {};
  onDone = (bytes, mime, name) => { this._onDone(bytes, mime, name); };
  constructor(sourceBytes, onDone) {
    this.sourceBytes = sourceBytes;
    this._onDone = onDone;
  }
  getUIContext() {
    return {
      getHostContext: () => ({ cacheDir: '/cache' }),
      runScopedTask: (fn) => fn(),
      getFocusController: () => ({ requestFocus: () => {} })
    };
  }
${methodsSrc}
}`;

  const annKeys = Object.keys(ImageAnnotation);
  const annVals = annKeys.map((k) => ImageAnnotation[k]);
  const penKeys = Object.keys(PenkitStroke);
  const penVals = penKeys.map((k) => PenkitStroke[k]);

  const Harness = new Function(
    'MAX_DECODE_EDGE',
    'MAX_IMAGE_PIXELS',
    'LengthMetricsUnit',
    'util',
    'uniformTypeDescriptor',
    'fileIo',
    'fileUri',
    'image',
    'systemShare',
    'OffscreenCanvasRenderingContext2D',
    'RenderingContextSettings',
    'CanvasRenderingContext2D',
    'NativePenkitSession',
    'toastCenter',
    'Haptics',
    'tr',
    'nativeEnvironment',
    'TouchType',
    ...annKeys,
    ...penKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(
    2048,
    40000000,
    { PX: 0 },
    { generateRandomUUID: () => 'uuid-' + String(uuidSeq++) },
    { UniformDataType: { PNG: 'general.png' } },
    fileIo,
    { getUriFromPath: (p) => 'file://' + p },
    image,
    systemShare,
    OffscreenCanvasRenderingContext2D,
    RenderingContextSettings,
    CanvasRenderingContext2D,
    NativePenkitSession,
    { error: (m) => toasts.push(m) },
    {
      tap() {},
      tick() {},
      selection() {},
      success() { events.push({ kind: 'haptic', type: 'success' }); }
    },
    (k) => k,
    { isCompactSlab: false, dark: false },
    { Down: 0, Up: 1, Move: 2, Cancel: 3 },
    ...annVals,
    ...penVals
  );

  const harness = new Harness(new ArrayBuffer(16), (bytes, mime, name) => {
    events.push({ kind: 'onDone', byteLength: bytes.byteLength, mime, name });
  });

  return { harness, allocatedPixelMaps, events, toasts, writtenFiles, unlinkedFiles };
}

async function flushMicrotasks(n = 8) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('ImageAnnotationEditor releases outPixels even when packer.release rejects or createImagePacker throws', async () => {
  const { harness, allocatedPixelMaps } = loadEditorHarness({
    onPackerRelease: () => Promise.reject(new Error('packer_release_boom')),
    onSourceRelease: () => Promise.reject(new Error('source_release_boom'))
  });

  harness.aboutToAppear();
  await flushMicrotasks();
  assert.equal(harness.pixelsReady, true);

  const bytes = await harness.renderExportPng();
  assert.equal(bytes.byteLength, 4);
  const exportPm = allocatedPixelMaps.find((pm) => pm.tag.startsWith('export:'));
  assert.ok(exportPm);
  assert.equal(exportPm.released, true, 'outPixels must be released even if packer.release() rejects');

  // Synchronous throw in createImagePacker must still release outPixels.
  const h2 = loadEditorHarness({
    onCreateImagePacker() { throw new Error('packer_init_boom'); }
  });
  h2.harness.aboutToAppear();
  await flushMicrotasks();
  await assert.rejects(() => h2.harness.renderExportPng(), /packer_init_boom/);
  const exportPm2 = h2.allocatedPixelMaps.find((pm) => pm.tag.startsWith('export:'));
  assert.ok(exportPm2);
  assert.equal(exportPm2.released, true, 'outPixels must be released when createImagePacker throws');

  harness.aboutToDisappear();
  h2.harness.aboutToDisappear();
});

test('ImageAnnotationEditor fences shareAction and doneAction across sourceBytes switch and unmount', async () => {
  const pack1 = createDeferred();
  const pack2 = createDeferred();
  let packIdx = 0;

  const { harness, events, toasts, unlinkedFiles } = loadEditorHarness({
    onPackToData() {
      packIdx++;
      return packIdx === 1 ? pack1.promise : pack2.promise;
    }
  });

  harness.aboutToAppear();
  await flushMicrotasks();
  assert.equal(harness.pixelsReady, true);

  // Start doneAction on Image A (16 bytes), then switch sourceBytes to Image B (32 bytes) before pack finishes.
  const d1 = harness.doneAction();
  assert.equal(harness.exporting, true);

  harness.sourceBytes = new ArrayBuffer(32);
  harness.sourceName = 'photo-b.png';
  harness.sourceChanged();
  await flushMicrotasks();
  assert.equal(harness.exporting, false, 'switching sourceBytes must reset stale exporting lock');

  // Image A's pack resolves late -> must NOT call onDone with Image A bytes or trigger success haptics!
  pack1.resolve(new Uint8Array([1, 2, 3, 4]).buffer);
  await d1;
  await flushMicrotasks();
  assert.equal(events.filter((e) => e.kind === 'onDone').length, 0, 'stale Image A doneAction must not invoke onDone');
  assert.equal(events.filter((e) => e.kind === 'haptic' && e.type === 'success').length, 0);

  // Start shareAction on Image B, then unmount before pack finishes -> must NOT open ShareController or toast!
  const s1 = harness.shareAction();
  harness.aboutToDisappear();
  pack2.resolve(new Uint8Array([5, 6, 7, 8]).buffer);
  await s1;
  await flushMicrotasks();
  assert.equal(events.filter((e) => e.kind === 'shareShow').length, 0, 'post-unmount shareAction must not open ShareController');
  assert.equal(toasts.length, 0, 'post-unmount shareAction must not toast');
  assert.equal(unlinkedFiles.length, 0, 'aborted before file creation leaves no temp file');
});

test('seeded interleaving property: concurrent decode, source switch, share, done, and unmount never leak PixelMaps or stale exports', async () => {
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
    const rng = mulberry32(seed * 6421);
    const pendingDecodes = [];
    const pendingPacks = [];
    const pendingWrites = [];
    const pendingShares = [];
    let mounted = true;
    let imgSizeBytes = 16;

    const { harness, allocatedPixelMaps, events, toasts, writtenFiles } = loadEditorHarness({
      onCreatePixelMap(pm) {
        const d = createDeferred();
        pendingDecodes.push({ d, pm });
        return d.promise;
      },
      onPackToData(outPixels) {
        const d = createDeferred();
        pendingPacks.push({ d, sourceTag: outPixels.tag, ticketAtStart: harness.decodeTicket });
        return d.promise;
      },
      onPackerRelease: () => (rng() < 0.3 ? Promise.reject(new Error('rel_err')) : Promise.resolve()),
      onFileWrite() {
        const d = createDeferred();
        pendingWrites.push({ d });
        return d.promise;
      },
      onShareShow() {
        const d = createDeferred();
        pendingShares.push({ d });
        return d.promise;
      }
    });

    harness.aboutToAppear();
    await flushMicrotasks(4);
    if (pendingDecodes.length > 0) {
      const init = pendingDecodes.shift();
      init.d.resolve(init.pm);
      await flushMicrotasks(4);
    }

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.16 && mounted) {
        imgSizeBytes += 8;
        harness.sourceBytes = new ArrayBuffer(imgSizeBytes);
        harness.sourceName = `img-${imgSizeBytes}.png`;
        harness.sourceChanged();
      } else if (r < 0.30 && mounted) {
        void harness.doneAction();
      } else if (r < 0.44 && mounted) {
        void harness.shareAction();
      } else if (r < 0.50 && mounted) {
        mounted = false;
        harness.aboutToDisappear();
      } else if (r < 0.65 && pendingDecodes.length > 0) {
        const idx = Math.floor(rng() * pendingDecodes.length);
        const item = pendingDecodes.splice(idx, 1)[0];
        if (rng() < 0.15) item.d.reject(new Error('decode_fail'));
        else item.d.resolve(item.pm);
        await flushMicrotasks(4);
      } else if (r < 0.80 && pendingPacks.length > 0) {
        const idx = Math.floor(rng() * pendingPacks.length);
        const item = pendingPacks.splice(idx, 1)[0];
        const doneBefore = events.filter((e) => e.kind === 'onDone').length;
        const shareBefore = events.filter((e) => e.kind === 'shareShow').length;
        const stale = !mounted || item.ticketAtStart !== harness.decodeTicket;
        if (rng() < 0.25) item.d.reject(new Error('pack_fail'));
        else item.d.resolve(new Uint8Array([1, 2, 3, 4]).buffer);
        await flushMicrotasks(4);
        if (stale) {
          assert.equal(events.filter((e) => e.kind === 'onDone').length, doneBefore, `seed=${seed} step=${step}: stale doneAction fired onDone`);
          assert.equal(events.filter((e) => e.kind === 'shareShow').length, shareBefore, `seed=${seed} step=${step}: stale shareAction opened ShareController`);
        }
      } else if (r < 0.90 && pendingWrites.length > 0) {
        const idx = Math.floor(rng() * pendingWrites.length);
        const item = pendingWrites.splice(idx, 1)[0];
        const shareBefore = events.filter((e) => e.kind === 'shareShow').length;
        if (rng() < 0.2) item.d.reject(new Error('write_fail'));
        else item.d.resolve(4);
        await flushMicrotasks(4);
        if (!mounted) {
          assert.equal(events.filter((e) => e.kind === 'shareShow').length, shareBefore, `seed=${seed} step=${step}: unmounted write opened ShareController`);
        }
      } else if (pendingShares.length > 0) {
        const idx = Math.floor(rng() * pendingShares.length);
        const item = pendingShares.splice(idx, 1)[0];
        if (rng() < 0.3) item.d.reject(new Error('share_cancel'));
        else item.d.resolve();
        await flushMicrotasks(4);
      }
    }

    if (mounted) {
      mounted = false;
      harness.aboutToDisappear();
    }
    while (pendingDecodes.length > 0) {
      const item = pendingDecodes.pop();
      item.d.resolve(item.pm);
      await flushMicrotasks(4);
    }
    while (pendingPacks.length > 0) {
      pendingPacks.pop().d.resolve(new Uint8Array([1, 2, 3, 4]).buffer);
      await flushMicrotasks(4);
    }
    while (pendingWrites.length > 0) {
      pendingWrites.pop().d.resolve(4);
      await flushMicrotasks(4);
    }
    while (pendingShares.length > 0) {
      pendingShares.pop().d.resolve();
      await flushMicrotasks(4);
    }
    await flushMicrotasks(6);

    // Every allocated PixelMap must be released after unmount and drain!
    for (const pm of allocatedPixelMaps) {
      assert.equal(pm.released, true, `seed=${seed}: native PixelMap ${pm.tag} leaked without release()`);
    }
    void toasts;
    void writtenFiles;
  }
});
