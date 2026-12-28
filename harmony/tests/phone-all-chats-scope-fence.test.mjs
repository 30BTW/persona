import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as BatchSelection from '../entry/src/main/ets/core/BatchSelection.ts';

const PAGE_PATH = new URL('../entry/src/main/ets/components/PhoneAllChats.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeRow(id, { state = 'unread', machine = 'm1', title = '' } = {}) {
  return {
    id,
    session: id,
    machine,
    title: title || id,
    state,
    key: () => `${machine}:${id}`,
    data: () => ({ unread: state === 'unread', machine_id: machine, session_id: id })
  };
}

function loadPhoneAllChatsHarness() {
  const src = readFileSync(PAGE_PATH, 'utf8');
  const structStart = src.indexOf('export struct PhoneAllChats {');
  const firstBuilder = src.indexOf('  @Builder displayMenu(', structStart);
  assert.ok(structStart > 0 && firstBuilder > structStart);

  const bodySrc = src
    .slice(structStart, firstBuilder)
    .replace('export struct PhoneAllChats {', 'class PhoneAllChatsHarness {')
    .replace(/@Require\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Event\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const wrapped = `${bodySrc}
  getUIContext() {
    return {
      showAlertDialog: (cfg) => this.__onDialog(cfg)
    };
  }
}`;

  const toasts = [];
  const toastCenter = {
    success(msg, actionLabel, onAction) { toasts.push({ kind: 'success', msg, actionLabel, onAction }); },
    error(msg) { toasts.push({ kind: 'error', msg }); },
    info(msg) { toasts.push({ kind: 'info', msg }); }
  };

  const hooks = {
    onArchive: null,
    onSeenCall: null
  };

  class FakeAllChatActions {
    constructor() {
      this.hidden = [];
      this.notice = '';
      this.failure = false;
      this.closed = 0;
      this.boundModel = null;
      this.archiveCalls = [];
    }
    bind(model) { this.boundModel = model; }
    close() { this.closed++; }
    clearNotice() { this.notice = ''; this.failure = false; }
    canChangeChat() { return true; }
    async archive(target) {
      this.archiveCalls.push({ scope: this.boundModel?.scope(), session: target.session });
      if (hooks.onArchive) return await hooks.onArchive(target, this);
      this.notice = 'phone_chat_archived';
      this.failure = false;
    }
  }

  class FakeAdminWorkspace {
    constructor() { this.assistantData = {}; this.saving = false; }
    hide() {}
    showsConversationOptions() { return false; }
    async open() {}
  }

  class FakeArrayDataSource {
    replaceAll() {}
  }

  class FakeChatActionTarget {
    constructor(model, row) {
      this.model = model;
      this.row = row;
      this.key = row.key();
      this.session = row.session || row.id;
    }
  }

  const batchKeys = Object.keys(BatchSelection);
  const batchVals = batchKeys.map((k) => BatchSelection[k]);

  const HarnessClass = new Function(
    'setInterval',
    'clearInterval',
    'setTimeout',
    'clearTimeout',
    'AllChatActions',
    'ChatActionTarget',
    'AdminWorkspace',
    'ArrayDataSource',
    'Scroller',
    'toastCenter',
    'Haptics',
    'nativeEnvironment',
    'tr',
    'trError',
    'formatCount',
    'orthogonalAllAssistantChatGroups',
    'reconcileBoundRows',
    'assistantChatState',
    'assistantChatSource',
    'assistantChatSourceKey',
    'allChatDetail',
    'sidebarConversationTitle',
    'CONVERSATION_ORDER_UNSUPPORTED',
    'Wire',
    'Symbols',
    'Colors',
    'Tokens',
    'KeyCode',
    'KeyType',
    'Edge',
    'i18n',
    ...batchKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn PhoneAllChatsHarness;'
  )(
    () => 1,
    () => {},
    () => 1,
    () => {},
    FakeAllChatActions,
    FakeChatActionTarget,
    FakeAdminWorkspace,
    FakeArrayDataSource,
    class FakeScroller { scrollEdge() {} },
    toastCenter,
    { tap() {}, selection() {}, success() {}, error() {}, tick() {} },
    { isCompactSlab: false, dark: false, hasActiveTextInput: false },
    (k) => k,
    (k) => k,
    (_tr, _one, many, n) => `${many}:${n}`,
    (conversations) => [{ id: 'all', rows: conversations.slice() }],
    (_prev, next, keyOf) => next.map((value) => ({ key: keyOf(value), value })),
    (row) => row.state || 'idle',
    () => '',
    () => '',
    () => '',
    (row) => row.title,
    'conversation_order_unsupported',
    {
      text: (obj, k, fb = '') => (obj && typeof obj[k] === 'string' ? obj[k] : fb),
      bool: (obj, k) => Boolean(obj && obj[k]),
      parse: () => ({}),
      payload: () => ({})
    },
    { check: 'check' },
    { danger: 'red' },
    { isCompactWidth: () => true },
    { KEYCODE_SHIFT_LEFT: 1, KEYCODE_SHIFT_RIGHT: 2, KEYCODE_A: 3, KEYCODE_ESCAPE: 4 },
    { Down: 0, Up: 1 },
    { Top: 0 },
    { System: { getSystemLanguage: () => 'en-US' } },
    ...batchVals
  );

  function createModel(hubId, rows) {
    let gen = 1;
    let scope = `${hubId}:mgr-a`;
    const calls = {
      resetOrder: [],
      saveOrder: [],
      stepOrder: [],
      moveOrder: [],
      seen: [],
      refresh: []
    };
    const model = {
      connected: true,
      demo: false,
      error: '',
      language: 'en-US',
      profile: { id: hubId, manager: 'mgr-a' },
      features: [],
      mainId: '',
      mainMachineId: '',
      sidebarConfig: '{}',
      conversationOrder: ['c1', 'c2'],
      conversations: rows,
      calls,
      scope: () => scope,
      connectionGeneration: () => gen,
      owns: (g, s) => g === gen && s === scope,
      operationBlocked: () => false,
      repo: () => ({
        async call(path, method, body, op, admit) {
          calls.seen.push({ path, scope, gen, admitOk: admit ? admit() : true });
          if (hooks.onSeenCall) return await hooks.onSeenCall({ path, scope, gen, admit });
          return {};
        }
      }),
      async refresh() {
        calls.refresh.push(scope);
      },
      async stepConversation(id, step, shown) {
        const rec = { id, step, shown, scope, gen };
        calls.stepOrder.push(rec);
        return hooks.onStep ? await hooks.onStep(rec) : true;
      },
      async moveConversation(shown, from, to) {
        const rec = { shown, from, to, scope, gen };
        calls.moveOrder.push(rec);
        return hooks.onMove ? await hooks.onMove(rec) : true;
      },
      async resetConversationOrder() {
        const before = model.conversationOrder.slice();
        const rec = { before, scope, gen };
        calls.resetOrder.push(rec);
        const res = hooks.onReset ? await hooks.onReset(rec) : before;
        if (res) model.conversationOrder = [];
        return res;
      },
      async saveConversationOrder(order) {
        const rec = { order: order.slice(), scope, gen };
        calls.saveOrder.push(rec);
        const ok = hooks.onSave ? await hooks.onSave(rec) : true;
        if (ok) model.conversationOrder = order.slice();
        return ok;
      },
      _switchHub(nextHub, nextRows) {
        gen++;
        scope = `${nextHub}:mgr-a`;
        model.profile = { id: nextHub, manager: 'mgr-a' };
        model.conversationOrder = [];
        model.conversations = nextRows;
      },
      _bumpGen() {
        gen++;
      }
    };
    return model;
  }

  return { HarnessClass, createModel, toasts, hooks };
}

async function flush(n = 8) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('resetOrderToActivityTime Undo after Hub switch must not overwrite Hub B conversationOrder', async () => {
  const { HarnessClass, createModel, toasts } = loadPhoneAllChatsHarness();
  const model = createModel('hub-a', [makeRow('a1'), makeRow('a2')]);
  model.conversationOrder = ['a2', 'a1'];

  const view = new HarnessClass();
  view.model = model;
  view.showDirectionBadges = false;
  view.history = { revision: 0, known: () => new Set(), refresh: async () => {} };
  view.__onDialog = () => {};
  view.aboutToAppear();

  await view.resetOrderToActivityTime();
  assert.equal(toasts.length, 1);
  assert.equal(typeof toasts[0].onAction, 'function');

  // User switches from Hub A to Hub B (which has default empty conversationOrder).
  model._switchHub('hub-b', [makeRow('b1'), makeRow('b2')]);
  view.synchronize();

  // User taps Undo on the lingering Hub A toast.
  toasts[0].onAction();
  await flush();

  assert.equal(model.calls.saveOrder.length, 0, 'Hub A undo must NEVER call saveConversationOrder on Hub B');
  assert.deepEqual(model.conversationOrder, [], 'Hub B conversationOrder must stay untouched');
});

test('batch archive dialog and in-flight batch loops fence across Hub switch and unmount without deadlocking batchBusy', async () => {
  const { HarnessClass, createModel, toasts, hooks } = loadPhoneAllChatsHarness();
  const model = createModel('hub-a', [makeRow('a1'), makeRow('a2')]);

  const dialogs = [];
  const view = new HarnessClass();
  view.model = model;
  view.showDirectionBadges = false;
  view.history = { revision: 0, known: () => new Set(), refresh: async () => {} };
  view.__onDialog = (cfg) => dialogs.push(cfg);
  view.aboutToAppear();

  // Case 1: Dialog opened on Hub A, then user switches to Hub B before clicking Archive.
  view.batchSelection = BatchSelection.selectAllBatchItems(view.visibleChatIds());
  view.confirmChatsBatchArchive();
  assert.equal(dialogs.length, 1);

  model._switchHub('hub-b', [makeRow('b1')]);
  view.synchronize();
  assert.equal(view.batchSelection.active, false, 'rebound must clear prior Hub batch selection');

  dialogs[0].secondaryButton.action();
  await flush();
  assert.equal(view.actions.archiveCalls.length, 0, 'stale Hub A confirm dialog must not archive after Hub switch');

  // Case 2: Mid-loop batch archive interrupted by Hub switch -> stops after chat 1, no toast on Hub B, batchBusy cleared.
  const gate1 = createDeferred();
  let callIdx = 0;
  hooks.onArchive = async (_target, actions) => {
    callIdx++;
    if (callIdx === 1) await gate1.promise;
    actions.notice = 'phone_chat_archived';
    actions.failure = false;
  };
  model._switchHub('hub-a', [makeRow('a1'), makeRow('a2')]);
  view.synchronize();
  view.batchSelection = BatchSelection.selectAllBatchItems(view.visibleChatIds());
  const runPromise = view.runChatsBatchArchive(view.selectedChatBindings());
  await flush();
  assert.equal(view.batchBusy, true);
  assert.equal(view.actions.archiveCalls.length, 1);

  // Switch to Hub C while chat 1 archive is in flight.
  model._switchHub('hub-c', [makeRow('c1')]);
  view.synchronize();
  assert.equal(view.batchBusy, false, 'Hub switch must immediately release batchBusy for the new Hub');

  gate1.resolve();
  await runPromise;
  assert.equal(view.actions.archiveCalls.length, 1, 'must NOT continue archiving chat 2 after Hub switch');
  assert.equal(toasts.length, 0, 'must NOT emit Hub A archive toast after switching to Hub C');

  // Case 3: Batch mark-seen interrupted by unmount -> stops looping and emits no toast/refresh.
  hooks.onSeenCall = () => gate2.promise;
  const gate2 = createDeferred();
  model._switchHub('hub-d', [makeRow('d1'), makeRow('d2')]);
  view.synchronize();
  view.batchSelection = BatchSelection.selectAllBatchItems(view.visibleChatIds());
  const seenPromise = view.runChatsBatchMarkSeen();
  await flush();
  assert.equal(model.calls.seen.length, 1);

  view.aboutToDisappear();
  gate2.resolve({});
  await seenPromise;
  assert.equal(model.calls.seen.length, 1, 'must NOT send second /seen after unmount');
  assert.equal(model.calls.refresh.length, 0, 'must NOT call model.refresh after unmount');
  assert.equal(toasts.length, 0, 'must NOT toast after unmount');
});

test('stepRowOrder, handleDragMove, and keyboard done suppress stale error/success side effects after Hub switch', async () => {
  const { HarnessClass, createModel, toasts, hooks } = loadPhoneAllChatsHarness();
  const model = createModel('hub-a', [makeRow('a1'), makeRow('a2')]);

  const stepGate = createDeferred();
  const dragGate = createDeferred();
  const seenGate = createDeferred();
  hooks.onStep = () => stepGate.promise;
  hooks.onMove = () => dragGate.promise;
  hooks.onSeenCall = () => seenGate.promise;

  const view = new HarnessClass();
  view.model = model;
  view.showDirectionBadges = false;
  view.history = { revision: 0, known: () => new Set(), refresh: async () => {} };
  view.__onDialog = () => {};
  view.aboutToAppear();

  const pStep = view.stepRowOrder(view.rows[1].value, -1);
  const pDrag = view.handleDragMove(0, 1);
  view.focusedRowIndex = 0;
  view.keyboardCommand = 'done';
  view.keyboardSeq = 1;
  view.onChatKeyboardCommand();
  await flush();

  const snapBefore = view.orderSnapRev;
  model._switchHub('hub-b', [makeRow('b1')]);
  view.synchronize();

  stepGate.resolve(false);
  dragGate.resolve(false);
  seenGate.resolve({});
  await Promise.all([pStep, pDrag]);
  await flush();

  assert.equal(view.orderSnapRev, snapBefore, 'stale reorder failures must not bump orderSnapRev on Hub B');
  assert.equal(model.calls.refresh.length, 0, 'stale keyboard done must not refresh Hub B');
  assert.equal(toasts.length, 0, 'stale reorder/seen callbacks must not toast on Hub B');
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

test('40-seed deterministic interleaving: Hub switches, undo, batch actions, and unmount never cross scopes', async () => {
  for (let seed = 1; seed <= 40; seed++) {
    const rng = mulberry32(seed);
    const { HarnessClass, createModel, toasts, hooks } = loadPhoneAllChatsHarness();
    let hubIdx = 0;
    const makeHubRows = (h) => [makeRow(`h${h}-1`), makeRow(`h${h}-2`)];
    const model = createModel('hub-0', makeHubRows(0));

    const pendingOps = [];
    const dialogs = [];
    const undoClosures = [];
    let crossHubWrite = null;

    hooks.onArchive = (target, actions) => {
      const originScope = model.scope();
      const d = createDeferred();
      pendingOps.push(() => {
        actions.notice = 'phone_chat_archived';
        actions.failure = false;
        d.resolve();
      });
      if (!target.session.startsWith(`h${hubIdx}-`)) {
        crossHubWrite = `archive ${target.session} on ${originScope}`;
      }
      return d.promise;
    };
    hooks.onSeenCall = ({ path }) => {
      const d = createDeferred();
      pendingOps.push(() => d.resolve({}));
      if (!path.includes(`h${hubIdx}-`)) {
        crossHubWrite = `seen ${path} on hub-${hubIdx}`;
      }
      return d.promise;
    };
    hooks.onReset = (rec) => {
      const d = createDeferred();
      pendingOps.push(() => d.resolve(rec.before));
      return d.promise;
    };
    hooks.onSave = (rec) => {
      // Saved order IDs must match the currently active hub prefix.
      if (rec.order.some((id) => !id.startsWith(`h${hubIdx}-`))) {
        crossHubWrite = `saveOrder ${JSON.stringify(rec.order)} on hub-${hubIdx}`;
      }
      return Promise.resolve(true);
    };
    hooks.onStep = () => {
      const d = createDeferred();
      pendingOps.push(() => d.resolve(rng() < 0.5));
      return d.promise;
    };

    const view = new HarnessClass();
    view.model = model;
    view.showDirectionBadges = false;
    view.history = { revision: 0, known: () => new Set(), refresh: async () => {} };
    view.__onDialog = (cfg) => dialogs.push(cfg);
    view.aboutToAppear();
    model.conversationOrder = ['h0-2', 'h0-1'];

    let mounted = true;
    let toastsAfterUnmount = 0;

    for (let step = 0; step < 30; step++) {
      const toastCountBefore = toasts.length;
      const r = rng();
      if (r < 0.18 && mounted) {
        hubIdx++;
        model._switchHub(`hub-${hubIdx}`, makeHubRows(hubIdx));
        model.conversationOrder = rng() < 0.5 ? [`h${hubIdx}-2`, `h${hubIdx}-1`] : [];
        view.synchronize();
      } else if (r < 0.32 && mounted) {
        view.batchSelection = BatchSelection.selectAllBatchItems(view.visibleChatIds());
        view.confirmChatsBatchArchive();
      } else if (r < 0.44 && mounted) {
        view.batchSelection = BatchSelection.selectAllBatchItems(view.visibleChatIds());
        void view.runChatsBatchMarkSeen();
      } else if (r < 0.56 && mounted) {
        void view.resetOrderToActivityTime();
      } else if (r < 0.66 && mounted && view.rows.length > 1) {
        void view.stepRowOrder(view.rows[1].value, -1);
      } else if (r < 0.76 && dialogs.length > 0) {
        const dlg = dialogs.shift();
        dlg.secondaryButton.action();
      } else if (r < 0.86 && undoClosures.length > 0) {
        const fn = undoClosures.shift();
        fn();
      } else if (r < 0.96 && pendingOps.length > 0) {
        const idx = Math.floor(rng() * pendingOps.length);
        pendingOps.splice(idx, 1)[0]();
      } else if (mounted && step > 22) {
        mounted = false;
        view.aboutToDisappear();
      }

      await flush(6);
      for (let i = toastCountBefore; i < toasts.length; i++) {
        if (!mounted) toastsAfterUnmount++;
        if (typeof toasts[i].onAction === 'function') undoClosures.push(toasts[i].onAction);
      }
      assert.equal(crossHubWrite, null, `seed=${seed} step=${step}: ${crossHubWrite}`);
    }

    // Drain remaining ops and verify clean quiescence.
    while (pendingOps.length > 0) {
      pendingOps.shift()();
      await flush(6);
    }
    assert.equal(crossHubWrite, null, `seed=${seed}: ${crossHubWrite}`);
    assert.equal(toastsAfterUnmount, 0, `seed=${seed}: must emit zero toasts after unmount`);
    assert.equal(view.batchBusy, false, `seed=${seed}: batchBusy must not stay stuck`);
  }
});
