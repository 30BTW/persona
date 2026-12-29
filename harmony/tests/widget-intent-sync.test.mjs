import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

// Only platform I/O is simulated. The card handler, FormAbility transaction,
// queue drain, mutation receipts, controller and HTTP request builder are production.
let state;
const pause = () => new Promise(resolve => setImmediate(resolve));
globalThis.__r19Store = {
  async get(_ctx, key) { return state.store[key] || ''; },
  async getMany(_ctx, keys) {
    if (state.getManyGate) {
      const gate = state.getManyGate;
      state.getManyGate = undefined;
      gate.entered.resolve();
      await gate.release.promise;
    }
    return Object.fromEntries(keys.map(key => [key, state.store[key] || '']));
  },
  async update(_ctx, keys, mutate) {
    const current = Object.fromEntries(keys.map(key => [key, state.store[key] || '']));
    const result = mutate(current);
    Object.assign(state.store, result.writes);
    return result.result;
  },
  async suppressSnapshots() {},
  async readFormRegistryMirror() {
    return { form_ids: state.store.form_ids || '[]', form_dims: state.store.form_dims || '{}', form_names: state.store.form_names || '{}' };
  }
};
globalThis.__r19Provider = {
  async updateForm(id, payload) {
    const gate = state.gate;
    state.gate = undefined;
    if (gate) {
      gate.entered.resolve();
      await gate.release.promise;
      if (gate.reject) throw new Error('transient IPC failure');
    }
    state.publications.push(payload);
  }
};

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {}, Want = {};'],
  ['@kit.ArkTS', 'export const util = { generateRandomUUID: () => crypto.randomUUID() };'],
  ['@kit.FormKit', 'export class FormExtensionAbility {} export const formInfo = {}, ' +
    'formBindingData = { createFormBindingData: p => p }, formProvider = globalThis.__r19Provider;'],
  ['../platform/LocalStore', 'export class LocalStore {}'],
  ['../platform/HubTransport', 'export class EndpointConfig {} export class HubTransport {} export class HttpFailure extends Error { constructor(status,code) { super(code);this.status=status;this.code=code; } }'],
  ['../platform/WidgetSharedStore', 'export const widgetSharedStore = globalThis.__r19Store;'],
  ['./WidgetSharedStore', 'export const widgetSharedStore = globalThis.__r19Store;'],
  ['./WidgetRecordingClock', 'export const widgetRecordingClock = { startFor: () => 0 };']
]);
registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: 'r19:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.'))
      return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('r19:')) return { format: 'module', source: stubs.get(url.slice(4)), shortCircuit: true };
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const text = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(text, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { refreshWidgetFromModelNow, scheduleWidgetSnapshotSync, drainPendingWidgetTodoToggles, clearWidgetSnapshot } =
  await import('../entry/src/main/ets/platform/NativeFormSync.ets');
const { default: FormAbility } = await import('../entry/src/main/ets/formability/PersonaFormAbility.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { ClientResourceController } = await import('../entry/src/main/ets/models/ClientResourceController.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { HttpFailure } = await import('../platform/HubTransport');
const { parseWidgetCardsSnapshot, parsePendingTodoToggles } = await import('../entry/src/main/ets/core/WidgetCards.ts');
const card = readFileSync(new URL('../entry/src/main/ets/widget/pages/TodosInteractiveWidget.ets', import.meta.url), 'utf8');
const parseRows = card.slice(card.indexOf('function parseCardTodos('), card.indexOf('@Entry('));
const methods = card.slice(card.indexOf('  private '), card.indexOf('  @Builder '));
const click = card.match(/\.onClick\(\(\) => (this\.toggleTodo\([^\n]+\))\)/)[1];
const makeCard = Function('postCardAction', stripTypeScriptTypes(parseRows +
  '\nclass Card {\n' + methods + '\nclick(item) { ' + click + '; }\n}') + '\nreturn Card;');
function displayedTap(binding) {
  let posted;
  const Card = makeCard((_self, action) => { posted = action; });
  const instance = Object.assign(new Card(), binding);
  const row = instance.visibleRows()[0];
  assert.ok(row, 'the rendered row must be tappable');
  return () => {
    instance.click(row);
    assert.equal(posted.action, 'message');
    return posted.params;
  };
}

function todo(done, revision = done ? 2 : 1, manager = 'm') {
  return ResourceRow.from({ id: 'T', manager, title: 'Buy rice', state_revision: revision,
    done_at: done ? '2026-12-28T00:00:00Z' : '' }, 'todo');
}
const visible = () => state.publications.at(-1);
const done = binding => JSON.parse(binding.todosJson)[0]?.done;
const cached = () => parseWidgetCardsSnapshot(state.store.cards_snapshot).todos[0]?.done;
const queued = () => parsePendingTodoToggles(state.store.pending_todo_toggles);
const delayPublication = (reject = false) =>
  state.gate = { entered: Promise.withResolvers(), release: Promise.withResolvers(), reject };

async function fixture(initial = false) {
  state = { store: { form_ids: '["1"]', form_names: '{"1":"TodosInteractiveWidget"}' },
    publications: [], patches: [], errors: [], reads: 0, details: [] };
  const data = new Map();
  const repo = new HubRepository({ hubId: 'p', managerId: 'm' }, {
    get: async key => data.get(key) || '', put: async (key, raw) => data.set(key, raw), remove: async key => data.delete(key)
  }, undefined, 'm', {
    async request(path, method, body) {
      if (method === 'GET') {
        state.reads++;
        if (path.startsWith('/api/v1/tasks/')) {
          state.details.push(path);
          if (state.detailAbsent) {
            const absent = new HttpFailure(404, 'route_not_found');
            absent.rawBody = '404 page not found\n';
            throw absent;
          }
          if (state.detailGate) {
            state.detailGate.entered.resolve();
            await state.detailGate.release.promise;
          }
          return JSON.stringify({ task: state.taskDetail ?? state.detail });
        }
        if (path.startsWith('/api/v1/todos/')) {
          state.details.push(path);
          if (state.detailGate) {
            state.detailGate.entered.resolve();
            await state.detailGate.release.promise;
          }
          return JSON.stringify({ todo: state.legacyDetail ?? state.detail });
        }
        return JSON.stringify({ tasks: (state.remote || model.todos).map(item => item.data()) });
      }
      const patch = JSON.parse(body);
      state.patches.push({ path, method, patch });
      if (state.zeroVersionConflictOnce && patch.expected_version === 0) {
        state.zeroVersionConflictOnce = false;
        if (state.revisionAfterConflict !== undefined) {
          state.taskDetail = { ...(state.taskDetail ?? state.detail), state_revision: state.revisionAfterConflict };
        }
        throw new HttpFailure(409, 'version_conflict');
      }
      if (state.patchGate) {
        const gate = state.patchGate;
        state.patchGate = undefined;
        gate.entered.resolve();
        await gate.release.promise;
      }
      if (state.remote && patch.expected_version !== state.remote[0].data().state_revision)
        throw new HttpFailure(409, 'version_conflict');
      const nextRev = state.remote ? state.remote[0].data().state_revision + 1 : 3;
      const nextRow = todo(patch.done, nextRev);
      if (state.remote) state.remote = [nextRow];
      return JSON.stringify({ task: nextRow.data() });
    }
  });
  const profile = { id: 'p', manager: 'm' };
  const model = {
    profile, profiles: [profile], ready: true, connected: true, demo: false,
    selected: { title: '', kind: '' }, sessions: [], messages: [], machines: [], unresolvedWrites: [],
    todos: [todo(initial)], resourceRows: [], pendingSignalsRev: 0,
    scope: () => JSON.stringify([model.profile.id, model.profile.manager]),
    connectionGeneration: () => 1, owns: (g, scope) => g === 1 && scope === model.scope(),
    repo: () => repo, operationBlocked: () => false, reportError: error => state.errors.push(error)
  };
  const todoRead = { change: 0 }, inboxRead = { change: 0 };
  const ctl = new ClientResourceController(model, { repository: () => repo, todoRead: () => todoRead,
    inboxRead: () => inboxRead, refreshMainBackgroundProjection() {}, failure: model.reportError });
  model.applyPendingWidgetTodoToggle = ctl.applyWidgetTodoToggle.bind(ctl);
  model.refreshTodosSnapshot = ctl.refreshTodosSnapshot.bind(ctl);
  const form = new FormAbility();
  const event = async params => {
    form.onFormEvent('1', JSON.stringify(params));
    await pause();
  };
  await refreshWidgetFromModelNow({}, model);
  assert.equal(done(visible()), initial);
  return { model, form, event };
}

for (const rejected of [false, true]) {
  test('R19 scheduled A → B → A restores both persisted and visible A after a slow ' +
    (rejected ? 'failed' : 'successful') + ' FormKit delivery', async t => {
    t.mock.timers.enable({ apis: ['setTimeout'] });
    const { model } = await fixture();
    const publish = async value => {
      model.todos = [todo(value)];
      scheduleWidgetSnapshotSync({}, model);
      t.mock.timers.tick(601);
      await pause();
    };
    const gate = delayPublication(rejected);
    await publish(true);
    await gate.entered.promise;
    assert.deepEqual([done(visible()), cached()], [false, true]);
    await publish(false);
    gate.release.resolve();
    await pause();
    const afterReturn = { cache: cached(), desktop: done(visible()) };
    const count = state.publications.length;
    await publish(false);
    assert.deepEqual({ afterReturn, cache: cached(), desktop: done(visible()) }, {
      afterReturn: { cache: false, desktop: false }, cache: false, desktop: false
    });
    assert.equal(state.publications.length, count, 'an idle settled snapshot still deduplicates');
  });
}

for (const initial of [false, true]) {
  test('R19 a delayed previous rendered tap never reverses an already ' + (initial ? 'open' : 'done') + ' task', async () => {
    const { model, event } = await fixture(initial);
    const tap = displayedTap(visible());
    const gate = delayPublication();
    model.todos = [todo(!initial)];
    const publishing = refreshWidgetFromModelNow({}, model);
    await gate.entered.promise;
    assert.deepEqual([done(visible()), cached()], [initial, !initial]);
    await event(tap());
    const planned = queued();
    gate.release.resolve();
    await publishing;
    await drainPendingWidgetTodoToggles({}, model);
    assert.deepEqual({ planned, requests: state.patches, cache: cached(), desktop: done(visible()), errors: state.errors },
      { planned: [], requests: [], cache: !initial, desktop: !initial, errors: [] });
  });

  test('R19 an explicit target ' + !initial + ' survives duplicate delivery and sends its rendered revision once', async () => {
    const { model, event } = await fixture(initial);
    const tap = displayedTap(visible());
    const params = tap();
    await event(params);
    await event(params);
    const targets = queued().map(q => q.done);
    await drainPendingWidgetTodoToggles({}, model);
    assert.deepEqual({ targets, requests: state.patches, cache: cached(), desktop: done(visible()), errors: state.errors }, {
      targets: [!initial], requests: [{ method: 'PATCH', path: '/api/v1/tasks/T?manager=m',
        patch: { done: !initial, expected_version: initial ? 2 : 1 } }],
      cache: !initial, desktop: !initial, errors: []
    });
  });
}

for (const change of ['Hub', 'manager', 'demo mode', 'same-value row revision']) {
  test('R19 old tap on an identical task ID after different ' + change + ' only refreshes', async () => {
    const { model, event } = await fixture();
    const tap = displayedTap(visible());
    if (change === 'Hub') model.profile = { id: 'q', manager: 'm' };
    if (change === 'manager') model.profile = { id: 'p', manager: 'n' };
    if (change === 'demo mode') model.demo = true;
    if (change === 'same-value row revision') model.todos = [todo(false, 5)];
    if (change === 'manager') model.todos = [todo(false, 1, 'n')];
    await refreshWidgetFromModelNow({}, model);
    const count = state.publications.length;
    await event(tap());
    assert.deepEqual({ queue: queued(), shown: done(visible()), persisted: cached(), refreshed: state.publications.length > count },
      { queue: [], shown: false, persisted: false, refreshed: true });
  });
}

test('R19 bare legacy and partial toggle_todo messages fail closed to refresh-only and push versioned renderId bindings', async () => {
  for (const initial of [false, true]) {
    const { model, event } = await fixture(initial);
    const before = state.publications.length;
    await event({ op: 'toggle_todo', todoId: 'T' });
    await event({ op: 'toggle_todo', todoId: 'T', done: !initial });
    await event({ op: 'toggle_todo', todoId: 'T', renderId: 'stale-without-done' });
    await event({ op: 'toggle_todo', todoId: 'T', done: !initial, renderId: '' });
    await drainPendingWidgetTodoToggles({}, model);
    assert.deepEqual({ queue: queued(), patches: state.patches, shown: done(visible()), cached: cached(), refreshed: state.publications.length > before },
      { queue: [], patches: [], shown: initial, cached: initial, refreshed: true });
    // The refresh delivered a verified renderId binding so the next tap succeeds with explicit intent.
    const nextTap = displayedTap(visible())();
    assert.equal(typeof nextTap.renderId, 'string');
    assert.ok(nextTap.renderId.length > 0);
    assert.equal(nextTap.done, !initial);
  }

  // After switching Hub or manager, a bare legacy tap can never mutate the new owner even before repaint.
  const { model, event } = await fixture(false);
  const gate = delayPublication();
  model.profile = { id: 'p', manager: 'n' };
  model.todos = [todo(false, 1, 'n')];
  const switching = refreshWidgetFromModelNow({}, model);
  await gate.entered.promise;
  const tapDone = event({ op: 'toggle_todo', todoId: 'T' });
  gate.release.resolve();
  await switching;
  await tapDone;
  await drainPendingWidgetTodoToggles({}, model);
  assert.deepEqual({ queue: queued(), patches: state.patches, shown: done(visible()), cached: cached() },
    { queue: [], patches: [], shown: false, cached: false });
});

test('R19 an intervening server edit conflicts once and refreshes without an unconditional retry', async () => {
  const { model, event } = await fixture();
  await event(displayedTap(visible())());
  assert.deepEqual(queued().map(q => q.done), [true]);
  state.remote = [todo(false, 7)];
  await drainPendingWidgetTodoToggles({}, model);
  await drainPendingWidgetTodoToggles({}, model);
  assert.deepEqual({ requests: state.patches.map(r => r.patch), queue: queued(), revision: model.todos[0].data().state_revision,
    shown: done(visible()), persisted: cached(), reads: state.reads },
    { requests: [{ done: true, expected_version: 1 }], queue: [], revision: 7, shown: false, persisted: false, reads: 1 });
});

for (const revision of [0, undefined]) {
  test('R19 preserve revision ' + revision + ' across a cold card toggle', async () => {
    const { model, event } = await fixture();
    const row = todo(false).data();
    if (revision === undefined) delete row.state_revision;
    else row.state_revision = revision;
    model.todos = [ResourceRow.from(row, 'todo')];
    await refreshWidgetFromModelNow({}, model);
    await event(displayedTap(visible())());
    await drainPendingWidgetTodoToggles({}, model);
    assert.deepEqual(state.patches.map(r => r.patch), [revision === undefined ? { done: true } : { done: true, expected_version: 0 }]);
  });
}

async function sparseFixture() {
  const { model, event } = await fixture();
  const summary = { id: 'T', manager: 'm', title: 'Buy rice', phase: 'idle', updated_at: '2026-12-28T00:00:01.000042Z' };
  model.todos = [ResourceRow.from(summary, 'todo')];
  state.detail = { ...summary, state_revision: 6 };
  await refreshWidgetFromModelNow({}, model);
  await event(displayedTap(visible())());
  return { model, event };
}

for (const change of ['unchanged', 'already done', 'edited', 'invalid revision', 'wrong manager']) {
  test('R19 sparse TaskSummary uses the exact single-row revision when detail is ' + change, async () => {
    const { model } = await sparseFixture();
    if (change === 'already done') state.detail.done_at = '2026-12-28T00:00:02Z';
    if (change === 'edited') state.detail.updated_at = '2026-12-28T00:00:01.000043Z';
    if (change === 'wrong manager') state.detail.manager = 'n';
    if (change === 'invalid revision') state.detail.state_revision = '6';
    await drainPendingWidgetTodoToggles({}, model);
    assert.deepEqual({ details: state.details, writes: state.patches.map(r => r.patch), pending: queued() }, {
      details: ['/api/v1/tasks/T?manager=m'],
      writes: change === 'unchanged' ? [{ done: true, expected_version: 6 }] : [],
      pending: []
    });
  });
}

test('R19 sparse card detail uses the task route and never requests the legacy ledger on a new hub', async () => {
  const { model } = await sparseFixture();
  await drainPendingWidgetTodoToggles({}, model);
  assert.deepEqual(state.details, ['/api/v1/tasks/T?manager=m']);
  assert.equal(state.details.some(p => p.startsWith('/api/v1/todos')), false);
  assert.deepEqual(state.patches.map(r => r.patch), [{ done: true, expected_version: 6 }]);
});

test('R19 sparse card detail falls back to /todos only when the task route is absent on an old hub', async () => {
  const { model } = await sparseFixture();
  state.detailAbsent = true;
  await drainPendingWidgetTodoToggles({}, model);
  assert.deepEqual(state.details, ['/api/v1/tasks/T?manager=m', '/api/v1/todos/T?manager=m']);
  assert.deepEqual(state.patches.map(r => r.patch), [{ done: true, expected_version: 6 }]);
});

test('R19 v0.28 detail omits revision: 409 on version 0 is recovered from the legacy detail and retried', async () => {
  const { model, event } = await sparseFixture();
  const stamp = '2026-12-28T00:00:01.000042Z';
  state.taskDetail = { id: 'T', manager: 'm', title: 'Buy rice', phase: 'idle', updated_at: stamp };
  state.legacyDetail = { id: 'T', manager: 'm', title: 'Buy rice', updated_at: stamp, state_revision: 3 };
  state.zeroVersionConflictOnce = true;
  await drainPendingWidgetTodoToggles({}, model);
  assert.deepEqual(state.details, [
    '/api/v1/tasks/T?manager=m',
    '/api/v1/tasks/T?manager=m',
    '/api/v1/todos/T?manager=m'
  ]);
  assert.deepEqual(state.patches.map(r => r.patch), [
    { done: true, expected_version: 0 },
    { done: true, expected_version: 3 }
  ]);
  assert.deepEqual(queued(), []);
});

test('R19 a v0.29 revision conflict after the clock preflight drops without a legacy detail read', async () => {
  const { model, event } = await sparseFixture();
  const stamp = '2026-12-28T00:00:01.000042Z';
  state.taskDetail = { id: 'T', manager: 'm', title: 'Buy rice', phase: 'idle', updated_at: stamp };
  state.zeroVersionConflictOnce = true;
  state.revisionAfterConflict = 7;
  await drainPendingWidgetTodoToggles({}, model);
  assert.deepEqual(state.details, [
    '/api/v1/tasks/T?manager=m',
    '/api/v1/tasks/T?manager=m'
  ]);
  assert.equal(state.details.some(p => p.startsWith('/api/v1/todos')), false);
  assert.deepEqual(state.patches.map(r => r.patch), [{ done: true, expected_version: 0 }]);
  assert.deepEqual(queued(), []);
});

test('R19 a replacement tap while validating a sparse row supersedes the earlier click before PATCH', async () => {
  const { model, event } = await sparseFixture();
  const gate = state.detailGate = { entered: Promise.withResolvers(), release: Promise.withResolvers() };
  const draining = drainPendingWidgetTodoToggles({}, model);
  await pause();
  await event(displayedTap(visible())());
  gate.release.resolve();
  await draining;
  assert.deepEqual({ writes: state.patches, queued: queued().map(item => item.done) }, { writes: [], queued: [false] });
});

test('R19 a suspended refresh from PersonaFormAbility cannot republish forgotten Hub data after clearWidgetSnapshot', async () => {
  const { form } = await fixture(false);
  const readGate = state.getManyGate = { entered: Promise.withResolvers(), release: Promise.withResolvers() };
  form.onUpdateForm('1');
  await readGate.entered.promise;
  // Forget Hub / clear widgets while PersonaFormAbility's refresh read is suspended.
  const clearing = clearWidgetSnapshot({}, 'p');
  readGate.release.resolve();
  await clearing;
  await pause();
  const lastCards = parseWidgetCardsSnapshot(state.store.cards_snapshot);
  const lastDesktopTodos = JSON.parse(visible().todosJson || '[]');
  assert.equal(lastCards.profileId, '', 'storage must remain cleared');
  assert.deepEqual(lastCards.todos, [], 'cleared storage must not retain old todos');
  assert.deepEqual(lastDesktopTodos, [], 'desktop widget must end blank and never republish forgotten Hub data');
});

test('R19 a tap arriving while clearWidgetSnapshot is queued behind a blocked delivery cannot queue or republish forgotten Hub data', async () => {
  const { model, event } = await fixture(false);
  const tap = displayedTap(visible());
  // Block an earlier FormKit delivery inside `applying`.
  const gate = delayPublication();
  model.todos = [todo(false, 2)];
  const publishing = refreshWidgetFromModelNow({}, model);
  await gate.entered.promise;
  // Forget Hub `'p'` while the earlier delivery is blocked, then a stale tap arrives for `'p'`.
  const clearing = clearWidgetSnapshot({}, 'p');
  await event(tap());
  gate.release.resolve();
  await Promise.all([publishing, clearing]);
  await pause();
  const lastCards = parseWidgetCardsSnapshot(state.store.cards_snapshot);
  const lastDesktopTodos = JSON.parse(visible().todosJson || '[]');
  assert.equal(lastCards.profileId, '', 'persisted cards snapshot must remain blank');
  assert.deepEqual(lastCards.todos, [], 'persisted todos must remain empty');
  assert.deepEqual(lastDesktopTodos, [], 'last desktop publication must stay blank');
  assert.deepEqual(queued(), [], 'forgotten Hub tap must not remain queued');
});

test('R19 open -> done -> open while first PATCH is in flight rebases the second tap and ends open', async () => {
  const { model, event } = await fixture(false);
  state.remote = [todo(false, 1)];
  // Tap 1: open -> done (expected_version: 1)
  await event(displayedTap(visible())());
  assert.equal(done(visible()), true);
  // Start Drain 1 and pause PATCH 1 in flight.
  const patchGate = state.patchGate = { entered: Promise.withResolvers(), release: Promise.withResolvers() };
  const draining = drainPendingWidgetTodoToggles({}, model);
  await patchGate.entered.promise;
  // Tap 2 while PATCH 1 is in flight: done -> open!
  await event(displayedTap(visible())());
  assert.equal(done(visible()), false);
  // Release PATCH 1 (server bumps state_revision 1 -> 2, done: true).
  patchGate.release.resolve();
  await draining;
  await pause();
  // Tap 2 must remain queued and already rebased onto revision 2!
  assert.deepEqual(queued().map(q => ({ done: q.done, expectedVersion: q.expectedVersion })), [
    { done: false, expectedVersion: 2 }
  ], 'second tap must rebase onto newly committed server revision 2');
  // Next drain dispatches Tap 2 cleanly against revision 2 without a 409 conflict.
  await drainPendingWidgetTodoToggles({}, model);
  await pause();
  assert.deepEqual(state.patches.map(r => r.patch), [
    { done: true, expected_version: 1 },
    { done: false, expected_version: 2 }
  ], 'second tap must rebase onto server revision 2 instead of conflicting on 1');
  assert.equal(state.remote[0].data().done_at, '', 'server task must end open');
  assert.equal(state.remote[0].data().state_revision, 3);
  assert.equal(done(visible()), false, 'desktop widget must show task open');
  assert.equal(cached(), false, 'persisted snapshot must show task open');
  assert.deepEqual(queued(), [], 'pending queue must be empty after both transitions settle');
});

test('R19 cold-start open -> done -> open with empty model.todos rebases from PATCH ack and ends open at rev 3', async () => {
  const { model, event } = await fixture(false);
  state.remote = [todo(false, 1)];
  // Tap 1: open -> done (expected_version: 1)
  await event(displayedTap(visible())());
  // Simulate cold start before the todo list has loaded into model.todos.
  model.todos = [];
  const patchGate = state.patchGate = { entered: Promise.withResolvers(), release: Promise.withResolvers() };
  const draining = drainPendingWidgetTodoToggles({}, model);
  await patchGate.entered.promise;
  // Tap 2 while PATCH 1 is in flight: done -> open!
  await event(displayedTap(visible())());
  patchGate.release.resolve();
  await draining;
  await pause();
  assert.deepEqual(queued().map(q => ({ done: q.done, expectedVersion: q.expectedVersion })), [
    { done: false, expectedVersion: 2 }
  ], 'cold-start rebase must come from PATCH HTTP ack rev 2 even when model.todos is empty');
  await drainPendingWidgetTodoToggles({}, model);
  await pause();
  assert.deepEqual(state.patches.map(r => r.patch), [
    { done: true, expected_version: 1 },
    { done: false, expected_version: 2 }
  ]);
  assert.equal(state.remote[0].data().done_at, '', 'cold-start server task must end open');
  assert.equal(state.remote[0].data().state_revision, 3);
  assert.deepEqual(queued(), []);
});

test('R19 concurrent newer local model.todos rev 3 does not corrupt rebase away from PATCH ack rev 2', async () => {
  const { model, event } = await fixture(false);
  state.remote = [todo(false, 1)];
  await event(displayedTap(visible())());
  const patchGate = state.patchGate = { entered: Promise.withResolvers(), release: Promise.withResolvers() };
  const draining = drainPendingWidgetTodoToggles({}, model);
  await patchGate.entered.promise;
  // Newer local model.todos rev 3 arrives while PATCH 1 (which will ack rev 2) is still in flight.
  model.todos = [todo(true, 3)];
  await event(displayedTap(visible())());
  patchGate.release.resolve();
  await draining;
  await pause();
  assert.deepEqual(queued().map(q => ({ done: q.done, expectedVersion: q.expectedVersion })), [
    { done: false, expectedVersion: 2 }
  ], 'replacement tap must rebase strictly to PATCH ack rev 2, never mutable model.todos rev 3');
});

test('R19 clear(P) followed by tap(P) and ready Hub Q refresh wipes P before tap and leaves zero P toggles', async () => {
  const { model, form, event } = await fixture(false);
  const tapP = displayedTap(visible());
  // Block an active onUpdateForm delivery on the shared queue.
  const gate = delayPublication();
  form.onUpdateForm('1');
  await gate.entered.promise;
  // Clear Hub P, tap P's existing card, then switch to ready Hub Q and refresh before releasing delivery.
  const clearing = clearWidgetSnapshot({}, 'p');
  await event(tapP());
  model.profile = { id: 'q', manager: 'm' };
  model.profiles = [model.profile];
  model.todos = [ResourceRow.from({ id: 'Q1', manager: 'm', title: 'Hub Q task', state_revision: 1, done_at: '' }, 'todo')];
  const syncingQ = refreshWidgetFromModelNow({}, model);
  gate.release.resolve();
  await Promise.all([clearing, syncingQ]);
  await pause();
  const persisted = parseWidgetCardsSnapshot(state.store.cards_snapshot);
  assert.equal(persisted.profileId, 'q', 'Hub Q snapshot must be persisted');
  assert.deepEqual(queued(), [], 'forgotten Hub P tap must not be requeued into WAL after clear(P)');
  assert.deepEqual(JSON.parse(visible().todosJson || '[]').map(t => t.id), ['Q1']);
});

test('R19 cold refresh (model.ready=false) queued after clear(P) reads post-clear storage and never republishes P', async () => {
  const { model, form } = await fixture(false);
  // Block an active delivery on the shared queue.
  const gate = delayPublication();
  form.onUpdateForm('1');
  await gate.entered.promise;
  // Queue clear(P) then trigger a cold refresh while delivery is still blocked.
  const clearing = clearWidgetSnapshot({}, 'p');
  model.ready = false;
  const coldRefresh = refreshWidgetFromModelNow({}, model);
  gate.release.resolve();
  await Promise.all([clearing, coldRefresh]);
  await pause();
  const persisted = parseWidgetCardsSnapshot(state.store.cards_snapshot);
  assert.equal(persisted.profileId, '', 'persisted cards snapshot must remain cleared');
  assert.deepEqual(persisted.todos, [], 'persisted todos must stay empty');
  assert.deepEqual(JSON.parse(visible().todosJson || '[]'), [], 'cold refresh must not republish forgotten Hub P data');
});
