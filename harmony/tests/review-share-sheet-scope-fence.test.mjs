import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as ReviewShares from '../entry/src/main/ets/core/ReviewShares.ts';

const sheetPath = new URL('../entry/src/main/ets/components/ReviewShareSheet.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeDraft(id, title = `Doc ${id}`, markdown = `Body for ${id}`, supersedes = undefined) {
  return {
    source_kind: 'document',
    source_machine: 'mac-1',
    source_session: 'sess-1',
    source_item_id: id,
    title,
    markdown,
    supersedes_snapshot_id: supersedes
  };
}

function makeCreateResult(id, url = `https://review.example/r/${id}`) {
  return {
    review: { id, title: `Created ${id}` },
    public_url: url
  };
}

function loadReviewShareHarness({ onCreateShare, onPaste, onSystemShare } = {}) {
  const source = readFileSync(sheetPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct ReviewShareSheet {');
  const bodyStart = source.indexOf('  @Local private env:', structStart);
  const firstBuilder = source.indexOf('  @Builder createdView(', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && firstBuilder > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, firstBuilder)
    .replace(/@Local\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const events = [];
  const toasts = [];
  let connGen = 1;
  let activeScope = 'hub-1:mgr-a';

  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: 'mgr-a' },
    connectionGeneration: () => connGen,
    scope: () => activeScope,
    owns: (g, s) => g === connGen && s === activeScope,
    isExternalReviewModuleAllowed: () => true,
    _switchHub(hub, mgr) {
      connGen++;
      activeScope = `${hub}:${mgr}`;
      model.profile = { id: hub, manager: mgr };
    }
  };

  const store = {
    mutating: false,
    mutationError: '',
    attach() {
      return () => { events.push({ kind: 'releaseStore' }); };
    },
    configure(m) {
      events.push({ kind: 'configure', scope: m.scope(), gen: m.connectionGeneration() });
    },
    clearLastCreated() {
      events.push({ kind: 'clearLastCreated' });
    },
    createShare(title, draft, passcode, expiresInHours, confirmed, owner) {
      const rec = {
        kind: 'createShare',
        title,
        draftId: draft.source_item_id,
        passcode,
        expiresInHours,
        confirmed,
        scope: owner.scope(),
        gen: owner.connectionGeneration()
      };
      events.push(rec);
      if (onCreateShare) return onCreateShare(rec);
      return Promise.resolve(makeCreateResult(draft.source_item_id));
    }
  };

  const pasteboard = {
    MIMETYPE_TEXT_PLAIN: 'text/plain',
    createData: (_mime, value) => ({ value }),
    getSystemPasteboard: () => ({
      setData(data) {
        events.push({ kind: 'paste', value: data.value });
        if (onPaste) return onPaste(data.value);
        return Promise.resolve();
      }
    })
  };

  const systemShare = {
    SharedData: class { constructor(record) { this.record = record; } },
    ShareController: class {
      constructor(data) { this.data = data; }
      show() {
        events.push({ kind: 'systemShare', content: this.data.record.content });
        if (onSystemShare) return onSystemShare(this.data.record.content);
        return Promise.resolve();
      }
    }
  };

  const wrapped = `class Harness {
  model;
  store;
  draft;
  existingReviewId = '';
  onClose = () => {};
  onCreated = (res) => { this._onCreated(res); };
  onOpenReviewCenter = () => {};
  constructor(model, store, draft, onCreated) {
    this.model = model;
    this.store = store;
    this.draft = draft;
    this._onCreated = onCreated;
  }
  getUIContext() {
    return { getHostContext: () => ({ openLink: () => Promise.resolve() }) };
  }
${methodsSrc}
}`;

  const shareKeys = Object.keys(ReviewShares);
  const shareVals = shareKeys.map((k) => ReviewShares[k]);

  const Harness = new Function(
    'pasteboard',
    'systemShare',
    'uniformTypeDescriptor',
    'toastCenter',
    'Haptics',
    'tr',
    'nativeEnvironment',
    ...shareKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(
    pasteboard,
    systemShare,
    { UniformDataType: { PLAIN_TEXT: 'general.plain-text' } },
    { success: (m) => toasts.push(m) },
    {
      tap() { events.push({ kind: 'haptic', type: 'tap' }); },
      success() { events.push({ kind: 'haptic', type: 'success' }); }
    },
    (k) => k,
    { isCompactSlab: false, dark: false },
    ...shareVals
  );

  const harness = new Harness(model, store, makeDraft('doc-a'), (res) => {
    events.push({ kind: 'onCreated', result: res });
  });

  return { harness, model, store, events, toasts, source };
}

async function flushMicrotasks(n = 6) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('ReviewShareSheet scrubs secret URL/passcode on Hub or draft switch while surviving same-draft re-render', async () => {
  const { harness, model, source } = loadReviewShareHarness();

  harness.aboutToAppear();
  harness.passcodeInput = 'secret123';
  harness.confirmed = true;
  await harness.submit();
  assert.equal(harness.created?.review?.id, 'doc-a');
  assert.equal(harness.createdPasscode, 'secret123');

  // Same-document re-render (RemoteDocumentPage creates fresh shareDraft() with updated supersedes_snapshot_id)
  // must NOT wipe the newly created share banner.
  harness.draft = makeDraft('doc-a', 'Doc doc-a', 'Body for doc-a', 'snap-new');
  harness.syncReviewStore();
  assert.equal(harness.created?.review?.id, 'doc-a', 'same-draft re-render must preserve created share result');
  assert.equal(harness.createdPasscode, 'secret123');

  // Switching Hubs MUST scrub Hub 1's created share URL and passcode.
  model._switchHub('hub-2', 'mgr-b');
  harness.syncReviewStore();
  assert.equal(harness.created, undefined, 'Hub switch must clear previous Hub created review link');
  assert.equal(harness.createdPasscode, '', 'Hub switch must scrub previous Hub created passcode');
  assert.equal(harness.passcodeInput, '', 'Hub switch must scrub typed passcodeInput');
  assert.equal(harness.confirmed, false, 'Hub switch must reset confirmation checkbox');

  // Switching to a different draft must also reset title, localAssetCount, and passcode.
  harness.passcodeInput = 'another456';
  harness.draft = makeDraft('doc-b', 'Doc B', 'Look at ![a](/tmp/a.png)');
  harness.syncReviewStore();
  assert.equal(harness.titleInput, 'Doc B');
  assert.equal(harness.passcodeInput, '', 'draft switch must clear passcodeInput');
  assert.equal(harness.localAssetCount, 1, 'draft switch must recompute localAssetCount');

  assert.match(source, /@Monitor\([^)]*'model\.demo'[^)]*\)/, 'Monitor must observe model.demo');
  assert.match(source, /@Monitor\([^)]*'draft'[^)]*\)/, 'Monitor must observe draft changes');
});

test('ReviewShareSheet deduplicates concurrent submit, fences Hub switch/unmount, and scrubs passcodes on disappear', async () => {
  const req1 = createDeferred();
  const paste1 = createDeferred();
  const share1 = createDeferred();

  const { harness, model, events, toasts } = loadReviewShareHarness({
    onCreateShare() { return req1.promise; },
    onPaste() { return paste1.promise; },
    onSystemShare() { return share1.promise; }
  });

  harness.aboutToAppear();
  harness.passcodeInput = 'topsecret';
  harness.confirmed = true;

  // Double-tap submit before store.mutating is flipped by async createShare: must send only 1 request.
  const p1 = harness.submit();
  const p2 = harness.submit();
  assert.equal(
    events.filter((e) => e.kind === 'createShare').length,
    1,
    'synchronous local submitting lock must block duplicate createShare calls'
  );

  // Switch Hub while createShare is in flight -> late resolution must NOT write created/passcode or fire onCreated.
  model._switchHub('hub-2', 'mgr-b');
  harness.syncReviewStore();
  req1.resolve(makeCreateResult('doc-a', 'https://review.example/r/hub1-secret'));
  await Promise.all([p1, p2]);
  await flushMicrotasks();

  assert.equal(harness.created, undefined, 'stale Hub-1 createShare must not populate Hub-2 created state');
  assert.equal(harness.createdPasscode, '', 'stale Hub-1 createShare must not populate Hub-2 createdPasscode');
  assert.equal(events.filter((e) => e.kind === 'onCreated').length, 0, 'stale createShare must not fire onCreated');

  // Start async system share + paste, then switch Hub -> rejection must NOT fall back to copying old link or toasting.
  const sPromise = harness.shareLinkViaSystem('https://review.example/r/hub2-secret');
  harness.copyPlainText('https://review.example/r/hub2-secret', 'review_share_link_copied');
  model._switchHub('hub-3', 'mgr-c');
  harness.syncReviewStore();
  share1.reject(new Error('share_cancelled'));
  paste1.resolve();
  await sPromise;
  await flushMicrotasks();

  assert.equal(toasts.length, 0, 'stale paste/share completion after Hub switch must not toast');
  assert.equal(events.filter((e) => e.kind === 'paste').length, 1, 'stale share rejection must not trigger fallback copy');

  // Unmount must scrub sensitive passcode fields.
  harness.passcodeInput = 'ephemeral99';
  harness.createdPasscode = 'created99';
  harness.created = makeCreateResult('doc-c');
  harness.aboutToDisappear();
  assert.equal(harness.passcodeInput, '', 'aboutToDisappear must scrub passcodeInput');
  assert.equal(harness.createdPasscode, '', 'aboutToDisappear must scrub createdPasscode');
  assert.equal(harness.created, undefined, 'aboutToDisappear must clear created result');
});

test('seeded interleaving property: concurrent submits, Hub/draft switches, shares, and unmount never leak secrets across scopes', async () => {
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
    const rng = mulberry32(seed * 7331);
    const pendingCreates = [];
    const pendingPastes = [];
    const submitPromises = [];
    const activeCreateKeys = new Set();
    let mounted = true;

    const { harness, model, events, toasts } = loadReviewShareHarness({
      onCreateShare(rec) {
        const key = `${rec.scope}|${rec.gen}|${rec.draftId}`;
        assert.equal(activeCreateKeys.has(key), false, `seed=${seed}: duplicate in-flight createShare for ${key}`);
        activeCreateKeys.add(key);
        const d = createDeferred();
        pendingCreates.push({ d, rec, key });
        return d.promise;
      },
      onPaste(val) {
        const d = createDeferred();
        pendingPastes.push({ d, val, scope: model.scope(), gen: model.connectionGeneration() });
        return d.promise;
      }
    });

    harness.aboutToAppear();
    const docs = ['doc-a', 'doc-b', 'doc-c'];

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.22 && mounted) {
        harness.passcodeInput = 'pw-' + model.scope() + '-' + harness.draft.source_item_id;
        harness.confirmed = true;
        submitPromises.push(harness.submit());
      } else if (r < 0.36 && mounted) {
        model._switchHub(rng() < 0.5 ? 'hub-1' : 'hub-2', rng() < 0.5 ? 'mgr-a' : 'mgr-b');
        harness.syncReviewStore();
      } else if (r < 0.50 && mounted) {
        const docId = docs[Math.floor(rng() * docs.length)];
        harness.draft = makeDraft(docId, `Doc ${docId}`, `Body for ${docId}`, rng() < 0.5 ? 'sup-1' : 'sup-2');
        harness.syncReviewStore();
      } else if (r < 0.62 && mounted) {
        harness.copyPlainText('https://review.example/r/x', 'review_share_link_copied');
      } else if (r < 0.68 && mounted) {
        mounted = false;
        harness.aboutToDisappear();
      } else if (r < 0.86 && pendingCreates.length > 0) {
        const idx = Math.floor(rng() * pendingCreates.length);
        const item = pendingCreates.splice(idx, 1)[0];
        activeCreateKeys.delete(item.key);
        const createdBefore = events.filter((e) => e.kind === 'onCreated').length;
        const stale = !mounted || !model.owns(item.rec.gen, item.rec.scope) ||
          harness.draft.source_item_id !== item.rec.draftId;
        item.d.resolve(makeCreateResult(item.rec.draftId, `https://review.example/r/${item.rec.scope}/${item.rec.draftId}`));
        await flushMicrotasks(4);
        if (stale) {
          assert.equal(
            events.filter((e) => e.kind === 'onCreated').length,
            createdBefore,
            `seed=${seed} step=${step}: stale createShare fired onCreated`
          );
        }
      } else if (pendingPastes.length > 0) {
        const idx = Math.floor(rng() * pendingPastes.length);
        const item = pendingPastes.splice(idx, 1)[0];
        const toastsBefore = toasts.length;
        const stale = !mounted || !model.owns(item.gen, item.scope);
        item.d.resolve();
        await flushMicrotasks(4);
        if (stale) {
          assert.equal(toasts.length, toastsBefore, `seed=${seed} step=${step}: stale paste leaked toast`);
        }
      }

      // Invariant: displayed created result & passcode must match active scope and draft, and be scrubbed when unmounted.
      if (!mounted) {
        assert.equal(harness.created, undefined, `seed=${seed} step=${step}: unmounted sheet retained created`);
        assert.equal(harness.createdPasscode, '', `seed=${seed} step=${step}: unmounted sheet retained createdPasscode`);
        assert.equal(harness.passcodeInput, '', `seed=${seed} step=${step}: unmounted sheet retained passcodeInput`);
      } else if (harness.created) {
        const wantUrl = `https://review.example/r/${model.scope()}/${harness.draft.source_item_id}`;
        assert.equal(harness.created.public_url, wantUrl, `seed=${seed} step=${step}: cross-scope created URL leaked`);
      }
    }

    while (pendingCreates.length > 0) {
      const item = pendingCreates.pop();
      activeCreateKeys.delete(item.key);
      item.d.resolve(undefined);
    }
    while (pendingPastes.length > 0) pendingPastes.pop().d.resolve();
    await Promise.all(submitPromises);
    await flushMicrotasks(4);
  }
});
