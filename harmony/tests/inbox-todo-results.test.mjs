import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { inboxResultHost, inboxItem } from './support/inbox-result-host.mjs';
import { waitForRequest } from './support/test-resources.mjs';
import { canMergeCount } from '../entry/src/main/ets/core/InboxActions.ts';
import { formatCount } from '../entry/src/main/ets/core/LocalePluralize.ts';

const source = readFileSync(new URL('../entry/src/main/ets/components/InboxWorkspacePage.ets', import.meta.url), 'utf8');
const methods = source.slice(source.indexOf('  private openTodoDueFor('), source.indexOf('  private resolvedClearTier('));
const pageClass = stripTypeScriptTypes('class Page {\n' + methods + '\n}');
const copy = JSON.parse(readFileSync(new URL('../entry/src/main/resources/base/element/files_worktree_kb_inbox.json',
  import.meta.url), 'utf8')).string;
const tr = key => copy.find(item => item.name === key)?.value || key;
const todoPath = '/api/v1/inbox/todo';
const made = id => ({ item: { id }, todo: { id: 'todo-' + id } });
const undoItem = id => ({ id, todo_id: 'todo-' + id });
const changed = id => ({ ...inboxItem(id), done_at: '2026-11-14T12:00:00Z', done_by: 'todo' });
const receipt = ids => ({ todos: ids.map(made), changed: ids.map(changed), undo: { items: ids.map(undoItem) } });
const skip = id => ({ id, reason: 'changed' });

async function fixture(t, ids, post) {
  const rows = ids.map(id => inboxItem(id)), signals = [], notices = [], info = [];
  const host = await inboxResultHost(t, rows, call => call.method === 'POST' ? post(call) : undefined);
  const workspace = await host.open();
  workspace.toggleSelecting();
  workspace.selectAllIds(ids);
  const Page = Function('Haptics','toastCenter','tr','formatCount','canMergeCount',pageClass + '\nreturn Page;')(
    { tap() {}, success() { signals.push('success'); } },
    { success(text, label, undo) { notices.push({ text, label, undo }); }, info(text) { info.push(text); } },
    tr, formatCount, canMergeCount
  );
  const page = Object.assign(new Page(), { model: host.client, workspace, active: true, visible: true,
    todoDueOpen: false, todoDueTargets: [] });
  return {
    ...host, workspace, page, rows, signals, notices, info,
    prepare() { page.openTodoDueFor(workspace.selectedItemTargets()); },
    confirm() { return page.confirmTodoDue('none', new Date()); }
  };
}

for (const outcome of ['skipped', 'failed', 'unchanged', 'empty']) {
  test('R10 conversion with no committed to-do preserves the pick and reports ' + outcome, async t => {
    const reply = { changed: [], todos: [] };
    if (outcome !== 'empty') reply[outcome] = outcome === 'skipped' ? [skip('A')] : ['A'];
    const f = await fixture(t, ['A'], () => reply);
    f.prepare();
    f.rows[0] = inboxItem('A', 'v2');
    await f.workspace.refresh();
    await f.confirm();
    assert.equal(f.posts()[0].body.items[0].version, 'v1');
    assert.deepEqual(f.notices, [], 'a rolled back to-do must never be counted as created');
    assert.deepEqual(f.signals, []);
    assert.deepEqual(f.workspace.selectedIds, ['A']);
    assert.equal(f.workspace.selectedItemTargets()[0].version, 'v1');
    assert.equal(f.workspace.error, outcome === 'empty' ? 'inbox_todo_unconfirmed' : 'inbox_todo_' + outcome);
  });
}

test('R10 partial conversion counts only confirmed item and to-do pairs and preserves other picks', async t => {
  const f = await fixture(t, ['A','B','C','D'], () => ({
    ...receipt(['B']), skipped: [skip('A')], failed: ['C'], unchanged: ['D']
  }));
  f.prepare();
  await f.confirm();
  assert.deepEqual(f.workspace.selectedIds, ['A','C','D']);
  assert.equal(f.workspace.error, 'inbox_todo_failed');
  assert.equal(f.notices[0].text, 'Added 1 to To-Dos');
  assert.deepEqual(f.workspace.lastTodoUndoItems, [undoItem('B')]);
  assert.equal(f.page.todoDueOpen, false);
});

test('R10 late creation retires the submitted pick but never a newer selection of the same row', async t => {
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  const f = await fixture(t, ['A','B'], () => { entered.resolve(); return gate.promise; });
  f.prepare();
  const converting = f.confirm();
  await waitForRequest(entered.promise, converting);
  f.workspace.toggleSelectedId('A');
  f.rows[0] = inboxItem('A','v2');
  await f.workspace.refresh();
  f.workspace.toggleSelectedId('A');
  gate.resolve(receipt(['A','B']));
  await converting;
  assert.deepEqual(f.workspace.selectedIds, ['A']);
  assert.equal(f.workspace.selectedItemTargets()[0].version, 'v2');
});

test('R10 single-row conversion cannot consume unrelated picks or close a newer date sheet', async t => {
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  const f = await fixture(t, ['A','B'], () => { entered.resolve(); return gate.promise; });
  f.workspace.toggleSelectedId('A');
  f.page.openTodoDueFor([f.workspace.itemTargetFor(f.workspace.items[0])]);
  const converting = f.confirm();
  await waitForRequest(entered.promise, converting);
  f.page.openTodoDueFor([f.workspace.itemTargetFor(f.workspace.items[1])]);
  gate.resolve(receipt(['A']));
  await converting;
  assert.equal(f.page.todoDueOpen, true);
  assert.deepEqual(f.workspace.selectedIds, ['B']);
});

test('R10 confirmation after a manager change never retargets a to-do request', async t => {
  const f = await fixture(t, ['A'], () => receipt(['A']));
  f.prepare();
  f.client.generation++;
  f.client.profile.manager = 'other';
  await f.confirm();
  assert.equal(f.posts().length, 0);
});

test('R10 Undo uses only confirmed pairs and never follows a new manager', async t => {
  const f = await fixture(t, ['A'], () => ({
    ...receipt(['A']), undo: { items: [undoItem('A'), undoItem('unrelated')] }
  }));
  f.prepare();
  await f.confirm();
  assert.deepEqual(f.workspace.lastTodoUndoItems, [undoItem('A')]);
  f.client.generation++;
  f.client.profile.manager = 'other';
  f.notices[0].undo();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(f.posts().length, 1);
});

test('R10 failed Undo retains only unsettled pairs without reporting full removal', async t => {
  const f = await fixture(t, ['A','B'], call => call.route === todoPath ? receipt(['A','B']) :
    { changed: [inboxItem('A')], failed: ['B'] });
  f.prepare();
  await f.confirm();
  assert.equal(await f.workspace.undoTodos(), false);
  assert.deepEqual(f.workspace.lastTodoUndoItems, [undoItem('B')]);
  assert.equal(f.workspace.error, 'failed');
});

test('R10 merge excludes skipped members from the count and retains those picks', async t => {
  const f = await fixture(t, ['A','B','C'], () => ({
    item: { id: 'new' }, members: ['B','C'], skipped: [skip('A')], undo: { id: 'new' }
  }));
  await f.page.mergeSelected();
  assert.deepEqual(f.workspace.selectedIds, ['A']);
  assert.equal(f.notices[0].text, 'Merged 2 items');
  assert.equal(f.workspace.error, 'request_updated');
});

test('R10 merge keeps newly picked instances and counts the surviving item once', async t => {
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  const f = await fixture(t, ['A','B','C'], () => { entered.resolve(); return gate.promise; });
  const merging = f.page.mergeSelected();
  await waitForRequest(entered.promise, merging);
  f.workspace.toggleSelectedId('C');
  f.workspace.toggleSelectedId('C');
  gate.resolve({ item: { id: 'A' }, members: ['B','C'], undo: { id: 'A' } });
  await merging;
  assert.deepEqual(f.workspace.selectedIds, ['C']);
  assert.equal(f.notices[0].text, 'Merged 3 items');
});

test('R10 shared keyboard and row-menu command does not vibrate success for a skipped version', async t => {
  const f = await fixture(t, ['A'], () => ({ changed: [], skipped: [skip('A')] }));
  await f.page.runDoneBatchForRow(f.workspace.items[0]);
  assert.deepEqual(f.signals, []);
  assert.equal(f.workspace.error, 'request_updated');
});

test('R10 merge Undo must confirm the surviving ID before reporting restoration', async t => {
  const f = await fixture(t, ['A','B'], call => call.route.endsWith('/merge') ?
    { item: { id: 'A' }, members: ['B'], undo: { id: 'A' } } : { changed: [inboxItem('other')] });
  await f.page.mergeSelected();
  assert.equal(await f.workspace.undoMerge('A'), false);
  assert.equal(f.workspace.lastMergeUndoId, 'A');
  assert.equal(f.workspace.error, 'request_updated');
});

test('P1 foreign-manager row To-do action never targets the local manager when IDs and versions coincide', async t => {
  const f = await fixture(t, ['same'], () => ({ todos: [{ id: 'todo-1', source_item_id: 'same' }] }));
  const localRow = f.workspace.items[0];
  const foreignRow = localRow.copy();
  foreignRow.manager = 'other';

  // Exact repro: foreign row shares id='same' and version with local row.
  const target = f.workspace.itemTargetFor(foreignRow);
  assert.equal(target.id, '');
  f.page.openTodoDueFor([target]);
  assert.equal(f.page.todoDueOpen, false);
  assert.equal(f.workspace.error, 'request_updated');
  assert.equal(f.posts().length, 0);

  // Direct addTodos also refuses the empty/foreign target with zero HTTP dispatch.
  assert.equal(await f.workspace.addTodos([target], 'today'), null);
  assert.equal(f.posts().length, 0);

  // Local row with the same ID still opens and dispatches cleanly.
  f.workspace.error = '';
  const localTarget = f.workspace.itemTargetFor(localRow);
  assert.equal(localTarget.id, 'same');
  f.page.openTodoDueFor([localTarget]);
  assert.equal(f.page.todoDueOpen, true);
});
