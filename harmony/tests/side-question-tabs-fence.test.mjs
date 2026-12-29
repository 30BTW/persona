import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as SideChat from '../entry/src/main/ets/core/SideChat.ts';

const tabsPath = new URL('../entry/src/main/ets/components/SideQuestionTabs.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeRow(id, machine = 'mac-1', kind = 'conversation', state = 'idle') {
  return {
    id,
    session: id,
    machine,
    kind,
    state,
    title: `Row ${id}`,
    data: () => ({ state, origin: '' })
  };
}

function loadSideTabsHarness({ onAskOnTheSide, onPromoteSideQuestion } = {}) {
  const source = readFileSync(tabsPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct SideQuestionTabsBar {');
  const bodyStart = source.indexOf('  @Local private historyOpen:', structStart);
  const firstBuilder = source.indexOf('  @Builder tabPill(', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && firstBuilder > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, firstBuilder)
    .replace(/@Local\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const events = [];
  const alerts = [];
  const toasts = [];
  let connGen = 1;
  let activeScope = 'hub-1:mgr-a';

  const parentModel = {
    demo: false,
    profile: { id: 'hub-1', manager: 'mgr-a' },
    sessions: [],
    conversations: [],
    connectionGeneration: () => connGen,
    scope: () => activeScope,
    owns: (g, s) => g === connGen && s === activeScope,
    canAskOnTheSide: () => true,
    askOnTheSide(parentRow, prompt) {
      const rec = {
        kind: 'askOnTheSide',
        parentId: parentRow.id,
        machine: parentRow.machine,
        scope: activeScope,
        gen: connGen,
        prompt
      };
      events.push(rec);
      if (onAskOnTheSide) return onAskOnTheSide(rec);
      return Promise.resolve(makeRow('side-created', parentRow.machine));
    },
    promoteSideQuestion(row) {
      const rec = {
        kind: 'promoteSideQuestion',
        sideId: row.id,
        machine: row.machine,
        scope: activeScope,
        gen: connGen
      };
      events.push(rec);
      if (onPromoteSideQuestion) return onPromoteSideQuestion(rec);
      return Promise.resolve(makeRow('promoted-' + row.id, row.machine));
    },
    _switchHub(hub, mgr) {
      connGen++;
      activeScope = `${hub}:${mgr}`;
      parentModel.profile = { id: hub, manager: mgr };
    }
  };

  const tabsStore = {
    replaceDraftWithSession(model, parentRow, draftId, createdId) {
      events.push({
        kind: 'replaceDraftWithSession',
        scope: model.scope(),
        parentId: parentRow.id,
        draftId,
        createdId
      });
    },
    closeTab(model, parentRow, tabId) {
      events.push({
        kind: 'closeTab',
        scope: model.scope(),
        parentId: parentRow.id,
        tabId
      });
      return '';
    },
    tabsFor: () => [],
    draftsFor: () => [],
    draftState: () => undefined,
    openNewDraftTab: () => 'draft:new',
    reopenDraft: () => {},
    rememberLiveTab: (_m, _p, row) => row.id
  };

  const Wire = {
    text(obj, key, fallback = '') {
      const v = obj && typeof obj === 'object' ? obj[key] : undefined;
      return typeof v === 'string' ? v : fallback;
    },
    bool(obj, key, fallback = false) {
      const v = obj && typeof obj === 'object' ? obj[key] : undefined;
      return typeof v === 'boolean' ? v : fallback;
    }
  };

  const wrapped = `class Harness {
  parentModel;
  parentRow;
  sides = { rows: [] };
  activeSideRow = undefined;
  activeTabId = '';
  tabsStore;
  onSelectSide = (row) => { this._cb('onSelectSide', row); };
  onSelectTab = (tabId) => { this._cb('onSelectTab', tabId); };
  onClearSideRow = () => { this._cb('onClearSideRow', null); };
  onPromoted = (row) => { this._cb('onPromoted', row); };
  onCloseAll = () => {};
  onLink = () => {};
  constructor(parentModel, parentRow, tabsStore, cb) {
    this.parentModel = parentModel;
    this.parentRow = parentRow;
    this.tabsStore = tabsStore;
    this._cb = cb;
  }
  getUIContext() {
    return {
      showAlertDialog: (cfg) => { __alerts.push(cfg); }
    };
  }
${methodsSrc}
}`;

  const sideKeys = Object.keys(SideChat);
  const sideVals = sideKeys.map((k) => SideChat[k]);

  const Harness = new Function(
    '__alerts',
    'toastCenter',
    'Wire',
    'Haptics',
    'tr',
    'nativeEnvironment',
    ...sideKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(
    alerts,
    { error: (msg) => toasts.push(msg) },
    Wire,
    {
      tap() { events.push({ kind: 'haptic', type: 'tap' }); },
      success() { events.push({ kind: 'haptic', type: 'success' }); },
      error() { events.push({ kind: 'haptic', type: 'error' }); }
    },
    (k) => k,
    { isCompactSlab: false, dark: false },
    ...sideVals
  );

  const harness = new Harness(
    parentModel,
    makeRow('parent-a', 'mac-1'),
    tabsStore,
    (name, arg) => events.push({ kind: name, arg })
  );

  return { harness, parentModel, tabsStore, events, alerts, toasts, source };
}

async function flushMicrotasks(n = 6) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('SideQuestionTabsBar fences submitDraft across parent switch, Hub switch, and unmount', async () => {
  const askA = createDeferred();
  const askB = createDeferred();
  let askIdx = 0;

  const { harness, parentModel, events, source } = loadSideTabsHarness({
    onAskOnTheSide() {
      askIdx++;
      return askIdx === 1 ? askA.promise : askB.promise;
    }
  });

  if (typeof harness.aboutToAppear === 'function') harness.aboutToAppear();
  harness.activeTabId = 'draft:1';
  const draft1 = { id: 'draft:1', question: 'Check latency on A', quotes: [] };

  const pA = harness.submitDraft(draft1);
  assert.equal(harness.sendingDraft, true);

  // Switch parent conversation to parent-b while askA is in flight.
  harness.parentRow = makeRow('parent-b', 'mac-2');
  harness.activeTabId = 'draft:2';
  if (typeof harness.onScopeOrTabChanged === 'function') harness.onScopeOrTabChanged();
  assert.equal(harness.sendingDraft, false, 'switching parent conversation must reset sendingDraft');

  // Start submit on parent-b.
  const draft2 = { id: 'draft:2', question: 'Check latency on B', quotes: [] };
  const pB = harness.submitDraft(draft2);
  assert.equal(harness.sendingDraft, true);

  // Stale askA resolves late: must NOT hijack parent-b selection, trigger haptics, or clear parent-b sendingDraft.
  askA.resolve(makeRow('side-a-1', 'mac-1'));
  await pA;
  await flushMicrotasks();

  const selectSides = events.filter((e) => e.kind === 'onSelectSide');
  const selectTabs = events.filter((e) => e.kind === 'onSelectTab');
  assert.equal(selectSides.length, 0, 'stale parent-a ask must not call onSelectSide on parent-b');
  assert.equal(selectTabs.length, 0, 'stale parent-a ask must not call onSelectTab on parent-b');
  assert.equal(harness.sendingDraft, true, 'stale parent-a finally must not clear parent-b sendingDraft');
  const replaces = events.filter((e) => e.kind === 'replaceDraftWithSession');
  assert.equal(replaces.length, 1);
  assert.equal(replaces[0].parentId, 'parent-a', 'replaceDraftWithSession must target captured parent-a, not parent-b');

  // Switch Hub before askB settles -> must NOT replace draft, select tab, or write error on new Hub.
  parentModel._switchHub('hub-2', 'mgr-b');
  if (typeof harness.onScopeOrTabChanged === 'function') harness.onScopeOrTabChanged();
  askB.reject(new Error('network_down'));
  await pB;
  await flushMicrotasks();
  assert.equal(harness.draftErrorKey, '', 'stale Hub-1 error must not stamp draftErrorKey on Hub-2');

  assert.match(source, /aboutToDisappear\s*\(\)/, 'component must implement aboutToDisappear');
});

test('SideQuestionTabsBar deduplicates performPromote and fences confirm dialog + unmount', async () => {
  const prom1 = createDeferred();
  const { harness, parentModel, events, alerts, toasts } = loadSideTabsHarness({
    onPromoteSideQuestion() {
      return prom1.promise;
    }
  });

  if (typeof harness.aboutToAppear === 'function') harness.aboutToAppear();
  const side1 = makeRow('side-1', 'mac-1');
  harness.activeSideRow = side1;
  harness.activeTabId = 'side-1';

  // Open promote confirm dialog, then switch parent conversation before clicking confirm.
  harness.confirmPromote();
  assert.equal(alerts.length, 1);
  harness.parentRow = makeRow('parent-other', 'mac-2');
  if (typeof harness.onScopeOrTabChanged === 'function') harness.onScopeOrTabChanged();
  alerts[0].secondaryButton.action();
  await flushMicrotasks();
  assert.equal(
    events.filter((e) => e.kind === 'promoteSideQuestion').length,
    0,
    'stale promote confirmation dialog after parent switch must not call promoteSideQuestion'
  );

  // Switch back and double-invoke performPromote synchronously: only one API call allowed.
  harness.parentRow = makeRow('parent-a', 'mac-1');
  harness.activeSideRow = side1;
  if (typeof harness.onScopeOrTabChanged === 'function') harness.onScopeOrTabChanged();
  const p1 = harness.performPromote(side1);
  const p2 = harness.performPromote(side1);
  assert.equal(
    events.filter((e) => e.kind === 'promoteSideQuestion').length,
    1,
    'performPromote must guard synchronous double invocation with promoting lock'
  );

  // Unmount before promote rejects: must not toast or fire error haptics.
  if (typeof harness.aboutToDisappear === 'function') harness.aboutToDisappear();
  prom1.reject(new Error('boom'));
  await Promise.all([p1, p2]);
  await flushMicrotasks();
  assert.equal(toasts.length, 0, 'post-unmount promote failure must not toast');
  assert.equal(
    events.filter((e) => e.kind === 'haptic' && e.type === 'error').length,
    0,
    'post-unmount promote failure must not fire error haptics'
  );
});

test('seeded interleaving property: concurrent submitDraft, confirmPromote, parent/Hub switches, and unmount never leak callbacks', async () => {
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
    const rng = mulberry32(seed * 4999);
    const pendingAsks = [];
    const pendingPromotes = [];
    let mounted = true;

    const { harness, parentModel, events, alerts, toasts } = loadSideTabsHarness({
      onAskOnTheSide(rec) {
        const d = createDeferred();
        pendingAsks.push({ d, rec });
        return d.promise;
      },
      onPromoteSideQuestion(rec) {
        const d = createDeferred();
        pendingPromotes.push({ d, rec });
        return d.promise;
      }
    });

    if (typeof harness.aboutToAppear === 'function') harness.aboutToAppear();
    harness.activeTabId = 'draft:1';

    const parents = [
      { id: 'parent-a', machine: 'mac-1' },
      { id: 'parent-b', machine: 'mac-2' }
    ];

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.2 && mounted) {
        const p = parents[Math.floor(rng() * parents.length)];
        harness.parentRow = makeRow(p.id, p.machine);
        harness.activeTabId = rng() < 0.5 ? 'draft:1' : 'side-1';
        harness.activeSideRow = harness.activeTabId === 'side-1' ? makeRow('side-1', p.machine) : undefined;
        if (typeof harness.onScopeOrTabChanged === 'function') harness.onScopeOrTabChanged();
      } else if (r < 0.34 && mounted) {
        parentModel._switchHub(rng() < 0.5 ? 'hub-1' : 'hub-2', rng() < 0.5 ? 'mgr-a' : 'mgr-b');
        if (typeof harness.onScopeOrTabChanged === 'function') harness.onScopeOrTabChanged();
      } else if (r < 0.52 && mounted) {
        harness.activeTabId = 'draft:1';
        harness.activeSideRow = undefined;
        void harness.submitDraft({ id: 'draft:1', question: 'Q ' + step, quotes: [] });
      } else if (r < 0.68 && mounted) {
        harness.activeTabId = 'side-1';
        harness.activeSideRow = makeRow('side-1', harness.parentRow.machine);
        harness.confirmPromote();
        if (alerts.length > 0 && rng() < 0.7) {
          alerts[Math.floor(rng() * alerts.length)].secondaryButton.action();
        }
      } else if (r < 0.75 && mounted) {
        mounted = false;
        if (typeof harness.aboutToDisappear === 'function') harness.aboutToDisappear();
      } else if (r < 0.88 && pendingAsks.length > 0) {
        const idx = Math.floor(rng() * pendingAsks.length);
        const item = pendingAsks.splice(idx, 1)[0];
        const selBefore = events.filter((e) => e.kind === 'onSelectSide').length;
        const stale = !mounted || !parentModel.owns(item.rec.gen, item.rec.scope) ||
          harness.parentRow.id !== item.rec.parentId || harness.parentRow.machine !== item.rec.machine;
        if (rng() < 0.3) item.d.reject(new Error('ask_err'));
        else item.d.resolve(makeRow('created-' + step, item.rec.machine));
        await flushMicrotasks(4);
        if (stale) {
          assert.equal(
            events.filter((e) => e.kind === 'onSelectSide').length,
            selBefore,
            `seed=${seed} step=${step}: stale ask leaked onSelectSide`
          );
        }
      } else if (pendingPromotes.length > 0) {
        const idx = Math.floor(rng() * pendingPromotes.length);
        const item = pendingPromotes.splice(idx, 1)[0];
        const promBefore = events.filter((e) => e.kind === 'onPromoted').length;
        const toastBefore = toasts.length;
        const stale = !mounted || !parentModel.owns(item.rec.gen, item.rec.scope) ||
          harness.parentRow.machine !== item.rec.machine;
        if (rng() < 0.3) item.d.reject(new Error('prom_err'));
        else item.d.resolve(makeRow('promoted-' + step, item.rec.machine));
        await flushMicrotasks(4);
        if (stale) {
          assert.equal(
            events.filter((e) => e.kind === 'onPromoted').length,
            promBefore,
            `seed=${seed} step=${step}: stale promote leaked onPromoted`
          );
          assert.equal(toasts.length, toastBefore, `seed=${seed} step=${step}: stale promote leaked toast`);
        }
      }
    }

    while (pendingAsks.length > 0) pendingAsks.pop().d.reject(new Error('drain'));
    while (pendingPromotes.length > 0) pendingPromotes.pop().d.reject(new Error('drain'));
    await flushMicrotasks(4);
  }
});
