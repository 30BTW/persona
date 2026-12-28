import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as BotmuxPresentation from '../entry/src/main/ets/core/BotmuxPresentation.ts';

const viewPath = new URL('../entry/src/main/ets/components/BotmuxMessagesView.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function loadBotmuxHarness({ onReadOriginal } = {}) {
  const source = readFileSync(viewPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct BotmuxMessagesView {');
  const bodyStart = source.indexOf('  @Local private env:', structStart);
  const buildStart = source.indexOf('  build() {', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && buildStart > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, buildStart)
    .replace(/@Local\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const calls = [];
  const wrapped = `class Harness {
  itemId = 'msg-a';
  role = 'user';
  rawText = 'clipped preview A';
  botmux = { kind: 'trigger', text: 'hello', mentions: [], attachments: 0 };
  at = 0;
  locale = 'en-US';
  clipped = true;
  workspaceRoot = '';
  onReadOriginal = async () => this._readOriginal();
  onOpenFile = () => {};
  onLink = () => {};
  constructor(readOriginal) {
    this._readOriginal = readOriginal;
  }
${methodsSrc}
}`;

  const keys = Object.keys(BotmuxPresentation);
  const vals = keys.map((k) => BotmuxPresentation[k]);

  const Harness = new Function(
    'i18n',
    'tr',
    'nativeEnvironment',
    ...keys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(
    { System: { getSystemLanguage: () => 'en-US' } },
    (k) => k,
    { isCompactSlab: false, dark: false },
    ...vals
  );

  const harness = new Harness(() => {
    const rec = { itemId: harness.itemId, rawText: harness.rawText };
    calls.push(rec);
    if (onReadOriginal) return onReadOriginal(rec);
    return Promise.resolve('full text for ' + rec.itemId);
  });

  return { harness, calls, source };
}

async function flushMicrotasks(n = 6) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('BotmuxMessagesView fences A -> B -> A row recycling and same-itemId rawText changes', async () => {
  const reqA1 = createDeferred();
  const reqA2 = createDeferred();
  let callNum = 0;

  const { harness, source } = loadBotmuxHarness({
    onReadOriginal() {
      callNum++;
      return callNum === 1 ? reqA1.promise : reqA2.promise;
    }
  });

  if (typeof harness.aboutToAppear === 'function') harness.aboutToAppear();

  // 1. Expand clipped original on msg-a (reqA1 starts).
  const p1 = harness.loadRawIfClipped();
  assert.equal(harness.loadingFull, true);

  // 2. Row recycles to msg-b, then recycles BACK to msg-a (e.g. scrolling back or switching chats with same itemId).
  harness.itemId = 'msg-b';
  harness.rawText = 'clipped preview B';
  harness.aboutToReuse();
  assert.equal(harness.loadingFull, false);

  harness.itemId = 'msg-a';
  harness.rawText = 'clipped preview A2';
  harness.aboutToReuse();
  const p2 = harness.loadRawIfClipped();
  assert.equal(harness.loadingFull, true);

  // 3. Stale reqA1 resolves late with stale text: MUST NOT overwrite fullText or clear loadingFull while reqA2 is active!
  reqA1.resolve('STALE A1 FULL TEXT');
  await p1;
  await flushMicrotasks();

  assert.equal(harness.fullText, '', 'stale reqA1 after A->B->A reuse must not overwrite fullText');
  assert.equal(harness.loadingFull, true, 'stale reqA1 finally must not clear active reqA2 loadingFull');

  // 4. Active reqA2 resolves cleanly.
  reqA2.resolve('FRESH A2 FULL TEXT');
  await p2;
  await flushMicrotasks();
  assert.equal(harness.fullText, 'FRESH A2 FULL TEXT');
  assert.equal(harness.loadingFull, false);

  // 5. Same itemId updated with new rawText (e.g. different session reusing same id) must reset cached fullText.
  harness.rawText = 'different conversation same id';
  harness.itemChanged();
  assert.equal(harness.fullText, '', 'changing rawText must clear stale cached fullText');

  assert.match(source, /aboutToDisappear\s*\(\)/, 'component must implement aboutToDisappear');
  assert.match(source, /@Monitor\([^)]*'rawText'[^)]*\)/, 'Monitor must observe rawText');
});

test('BotmuxMessagesView fences post-unmount and post-recycle original loads', async () => {
  const req1 = createDeferred();
  const { harness } = loadBotmuxHarness({
    onReadOriginal() { return req1.promise; }
  });

  if (typeof harness.aboutToAppear === 'function') harness.aboutToAppear();
  const p1 = harness.loadRawIfClipped();
  assert.equal(harness.loadingFull, true);

  // Unmount while in flight: late rejection must not write fullError.
  if (typeof harness.aboutToDisappear === 'function') harness.aboutToDisappear();
  req1.reject(new Error('aborted'));
  await p1;
  await flushMicrotasks();

  assert.equal(harness.fullError, '', 'post-unmount rejection must not stamp fullError');
  assert.equal(harness.loadingFull, false, 'aboutToDisappear must clear loadingFull');
});

test('seeded interleaving property: concurrent A->B->A reuse, rawText updates, unmount, and out-of-order loads never leak stale fullText or fullError', async () => {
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
    const rng = mulberry32(seed * 6733);
    const pending = [];
    let mounted = true;
    let genTag = 0;

    const { harness } = loadBotmuxHarness({
      onReadOriginal(rec) {
        const d = createDeferred();
        const tag = `full:${rec.itemId}:${rec.rawText}`;
        pending.push({ d, rec, tag });
        return d.promise;
      }
    });

    if (typeof harness.aboutToAppear === 'function') harness.aboutToAppear();
    const ids = ['msg-a', 'msg-b'];

    for (let step = 0; step < 35; step++) {
      const r = rng();
      if (r < 0.28 && mounted) {
        void harness.loadRawIfClipped();
      } else if (r < 0.50 && mounted) {
        genTag++;
        harness.itemId = ids[Math.floor(rng() * ids.length)];
        harness.rawText = `raw-${harness.itemId}-${genTag}`;
        harness.clipped = true;
        if (rng() < 0.5) harness.aboutToReuse();
        else harness.itemChanged();
      } else if (r < 0.58 && mounted) {
        mounted = false;
        if (typeof harness.aboutToDisappear === 'function') harness.aboutToDisappear();
      } else if (r < 0.64 && !mounted) {
        mounted = true;
        genTag++;
        harness.itemId = ids[Math.floor(rng() * ids.length)];
        harness.rawText = `raw-${harness.itemId}-${genTag}`;
        harness.aboutToReuse();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rng() < 0.3) item.d.reject(new Error('err'));
        else item.d.resolve(item.tag);
        await flushMicrotasks(4);
      }

      if (mounted && harness.fullText) {
        const expected = `full:${harness.itemId}:${harness.rawText}`;
        assert.equal(
          harness.fullText,
          expected,
          `seed=${seed} step=${step}: leaked stale fullText ${harness.fullText} into ${expected}`
        );
      }
      if (!mounted) {
        assert.equal(harness.loadingFull, false, `seed=${seed} step=${step}: unmounted row kept loadingFull=true`);
      }
    }

    while (pending.length > 0) {
      pending.pop().d.resolve('late');
      await flushMicrotasks(4);
    }
  }
});
