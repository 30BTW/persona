import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as DayCardCore from '../entry/src/main/ets/core/TodoCalendarDayCard.ts';

const dayCardPath = new URL('../entry/src/main/ets/components/TodoCalendarDayCard.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeTodo(id, title = `Todo ${id}`, done = false) {
  return {
    id,
    title,
    startError: '',
    scheduleOnly: false,
    due: Date.UTC(2026, 11, 20),
    dueAt: '',
    dueDate: '2026-12-20',
    dueBy: Number.NaN,
    updatedAt: '',
    isDone: () => done,
    activeAgents: () => []
  };
}

function loadDayCardHarness({ onCreateQuick, onToggleDone, onOpenRow, onLoadDetailProjects } = {}) {
  const source = readFileSync(dayCardPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct TodoCalendarDayCard {');
  const bodyStart = source.indexOf('  @Local private env:', structStart);
  const firstBuilder = source.indexOf('  @Builder todoStatusMenu()', structStart);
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
    _switchHub(hub, mgr) {
      connGen++;
      activeScope = `${hub}:${mgr}`;
      model.profile = { id: hub, manager: mgr };
    }
  };

  const makeWorkspace = (wsId = 'ws-1') => {
    const ws = {
      wsId,
      saving: false,
      items: [makeTodo('t1'), makeTodo('t2')],
      selected: makeTodo(''),
      calendarRows: () => ws.items,
      state: () => 'open',
      projectTitle: () => '',
      agentSession: () => ({}),
      createQuick(title, dueDate) {
        const rec = { kind: 'createQuick', wsId, title, dueDate, scope: activeScope, gen: connGen };
        events.push(rec);
        if (onCreateQuick) return onCreateQuick(rec);
        return Promise.resolve({ id: 'new-' + dueDate });
      },
      toggleDoneWithUndo(todo, nextDone) {
        const rec = { kind: 'toggleDoneWithUndo', wsId, id: todo.id, nextDone, scope: activeScope, gen: connGen };
        events.push(rec);
        if (onToggleDone) return onToggleDone(rec);
        return Promise.resolve(() => Promise.resolve());
      },
      openRow(todo) {
        const rec = { kind: 'openRow', wsId, id: todo.id, scope: activeScope, gen: connGen };
        events.push(rec);
        ws.selected = todo;
        if (onOpenRow) return onOpenRow(rec, ws);
        return Promise.resolve();
      },
      loadDetailProjects() {
        const rec = { kind: 'loadDetailProjects', wsId, scope: activeScope, gen: connGen };
        events.push(rec);
        if (onLoadDetailProjects) return onLoadDetailProjects(rec, ws);
        return Promise.resolve();
      }
    };
    return ws;
  };

  const workspace = makeWorkspace('ws-1');

  class PhoneTodoDetailEditor {
    sync(ws) {
      events.push({ kind: 'editorSync', wsId: ws.wsId, selectedId: ws.selected?.id || '' });
    }
  }

  const wrapped = `class Harness {
  workspace;
  model;
  dayMs;
  locale = 'en-US';
  clock = Date.UTC(2026, 11, 20, 12, 0, 0);
  systemEvents = [];
  focusedId = '';
  onShowDay = () => {};
  onClose = () => {};
  onOpenAgent = () => {};
  onOpenFullDetail = () => {};
  onLink = () => {};
  constructor(workspace, model, dayMs) {
    this.workspace = workspace;
    this.model = model;
    this.dayMs = dayMs;
  }
${methodsSrc}
}`;

  const coreKeys = Object.keys(DayCardCore);
  const coreVals = coreKeys.map((k) => DayCardCore[k]);

  const Harness = new Function(
    'PhoneTodoDetailEditor',
    'lunarFullDateLine',
    'Colors',
    'toastCenter',
    'Haptics',
    'tr',
    'nativeEnvironment',
    ...coreKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(
    PhoneTodoDetailEditor,
    () => '',
    { danger: 'd', needs: 'n', working: 'w', unread: 'u', secondary: 's' },
    { success: (msg, action, fn) => toasts.push({ msg, action, fn }) },
    {
      tap() { events.push({ kind: 'haptic', type: 'tap' }); },
      selection() { events.push({ kind: 'haptic', type: 'selection' }); },
      impactMedium() { events.push({ kind: 'haptic', type: 'impactMedium' }); },
      success() { events.push({ kind: 'haptic', type: 'success' }); }
    },
    (k) => k,
    { isCompactSlab: false, dark: false },
    ...coreVals
  );

  const day1 = Date.UTC(2026, 11, 20, 12, 0, 0);
  const harness = new Harness(workspace, model, day1);
  return { harness, model, workspace, makeWorkspace, events, toasts, source };
}

async function flushMicrotasks(n = 6) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('TodoCalendarDayCard fences submitQuickAdd across day switch, Hub switch, and unmount', async () => {
  const createDay1 = createDeferred();
  const createDay2 = createDeferred();
  let callIdx = 0;

  const { harness, model, events, source } = loadDayCardHarness({
    onCreateQuick() {
      callIdx++;
      return callIdx === 1 ? createDay1.promise : createDay2.promise;
    }
  });

  harness.aboutToAppear();
  harness.quickAddOpen = true;
  harness.quickAddTitle = 'Day 1 task';

  const p1 = harness.submitQuickAdd();
  assert.equal(harness.quickAddSaving, true);

  // Switch to Day 2 while Day 1 createQuick is still in flight.
  harness.dayMs = Date.UTC(2026, 11, 21, 12, 0, 0);
  if (typeof harness.onDayOrScopeChanged === 'function') harness.onDayOrScopeChanged();
  else harness.onDayChanged();

  assert.equal(harness.quickAddSaving, false, 'switching day must release prior day quickAddSaving lock');
  harness.quickAddOpen = true;
  harness.quickAddTitle = 'Day 2 draft in progress';

  // Day 1 createQuick resolves late: must NOT wipe Day 2 draft, close quick add, or fire success haptic.
  createDay1.resolve({ id: 'created-1' });
  await p1;
  await flushMicrotasks();

  assert.equal(harness.quickAddTitle, 'Day 2 draft in progress', 'stale Day 1 createQuick must not wipe Day 2 draft');
  assert.equal(harness.quickAddOpen, true, 'stale Day 1 createQuick must not close Day 2 quickAdd');
  assert.equal(
    events.filter((e) => e.kind === 'haptic' && e.type === 'success').length,
    0,
    'stale Day 1 createQuick must not fire success haptic on Day 2'
  );

  // Start Day 2 submit, then unmount before it settles.
  const p2 = harness.submitQuickAdd();
  harness.aboutToDisappear();
  createDay2.resolve({ id: 'created-2' });
  await p2;
  await flushMicrotasks();
  assert.equal(
    events.filter((e) => e.kind === 'haptic' && e.type === 'success').length,
    0,
    'post-unmount createQuick must not fire success haptic'
  );

  assert.match(source, /@Monitor\([^)]*'model\.profile'[^)]*\)/, 'Monitor must observe model.profile for Hub switches');
});

test('TodoCalendarDayCard fences toggleTodoDone toast and openTodoInline across Hub switches and unmount', async () => {
  const toggleDef = createDeferred();
  const openDef = createDeferred();

  const { harness, model, workspace, toasts } = loadDayCardHarness({
    onToggleDone() { return toggleDef.promise; },
    onOpenRow() { return openDef.promise; }
  });

  harness.aboutToAppear();
  harness.detailTodoId = 't1';
  harness.expandedEventId = 'ev-1';
  harness.quickAddOpen = true;
  harness.quickAddTitle = 'Hub 1 draft';

  const tPromise = harness.toggleTodoDone(workspace.items[0]);
  const oPromise = harness.openTodoInline(workspace.items[1]);

  // Switch Hub while both are in flight.
  model._switchHub('hub-2', 'mgr-b');
  if (typeof harness.onDayOrScopeChanged === 'function') harness.onDayOrScopeChanged();

  assert.equal(harness.detailTodoId, '', 'Hub switch must clear stale detailTodoId');
  assert.equal(harness.expandedEventId, '', 'Hub switch must clear stale expandedEventId');
  assert.equal(harness.quickAddOpen, false, 'Hub switch must close quickAdd');
  assert.equal(harness.quickAddTitle, '', 'Hub switch must clear stale quickAddTitle');

  toggleDef.resolve(() => Promise.resolve());
  openDef.resolve();
  await Promise.all([tPromise, oPromise]);
  await flushMicrotasks();

  assert.equal(toasts.length, 0, 'stale Hub-1 toggleTodoDone must not toast on Hub 2');
  assert.equal(harness.detailTodoId, '', 'stale Hub-1 openTodoInline must not open detail on Hub 2');
});

test('seeded interleaving property: concurrent quickAdd, toggle, openTodoInline, day/Hub switches, and unmount never leak state or toasts', async () => {
  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6D2B79F5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  const days = [
    Date.UTC(2026, 11, 20, 12, 0, 0),
    Date.UTC(2026, 11, 21, 12, 0, 0),
    Date.UTC(2026, 11, 22, 12, 0, 0)
  ];

  for (let seed = 1; seed <= 40; seed++) {
    const rng = mulberry32(seed * 5381);
    const pendingCreates = [];
    const pendingToggles = [];
    const pendingOpens = [];
    let mounted = true;

    const { harness, model, workspace, toasts } = loadDayCardHarness({
      onCreateQuick(rec) {
        const d = createDeferred();
        pendingCreates.push({ d, rec });
        return d.promise;
      },
      onToggleDone(rec) {
        const d = createDeferred();
        pendingToggles.push({ d, rec });
        return d.promise;
      },
      onOpenRow(rec) {
        const d = createDeferred();
        pendingOpens.push({ d, rec });
        return d.promise;
      }
    });

    harness.aboutToAppear();
    const notifyChange = () => {
      if (typeof harness.onDayOrScopeChanged === 'function') harness.onDayOrScopeChanged();
      else harness.onDayChanged();
    };

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.2 && mounted) {
        harness.dayMs = days[Math.floor(rng() * days.length)];
        notifyChange();
      } else if (r < 0.34 && mounted) {
        model._switchHub(rng() < 0.5 ? 'hub-1' : 'hub-2', rng() < 0.5 ? 'mgr-a' : 'mgr-b');
        notifyChange();
      } else if (r < 0.5 && mounted) {
        harness.quickAddOpen = true;
        harness.quickAddTitle = `draft-${step}`;
        void harness.submitQuickAdd();
      } else if (r < 0.62 && mounted) {
        void harness.toggleTodoDone(workspace.items[Math.floor(rng() * workspace.items.length)]);
      } else if (r < 0.72 && mounted) {
        void harness.openTodoInline(workspace.items[Math.floor(rng() * workspace.items.length)]);
      } else if (r < 0.78 && mounted) {
        mounted = false;
        harness.aboutToDisappear();
      } else if (r < 0.86 && pendingCreates.length > 0) {
        const idx = Math.floor(rng() * pendingCreates.length);
        const item = pendingCreates.splice(idx, 1)[0];
        const titleBefore = harness.quickAddTitle;
        const stale = !mounted || !model.owns(item.rec.gen, item.rec.scope) ||
          DayCardCore.formatIsoDayKey(harness.dayMs) !== item.rec.dueDate;
        item.d.resolve({ id: 'new-' + step });
        await flushMicrotasks(4);
        if (stale) {
          assert.equal(harness.quickAddTitle, titleBefore, `seed=${seed} step=${step}: stale createQuick clobbered draft`);
        }
      } else if (r < 0.94 && pendingToggles.length > 0) {
        const idx = Math.floor(rng() * pendingToggles.length);
        const item = pendingToggles.splice(idx, 1)[0];
        const toastsBefore = toasts.length;
        const stale = !mounted || !model.owns(item.rec.gen, item.rec.scope);
        item.d.resolve(() => Promise.resolve());
        await flushMicrotasks(4);
        if (stale) {
          assert.equal(toasts.length, toastsBefore, `seed=${seed} step=${step}: stale toggle leaked toast`);
        }
      } else if (pendingOpens.length > 0) {
        const idx = Math.floor(rng() * pendingOpens.length);
        const item = pendingOpens.splice(idx, 1)[0];
        const detailBefore = harness.detailTodoId;
        const stale = !mounted || !model.owns(item.rec.gen, item.rec.scope);
        item.d.resolve();
        await flushMicrotasks(4);
        if (stale) {
          assert.equal(harness.detailTodoId, detailBefore, `seed=${seed} step=${step}: stale openTodoInline leaked detailTodoId`);
        }
      }
    }

    while (pendingCreates.length > 0) pendingCreates.pop().d.resolve(undefined);
    while (pendingToggles.length > 0) pendingToggles.pop().d.resolve(undefined);
    while (pendingOpens.length > 0) pendingOpens.pop().d.resolve();
    await flushMicrotasks(4);
  }
});
