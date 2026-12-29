import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const sheetPath = new URL('../entry/src/main/ets/components/WeeklyReviewCallSheet.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeReview(id) {
  return {
    id,
    title: `Review ${id}`,
    version: 1,
    state: 'ready',
    pages: [{ kind: 'highlights', title: `Slide ${id}`, lead: '', measures: [], items: [], days: [] }]
  };
}

function loadSheetHarness({ onLoadAll, onLoadReview } = {}) {
  const source = readFileSync(sheetPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct WeeklyReviewCallSheet {');
  const bodyStart = source.indexOf('  @Local private store:', structStart);
  const firstBuilder = source.indexOf('  @Builder slideCard(', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && firstBuilder > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, firstBuilder)
    .replace(/@Local\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const events = [];
  let connGen = 1;
  let activeScope = 'hub-1:mgr-a';

  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: 'mgr-a' },
    connectionGeneration: () => connGen,
    scope: () => activeScope,
    owns: (g, s) => g === connGen && s === activeScope,
    _switchHub(hub, mgr) {
      connGen++;
      activeScope = `${hub}:${mgr}`;
      model.profile = { id: hub, manager: mgr };
    }
  };

  const store = {
    settings: undefined,
    selected: undefined,
    walkthroughActive: false,
    voiceListening: false,
    voicePlaying: false,
    slideIndex: 0,
    bind(owner, host) {
      events.push({ kind: 'bind', scope: owner.scope(), gen: owner.connectionGeneration(), host });
    },
    loadAll(owner, reviewId) {
      const rec = {
        kind: 'loadAll',
        owner,
        scope: owner.scope(),
        gen: owner.connectionGeneration(),
        reviewId
      };
      events.push(rec);
      if (onLoadAll) return onLoadAll(rec, store);
      store.settings = { enabled: true, weekday: 5, time: '18:30', sources: {}, call: 'ring' };
      store.selected = makeReview(reviewId || 'latest');
      return Promise.resolve();
    },
    loadReview(owner, reviewId) {
      const rec = {
        kind: 'loadReview',
        owner,
        scope: owner.scope(),
        gen: owner.connectionGeneration(),
        reviewId
      };
      events.push(rec);
      if (onLoadReview) return onLoadReview(rec, store);
      const rev = makeReview(reviewId);
      store.selected = rev;
      return Promise.resolve(rev);
    },
    startWalkthrough(owner, review, callId) {
      store.walkthroughActive = true;
      store.voicePlaying = true;
      events.push({
        kind: 'startWalkthrough',
        scope: owner.scope(),
        gen: owner.connectionGeneration(),
        reviewId: review?.id || '',
        callId
      });
    },
    stopWalkthrough() {
      store.walkthroughActive = false;
      store.voiceListening = false;
      store.voicePlaying = false;
      events.push({ kind: 'stopWalkthrough' });
      return Promise.resolve();
    },
    saveSettings: () => Promise.resolve(true),
    handleVoiceCommand: () => Promise.resolve()
  };

  class SwiperController {
    changeIndex() {}
  }

  const wrapped = `class Harness {
  model;
  initialReviewId = '';
  initialCallId = '';
  autoWalk = false;
  onClose = () => {};
  constructor(model) {
    this.model = model;
  }
  getUIContext() {
    return { getHostContext: () => ({ ability: 'host' }) };
  }
${methodsSrc}
}`;

  const Harness = new Function(
    'weeklyReviewModel',
    'nativeEnvironment',
    'SwiperController',
    'Haptics',
    'tr',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(
    store,
    { isCompactSlab: false, dark: false },
    SwiperController,
    { tap() {}, selection() {} },
    (k) => k
  );

  const harness = new Harness(model);
  return { harness, model, store, events, source };
}

async function flushMicrotasks(n = 6) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('WeeklyReviewCallSheet fences post-unmount loadAll autoWalk and stops voice/dictation on disappear', async () => {
  const load1 = createDeferred();
  const { harness, store, events, source } = loadSheetHarness({
    onLoadAll(_rec, s) {
      return load1.promise.then(() => {
        s.settings = { enabled: true, weekday: 5, time: '21:15', sources: {}, call: 'ring' };
        s.selected = makeReview('rev-1');
      });
    }
  });

  harness.initialReviewId = 'rev-1';
  harness.initialCallId = 'call-1';
  harness.autoWalk = true;
  harness.aboutToAppear();

  // Dismiss sheet before loadAll resolves.
  harness.aboutToDisappear();
  load1.resolve();
  await flushMicrotasks();

  const starts = events.filter((e) => e.kind === 'startWalkthrough');
  assert.equal(starts.length, 0, 'post-unmount loadAll must NOT start background TTS/walkthrough');
  assert.equal(harness.timeDraft, '17:00', 'post-unmount loadAll must NOT mutate timeDraft');

  // If voice dictation was started without walkthroughActive=true, aboutToDisappear must still stop it.
  store.walkthroughActive = false;
  store.voiceListening = true;
  const stopsBefore = events.filter((e) => e.kind === 'stopWalkthrough').length;
  harness.aboutToDisappear();
  assert.equal(
    events.filter((e) => e.kind === 'stopWalkthrough').length,
    stopsBefore + 1,
    'aboutToDisappear must stop active dictation/TTS even when walkthroughActive is false'
  );

  assert.match(source, /@Monitor\([^)]*'model\.profile'[^)]*\)/, 'Monitor must observe model.profile for Hub switches');
  assert.match(source, /@Monitor\([^)]*'model\.connected'[^)]*\)/, 'Monitor must observe model.connected');
});

test('WeeklyReviewCallSheet fences stale loadAll across input/Hub switches and guards history review switch', async () => {
  const load1 = createDeferred();
  const load2 = createDeferred();
  const revA = createDeferred();
  let loadAllIdx = 0;

  const { harness, model, store, events } = loadSheetHarness({
    onLoadAll(rec, s) {
      loadAllIdx++;
      const d = loadAllIdx === 1 ? load1 : load2;
      return d.promise.then(() => {
        s.settings = { enabled: true, weekday: 5, time: rec.reviewId === 'rev-1' ? '09:00' : '20:45', sources: {}, call: 'ring' };
        s.selected = makeReview(rec.reviewId || 'latest');
      });
    },
    onLoadReview() {
      return revA.promise;
    }
  });

  harness.initialReviewId = 'rev-1';
  harness.initialCallId = 'call-1';
  harness.autoWalk = true;
  harness.aboutToAppear();
  harness.commandDraft = 'ask hub-1 question';

  // Switch Hub and inputs before load #1 resolves.
  model._switchHub('hub-2', 'mgr-b');
  harness.initialReviewId = 'rev-2';
  harness.initialCallId = '';
  harness.autoWalk = false;
  harness.onLaunchInputsChanged();
  assert.equal(harness.commandDraft, '', 'Hub switch must clear stale commandDraft');

  // Stale load #1 resolves late: must NOT start walkthrough or overwrite timeDraft with 09:00.
  load1.resolve();
  await flushMicrotasks();
  assert.equal(events.filter((e) => e.kind === 'startWalkthrough').length, 0, 'stale load #1 must not start walkthrough');
  assert.equal(harness.timeDraft, '17:00', 'stale load #1 must not write Hub 1 timeDraft into Hub 2');

  // Active load #2 settles cleanly.
  load2.resolve();
  await flushMicrotasks();
  assert.equal(harness.timeDraft, '20:45');

  // History row open: if loadReview fails (returns undefined) or is invalidated by Hub switch, must not switch tab.
  assert.equal(typeof harness.openHistoryReview, 'function', 'history tab click must go through fenced openHistoryReview helper');
  harness.activeTab = 'history';
  harness.openHistoryReview('rev-old');
  model._switchHub('hub-3', 'mgr-c');
  revA.resolve(makeReview('rev-old'));
  await flushMicrotasks();
  assert.equal(harness.activeTab, 'history', 'stale loadReview after Hub switch must not flip activeTab');
});

test('seeded interleaving property: concurrent loads, input changes, Hub switches, and unmount never start stale walkthroughs', async () => {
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
    const rng = mulberry32(seed * 6151);
    const pendingLoads = [];
    const pendingRevs = [];
    let mounted = false;

    const { harness, model, store, events } = loadSheetHarness({
      onLoadAll(rec, s) {
        const d = createDeferred();
        pendingLoads.push({ d, rec, s });
        return d.promise;
      },
      onLoadReview(rec) {
        const d = createDeferred();
        pendingRevs.push({ d, rec });
        return d.promise;
      }
    });

    mounted = true;
    harness.initialReviewId = 'rev-1';
    harness.initialCallId = 'call-1';
    harness.autoWalk = true;
    harness.aboutToAppear();

    const checkWalkthroughInvariant = (context) => {
      for (const ev of events) {
        if (ev.kind !== 'startWalkthrough') continue;
        if (ev._checked) continue;
        ev._checked = true;
        assert.equal(mounted, true, `${context}: startWalkthrough fired while unmounted`);
        assert.equal(harness.autoWalk, true, `${context}: startWalkthrough fired when autoWalk is false`);
        assert.equal(ev.scope, model.scope(), `${context}: startWalkthrough leaked scope`);
        assert.equal(ev.gen, model.connectionGeneration(), `${context}: startWalkthrough leaked gen`);
        assert.equal(ev.callId, harness.initialCallId, `${context}: startWalkthrough used stale callId`);
      }
    };

    const reviewIds = ['rev-1', 'rev-2', 'rev-3'];
    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.22 && mounted) {
        harness.initialReviewId = reviewIds[Math.floor(rng() * reviewIds.length)];
        harness.initialCallId = rng() < 0.5 ? 'call-' + step : '';
        harness.autoWalk = rng() < 0.5;
        harness.onLaunchInputsChanged();
      } else if (r < 0.36 && mounted) {
        model._switchHub(rng() < 0.5 ? 'hub-1' : 'hub-2', rng() < 0.5 ? 'mgr-a' : 'mgr-b');
        harness.onLaunchInputsChanged();
      } else if (r < 0.48 && mounted && typeof harness.openHistoryReview === 'function') {
        harness.activeTab = 'history';
        harness.openHistoryReview(reviewIds[Math.floor(rng() * reviewIds.length)]);
      } else if (r < 0.56 && mounted) {
        mounted = false;
        harness.aboutToDisappear();
      } else if (r < 0.80 && pendingLoads.length > 0) {
        const idx = Math.floor(rng() * pendingLoads.length);
        const item = pendingLoads.splice(idx, 1)[0];
        if (rng() < 0.2) {
          item.d.reject(new Error('net_err'));
        } else {
          item.s.settings = { enabled: true, weekday: 5, time: '14:00', sources: {}, call: 'ring' };
          item.s.selected = makeReview(item.rec.reviewId || 'rev-1');
          item.d.resolve();
        }
        await flushMicrotasks(4);
        checkWalkthroughInvariant(`seed=${seed} step=${step}`);
      } else if (pendingRevs.length > 0) {
        const idx = Math.floor(rng() * pendingRevs.length);
        const item = pendingRevs.splice(idx, 1)[0];
        const tabBefore = harness.activeTab;
        const stale = !mounted || !model.owns(item.rec.gen, item.rec.scope);
        item.d.resolve(rng() < 0.2 ? undefined : makeReview(item.rec.reviewId));
        await flushMicrotasks(4);
        if (stale) {
          assert.equal(harness.activeTab, tabBefore, `seed=${seed} step=${step}: stale loadReview mutated activeTab`);
        }
      }
    }

    // Drain remaining promises.
    while (pendingLoads.length > 0) {
      const item = pendingLoads.pop();
      item.s.settings = { enabled: true, weekday: 5, time: '15:00', sources: {}, call: 'ring' };
      item.s.selected = makeReview(item.rec.reviewId || 'rev-1');
      item.d.resolve();
      await flushMicrotasks(4);
      checkWalkthroughInvariant(`seed=${seed} drain`);
    }
    while (pendingRevs.length > 0) {
      pendingRevs.pop().d.resolve(undefined);
    }
    await flushMicrotasks(4);
  }
});
