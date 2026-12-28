import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as Uploads from '../entry/src/main/ets/core/ExtensionPageUploads.ts';

const pagePath = new URL('../entry/src/main/ets/components/ExtensionPage.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function loadExtensionPageHarness({ onSelect, onOpen, onStat, onRead } = {}) {
  const source = readFileSync(pagePath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct ExtensionPage {');
  const bodyStart = source.indexOf('  @Local extensionUI:', structStart);
  const buildStart = source.indexOf('  build() {', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && buildStart > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, buildStart)
    .replace(/@Local\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const events = [];
  const alerts = [];
  const openFds = new Set();
  let nextFd = 100;

  const fileIo = {
    OpenMode: { READ_ONLY: 0 },
    async open(uri, mode) {
      events.push({ kind: 'open', uri, mode });
      if (onOpen) {
        const res = await onOpen(uri, mode);
        openFds.add(res.fd);
        return res;
      }
      const fd = nextFd++;
      openFds.add(fd);
      return { fd };
    },
    async stat(fdOrPath) {
      events.push({ kind: 'stat', arg: fdOrPath, argType: typeof fdOrPath });
      if (typeof fdOrPath === 'string' && fdOrPath.startsWith('file://')) {
        const err = new Error('ENOENT: content URI cannot be passed directly to fileIo.stat');
        err.code = 13900002;
        throw err;
      }
      if (onStat) return onStat(fdOrPath);
      return { size: 128 };
    },
    async read(fd, buf, opts) {
      events.push({ kind: 'read', fd, opts });
      if (onRead) return onRead(fd, buf, opts);
      const u8 = new Uint8Array(buf);
      for (let i = 0; i < u8.length; i++) u8[i] = (opts.offset + i) & 255;
      return u8.length;
    },
    async close(fd) {
      events.push({ kind: 'close', fd });
      openFds.delete(fd);
    }
  };

  const picker = {
    DocumentSelectOptions: class {
      maxSelectNumber = 1;
      fileSuffixFilters = [];
    },
    DocumentViewPicker: class {
      constructor(host) { this.host = host; }
      async select(options) {
        events.push({ kind: 'select', options });
        if (onSelect) return onSelect(options);
        return ['file://docs/storage/Users/currentUser/report%201.pdf'];
      }
    }
  };

  class ExtensionUIModel {
    pageTitle = 'Ext Page';
    view = {};
    confirmationToken = '';
    confirmationTitle = 'Confirm';
    confirmationText = 'Proceed?';
    setNavigationHandler() {}
    setUploadSpec() {}
    setUploadPicker(fn) { this._picker = fn; }
    bind() {}
    invalidateAuthorization() { events.push({ kind: 'invalidateAuth' }); }
    setVisible(v) { events.push({ kind: 'setVisible', v }); }
    dispose() { events.push({ kind: 'dispose' }); }
    refresh() {}
    connectionChanged() {}
    confirmAction(token, approved) {
      events.push({ kind: 'confirmAction', token, approved });
    }
  }

  const wrapped = `class Harness {
  model = { connected: true, features: [], profile: { id: 'hub-1' } };
  extensionId = 'ext-1';
  uiId = 'main';
  state = '';
  context = {};
  initialView = undefined;
  compact = false;
  inboxSources = false;
  healthIntake = false;
  active = true;
  authorized = true;
  conversationHost = undefined;
  refreshRevision = 0;
  uploadSpec = { maxFiles: 2, accept: ['.pdf'], maxBytes: 1048576 };
  onTitle = () => {};
  onNavigate = () => {};
  onLink = () => {};
  onBack = () => {};
  onViewState = () => {};
  getUIContext() {
    return {
      getHostContext: () => ({ ability: 'host' }),
      showAlertDialog: (cfg) => { __alerts.push(cfg); }
    };
  }
${methodsSrc}
}`;

  const uploadKeys = Object.keys(Uploads);
  const uploadVals = uploadKeys.map((k) => Uploads[k]);

  const Harness = new Function(
    '__alerts',
    'fileIo',
    'picker',
    'ExtensionUIModel',
    'Wire',
    'Tokens',
    'tr',
    'nativeEnvironment',
    ...uploadKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(
    alerts,
    fileIo,
    picker,
    ExtensionUIModel,
    { text: () => '' },
    { isCompactWidth: () => false },
    (k) => k,
    { isCompactSlab: false, dark: false },
    ...uploadVals
  );

  const harness = new Harness();
  return { harness, events, alerts, openFds };
}

async function flushMicrotasks(n = 6) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('ExtensionPage.pickUploadFiles opens content URI before stat(fd), closes fd, caps maxFiles, and validates readChunk bounds', async () => {
  const { harness, events, openFds } = loadExtensionPageHarness({
    onSelect: async () => [
      'file://docs/storage/Users/currentUser/a%20file.pdf',
      'file://docs/storage/Users/currentUser/b.pdf',
      'file://docs/storage/Users/currentUser/extra-ignored.pdf'
    ],
    onRead: async (_fd, buf, opts) => {
      if (opts.offset === 999) return buf.byteLength + 10; // buggy over-read
      const u8 = new Uint8Array(buf);
      u8.fill(7);
      return u8.length;
    }
  });

  harness.aboutToAppear();
  const files = await harness.pickUploadFiles({ maxFiles: 2, accept: ['.pdf'], maxBytes: 1024 });

  assert.equal(files.length, 2, 'must cap selected URIs to spec.maxFiles and succeed on file:// content URIs');
  assert.equal(files[0].name, 'a file.pdf');
  assert.equal(files[0].size, 128);
  assert.equal(openFds.size, 0, 'every fd opened for stat must be closed');
  const statCalls = events.filter((e) => e.kind === 'stat');
  assert.equal(statCalls.length, 2);
  assert.ok(statCalls.every((c) => c.argType === 'number'), 'fileIo.stat must receive numeric fd, not content URI');

  // readChunk normal read, zero-length read, negative bounds, and over-read protection.
  const chunk = await files[0].readChunk(0, 4);
  assert.deepEqual([...new Uint8Array(chunk)], [7, 7, 7, 7]);
  const empty = await files[0].readChunk(0, 0);
  assert.equal(empty.byteLength, 0);
  await assert.rejects(() => files[0].readChunk(-1, 4), /upload_read_failed/);
  await assert.rejects(() => files[0].readChunk(0, -5), /upload_read_failed/);
  await assert.rejects(() => files[0].readChunk(999, 4), /upload_read_failed/);
  assert.equal(openFds.size, 0, 'all fds closed after readChunk errors');
});

test('ExtensionPage fences pickUploadFiles and confirmationChanged across unauthorized, rebind, and unmount', async () => {
  const selectDef = createDeferred();
  const { harness, events, alerts, openFds } = loadExtensionPageHarness({
    onSelect: () => selectDef.promise
  });

  harness.aboutToAppear();

  // Start picker, then rebind/switch extension before picker returns -> must return [] without opening files.
  const pickPromise = harness.pickUploadFiles({ maxFiles: 1, accept: [], maxBytes: 1024 });
  harness.extensionId = 'ext-2';
  harness.inputChanged();
  selectDef.resolve(['file://docs/storage/Users/currentUser/secret.pdf']);
  const picked = await pickPromise;
  assert.deepEqual(picked, [], 'rebound page must discard stale picker selection');
  assert.equal(events.filter((e) => e.kind === 'open').length, 0, 'abandoned picker must not open files');
  assert.equal(openFds.size, 0);

  // Unauthorized page must NOT show confirmation AlertDialog.
  harness.authorized = false;
  harness.activeChanged();
  harness.extensionUI.confirmationToken = 'tok-unauth';
  harness.confirmationChanged();
  assert.equal(alerts.length, 0, 'unauthorized ExtensionPage must not open confirmation dialog');

  // Authorized page opens dialog, then becomes unauthorized / unmounts before confirm tap -> confirmAction(true) blocked!
  harness.authorized = true;
  harness.activeChanged();
  harness.extensionUI.confirmationToken = 'tok-live';
  harness.confirmationChanged();
  assert.equal(alerts.length, 1);

  harness.authorized = false;
  harness.activeChanged();
  alerts[0].secondaryButton.action();
  assert.equal(
    events.filter((e) => e.kind === 'confirmAction' && e.approved === true).length,
    0,
    'stale confirmation dialog must not approve after losing authorization'
  );
});

test('seeded interleaving property: concurrent pickUploadFiles, confirmations, rebinds, auth flips, and unmount never leak fds or approve stale tokens', async () => {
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
    const rng = mulberry32(seed * 3571);
    const pendingSelects = [];
    const pendingOpens = [];
    let nextFd = 1;
    let tokSeq = 1;
    let mounted = true;
    let epochCount = 0;

    const { harness, events, alerts, openFds } = loadExtensionPageHarness({
      onSelect() {
        const d = createDeferred();
        pendingSelects.push({ d, startEpoch: epochCount });
        return d.promise;
      },
      onOpen() {
        const d = createDeferred();
        pendingOpens.push({ d, fd: nextFd++ });
        return d.promise;
      }
    });

    harness.aboutToAppear();
    const pickResults = [];
    const dialogOrigins = [];

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.2 && mounted) {
        const startEpoch = epochCount;
        const p = harness.pickUploadFiles({ maxFiles: 2, accept: [], maxBytes: 1024 })
          .then((res) => ({ res, startEpoch }));
        pickResults.push(p);
      } else if (r < 0.36 && mounted) {
        const alertsBefore = alerts.length;
        harness.extensionUI.confirmationToken = 'tok-' + String(tokSeq++);
        harness.confirmationChanged();
        if (alerts.length > alertsBefore) {
          assert.equal(harness.authorized, true, `seed=${seed} step=${step}: dialog opened while unauthorized`);
          dialogOrigins.push({ cfg: alerts[alerts.length - 1], epoch: epochCount, token: harness.extensionUI.confirmationToken });
        }
      } else if (r < 0.50 && dialogOrigins.length > 0) {
        const pick = dialogOrigins[Math.floor(rng() * dialogOrigins.length)];
        const approvedBefore = events.filter((e) => e.kind === 'confirmAction' && e.approved === true).length;
        const stale = !mounted || !harness.authorized || pick.epoch !== epochCount;
        pick.cfg.secondaryButton.action();
        if (stale) {
          assert.equal(
            events.filter((e) => e.kind === 'confirmAction' && e.approved === true).length,
            approvedBefore,
            `seed=${seed} step=${step}: stale dialog approved confirmation`
          );
        }
      } else if (r < 0.62 && mounted) {
        epochCount++;
        harness.extensionId = 'ext-' + String(epochCount);
        harness.inputChanged();
      } else if (r < 0.72 && mounted) {
        harness.authorized = !harness.authorized;
        if (!harness.authorized) epochCount++;
        harness.activeChanged();
      } else if (r < 0.78 && mounted) {
        mounted = false;
        epochCount++;
        harness.aboutToDisappear();
      } else if (r < 0.90 && pendingSelects.length > 0) {
        const idx = Math.floor(rng() * pendingSelects.length);
        const item = pendingSelects.splice(idx, 1)[0];
        item.d.resolve(['file://docs/storage/Users/currentUser/f.pdf']);
        await flushMicrotasks(4);
      } else if (pendingOpens.length > 0) {
        const idx = Math.floor(rng() * pendingOpens.length);
        const item = pendingOpens.splice(idx, 1)[0];
        if (rng() < 0.2) item.d.reject(new Error('open_fail'));
        else item.d.resolve({ fd: item.fd });
        await flushMicrotasks(4);
      }
    }

    while (pendingSelects.length > 0) {
      pendingSelects.pop().d.resolve([]);
      await flushMicrotasks(4);
    }
    while (pendingOpens.length > 0) {
      const item = pendingOpens.pop();
      item.d.resolve({ fd: item.fd });
      await flushMicrotasks(4);
    }
    await Promise.allSettled(pickResults);
    await flushMicrotasks(4);

    assert.equal(openFds.size, 0, `seed=${seed}: leaked open file descriptors`);
    assert.ok(
      events.filter((e) => e.kind === 'stat').every((e) => e.argType === 'number'),
      `seed=${seed}: stat called with non-fd argument`
    );
  }
});
