import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as TodoKanban from '../entry/src/main/ets/core/TodoKanban.ts';

const kanbanPath = new URL('../entry/src/main/ets/components/TodoKanbanBoard.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function loadKanbanHarness({ onReorganize, onUndo } = {}) {
  const source = readFileSync(kanbanPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct TodoKanbanBoard {');
  const bodyStart = source.indexOf('  @Local private env:', structStart);
  const firstBuilder = source.indexOf('  @Builder boardToolbar()', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && firstBuilder > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, firstBuilder)
    .replace(/@Local\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const events = [];
  const toasts = [];

  const makeWorkspace = (wsId = 'ws-1') => {
    const ws = {
      wsId,
      boardSubMode: 'directions',
      boardReorganizingId: '',
      boardUndoMove: {
        todoId: 't1',
        todoTitle: 'Ship fix',
        fromDirectionId: 'dir-a',
        toDirectionId: 'dir-b',
        toDirectionLabel: 'Direction B'
      },
      directions: [],
      items: [],
      sessions: [],
      scopeFilter: 'all',
      boardProjection: undefined,
      boardOptimisticMoves: {},
      scopedItems: () => [],
      scopedTodoIdSet: () => undefined,
      reorganizeTodoDirection(todoId, dirId, label, recordUndo) {
        const rec = { kind: 'reorganize', wsId, todoId, dirId, label, recordUndo };
        events.push(rec);
        if (ws.boardReorganizingId) return Promise.resolve(false);
        ws.boardReorganizingId = todoId;
        const p = onReorganize ? onReorganize(rec, ws) : Promise.resolve(true);
        return p.finally(() => {
          if (ws.boardReorganizingId === todoId) ws.boardReorganizingId = '';
        });
      },
      undoReorganizeDirection(unassignedLabel) {
        const rec = { kind: 'undo', wsId, unassignedLabel };
        events.push(rec);
        if (ws.boardReorganizingId || !ws.boardUndoMove) return Promise.resolve(false);
        const id = ws.boardUndoMove.todoId;
        ws.boardReorganizingId = id;
        const p = onUndo ? onUndo(rec, ws) : Promise.resolve(true);
        return p.finally(() => {
          if (ws.boardReorganizingId === id) ws.boardReorganizingId = '';
        });
      }
    };
    return ws;
  };

  const workspace = makeWorkspace('ws-1');

  const wrapped = `class Harness {
  workspace;
  onOpenTodo = () => {};
  constructor(workspace) {
    this.workspace = workspace;
  }
${methodsSrc}
}`;

  const kanbanKeys = Object.keys(TodoKanban);
  const kanbanVals = kanbanKeys.map((k) => TodoKanban[k]);

  const Harness = new Function(
    'Tokens',
    'Colors',
    'TODO_BOARD_SECTION_KEYS',
    'Wire',
    'todoWorkspaceStatus',
    'toastCenter',
    'Haptics',
    'tr',
    'nativeEnvironment',
    ...kanbanKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(
    { isCompactWidth: () => false },
    { needsMark: 'n', ai: 'a', positive: 'p', workingMark: 'w', secondary: 's' },
    ['needs_you', 'working', 'ready', 'checking', 'waiting', 'queued', 'open', 'done'],
    { text: () => '' },
    () => 'open',
    {
      success: (msg) => toasts.push({ kind: 'success', msg }),
      error: (msg) => toasts.push({ kind: 'error', msg })
    },
    {
      selection() { events.push({ kind: 'haptic', type: 'selection' }); },
      success() { events.push({ kind: 'haptic', type: 'success' }); },
      error() { events.push({ kind: 'haptic', type: 'error' }); }
    },
    (k) => k,
    { isCompactSlab: false, dark: false },
    ...kanbanVals
  );

  const harness = new Harness(workspace);
  return { harness, workspace, makeWorkspace, events, toasts, source };
}

async function flushMicrotasks(n = 6) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('TodoKanbanBoard deduplicates double-tap move/undo without spurious failure toast and fences unmount', async () => {
  const moveDef = createDeferred();
  const undoDef = createDeferred();

  const { harness, workspace, events, toasts, source } = loadKanbanHarness({
    onReorganize() { return moveDef.promise; },
    onUndo() { return undoDef.promise; }
  });

  if (typeof harness.aboutToAppear === 'function') harness.aboutToAppear();
  const card = { id: 't1', title: 'Ship fix', directionId: 'dir-a' };
  const target = { directionId: 'dir-b', label: 'Direction B', isUnassigned: false };

  // Double-tap applyMove synchronously: second call must NOT fire a spurious failure toast!
  const m1 = harness.applyMove(card, target);
  const m2 = harness.applyMove(card, target);
  await flushMicrotasks();

  assert.equal(events.filter((e) => e.kind === 'reorganize').length, 1, 'second applyMove must be blocked synchronously');
  assert.equal(toasts.length, 0, 'blocked duplicate applyMove must not emit kanban_move_failed toast');

  moveDef.resolve(true);
  await Promise.all([m1, m2]);
  await flushMicrotasks();
  assert.equal(toasts.length, 1);
  assert.equal(toasts[0].kind, 'success');

  // Double-tap handleUndoMove synchronously: second call must NOT fire spurious failure toast!
  const u1 = harness.handleUndoMove();
  const u2 = harness.handleUndoMove();
  await flushMicrotasks();
  assert.equal(events.filter((e) => e.kind === 'undo').length, 1, 'second handleUndoMove must be blocked synchronously');
  assert.equal(toasts.length, 1, 'blocked duplicate handleUndoMove must not emit kanban_move_failed toast');

  // Unmount while undo is in flight and workspace returns false (e.g. Hub switch): must NOT toast or haptic!
  if (typeof harness.aboutToDisappear === 'function') harness.aboutToDisappear();
  undoDef.resolve(false);
  await Promise.all([u1, u2]);
  await flushMicrotasks();
  assert.equal(toasts.length, 1, 'post-unmount failed undo must not emit kanban_move_failed toast');
  assert.equal(
    events.filter((e) => e.kind === 'haptic' && e.type === 'error').length,
    0,
    'post-unmount failed undo must not trigger error haptics'
  );

  assert.match(source, /aboutToDisappear\s*\(\)/, 'component must implement aboutToDisappear');
  assert.match(source, /@Monitor\([^)]*'workspace\.boardSubMode'[^)]*\)/, 'Monitor must observe workspace.boardSubMode');
});

test('TodoKanbanBoard closes stale move sheet and fences in-flight move on mode/workspace switch', async () => {
  const moveDef = createDeferred();
  const { harness, workspace, makeWorkspace, toasts } = loadKanbanHarness({
    onReorganize() { return moveDef.promise; }
  });

  if (typeof harness.aboutToAppear === 'function') harness.aboutToAppear();
  const card = { id: 't1', title: 'Ship fix', directionId: 'dir-a' };
  const target = { directionId: 'dir-b', label: 'Direction B', isUnassigned: false };

  harness.moveCardTarget = card;
  harness.moveSheetOpen = true;

  // Switching boardSubMode to 'status' must close moveSheetOpen and clear moveCardTarget.
  workspace.boardSubMode = 'status';
  if (typeof harness.onBoardContextChanged === 'function') harness.onBoardContextChanged();
  assert.equal(harness.moveSheetOpen, false, 'switching boardSubMode must close stale move sheet');
  assert.equal(harness.moveCardTarget, undefined, 'switching boardSubMode must clear stale moveCardTarget');

  // Start move, then switch workspace before completion -> late false result must not toast.
  workspace.boardSubMode = 'directions';
  if (typeof harness.onBoardContextChanged === 'function') harness.onBoardContextChanged();
  const m = harness.applyMove(card, target);
  harness.workspace = makeWorkspace('ws-2');
  if (typeof harness.onBoardContextChanged === 'function') harness.onBoardContextChanged();
  moveDef.resolve(false);
  await m;
  await flushMicrotasks();
  assert.equal(toasts.length, 0, 'stale move from old workspace must not emit error toast on new workspace');
});

test('seeded interleaving property: concurrent moves, undos, mode/workspace switches, and unmount never emit stale or duplicate error toasts', async () => {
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
    const rng = mulberry32(seed * 9001);
    const pending = [];
    let mounted = true;
    let wsSeq = 1;

    const { harness, makeWorkspace, toasts } = loadKanbanHarness({
      onReorganize(rec) {
        const d = createDeferred();
        pending.push({ d, wsId: rec.wsId, mode: harness.workspace.boardSubMode });
        return d.promise;
      },
      onUndo(rec) {
        const d = createDeferred();
        pending.push({ d, wsId: rec.wsId, mode: harness.workspace.boardSubMode });
        return d.promise;
      }
    });

    if (typeof harness.aboutToAppear === 'function') harness.aboutToAppear();
    const card = { id: 't1', title: 'Task 1', directionId: 'dir-a' };
    const opt = { directionId: 'dir-b', label: 'Dir B', isUnassigned: false };

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.25 && mounted) {
        void harness.applyMove(card, opt);
      } else if (r < 0.48 && mounted) {
        void harness.handleUndoMove();
      } else if (r < 0.60 && mounted) {
        harness.workspace.boardSubMode = harness.workspace.boardSubMode === 'directions' ? 'status' : 'directions';
        if (typeof harness.onBoardContextChanged === 'function') harness.onBoardContextChanged();
      } else if (r < 0.70 && mounted) {
        wsSeq++;
        harness.workspace = makeWorkspace(`ws-${wsSeq}`);
        if (typeof harness.onBoardContextChanged === 'function') harness.onBoardContextChanged();
      } else if (r < 0.76 && mounted) {
        mounted = false;
        if (typeof harness.aboutToDisappear === 'function') harness.aboutToDisappear();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        const toastsBefore = toasts.length;
        const stale = !mounted || harness.workspace.wsId !== item.wsId || harness.workspace.boardSubMode !== item.mode;
        item.d.resolve(rng() < 0.5);
        await flushMicrotasks(4);
        if (stale) {
          assert.equal(toasts.length, toastsBefore, `seed=${seed} step=${step}: stale move/undo leaked toast`);
        }
      }
    }

    while (pending.length > 0) {
      pending.pop().d.resolve(false);
    }
    await flushMicrotasks(4);
  }
});
