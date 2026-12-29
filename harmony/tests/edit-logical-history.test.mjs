import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { liveConversation, wire } from './support/live-conversation-host.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { ConversationFeedWindow } from '../entry/src/main/ets/core/ConversationFeedWindow.ts';

registerHooks({
  resolve(id, context, next) {
    if (id === 'edit:transport' || context.parentURL?.endsWith('/SessionRevision.ets') && id === '../platform/HubTransport')
      return { url: 'client-boundary:../platform/HubTransport', shortCircuit: true };
    if (context.parentURL?.endsWith('/SessionRevision.ets') && id.startsWith('.')) return resolveArkTSImport(id, context.parentURL);
    return next(id, context);
  }
});
const { SessionRevision } = await import('../entry/src/main/ets/models/SessionRevision.ets');
const { HttpFailure } = await import('edit:transport');
const flush = () => new Promise(resolve => setImmediate(resolve));
const original = { id: 'segment:seg2:u#0', seq: 43, role: 'user', kind: 'text',
  text: 'before', ts: '2026-12-01T12:20:40Z' };
const branch = { branch_id: 'previous', group_id: 'edited', kind: 'edit', anchor_item_id: '', item_count: 1 };
const replacement = 'message:edit-pending:' + original.id;

async function fixture(t, { wsFirst = false, uncertain = false, receipt = 'node-span', projected = 'logical:next' } = {}) {
  const { view, model } = liveConversation(t, 'conversation');
  const row = wire.ResourceRow.from({ id: 'chat', session_id: 'chat', machine_id: 'machine', manager: 'personal',
    status: 'idle', agent: 'claude', assistant: true, clear_floor_seq: 42,
    capabilities: { read: true, send: true, rewind: true, edit_in_place: true } }, 'conversation');
  model.selected = row;
  model.sessions = model.conversations = [row];
  model.connected = model.itemsAnchored = model.transcriptHistoryReady = true;
  model.canSend = () => true;
  model.features = ['client_ops'];
  const history = 'logical:initial';
  const requests = [];
  const window = new ConversationFeedWindow();
  const feed = { items: [], plans: {}, timeline: window.timeline, conversationId: 'chat', owner: 'personal' };
  view.host.feed = () => feed;
  view.prefetchReplyCatalogPrices = () => {};
  let revision, checks = 0;
  view.host.revisions = () => revision;
  function render(items = [], current = projected, branchRows = []) {
    model.publishTranscript(items, false, true, false, current);
    revision.updateItems(items, current, branchRows);
    view.syncTimeline();
    return view.lines.map(line => line.id);
  }
  model.loadChat = async () => { checks++; };
  const repo = { async call(path, method = 'GET', body = {}, op = '', admit) {
    if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
    requests.push({ path, method, body, op });
    if (path.endsWith('/rewind')) {
      if (wsFirst) render();
      if (uncertain) throw new HttpFailure(0, 'lost_rewind_response', true);
      return { history: receipt, restore: 'conversation', branch_id: branch.branch_id,
        branch_group_id: branch.group_id, input_cleared: true, first_message: true, prompt: 'before' };
    }
    if (path.endsWith('/messages')) throw new HttpFailure(409, 'not_available');
    if (path.startsWith('/api/v1/ops/')) return { id: requests[0].op, kind: 'rewind', state: 'pending' };
    throw new Error('unexpected local request');
  } };
  model.repository = repo;
  assert.ok(window.acceptPage({ clearFloorSeq: 42, clearFloorAt: '2026-12-01T12:20:00Z' },
    repo, model.target(), [], window.intent));
  async function open(items = [], current = projected) {
    revision?.hide();
    revision = new SessionRevision();
    revision.open(model, row, items, true, current);
    await flush();
  }
  await open([original], history);
  t.after(() => revision.hide());
  render([original], history);
  assert.equal(revision.beginEdit(original.id), true);
  revision.updateEditText('replacement text');
  assert.equal(await revision.submitEdit(), false);
  assert.equal(revision.editState, 'send_failed');
  return { model, view, window, open, render, requests, current: () => revision, checks: () => checks };
}

for (const wsFirst of [true, false]) {
  test('R39 logical history with an unbound node receipt keeps recovery controls outside the transcript, WS first ' + wsFirst, async t => {
    const f = await fixture(t, { wsFirst });
    assert.deepEqual(f.render(), []);
    assert.ok(f.view.editRecoveryVisible, 'check and cancel remain reachable');
    assert.equal(f.current().editText, 'replacement text');
    const count = f.requests.length;
    await f.view.retryInPlaceEditSend();
    assert.equal(f.checks(), 1);
    assert.equal(f.requests.length, count, 'an unconfirmed projection can only refresh');
    await f.open();
    assert.deepEqual(f.render(), []);
    assert.ok(f.view.editRecoveryVisible);
    f.current().cancelEdit();
    f.render();
    assert.equal(f.view.editRecoveryVisible, false);
  });
}

test('R39 a matching tail branch and group can rebind an acknowledged node receipt, even after reopen', async t => {
  const f = await fixture(t);
  await f.open();
  assert.deepEqual(f.render([], 'logical:next', [branch]), [replacement]);
  assert.ok(!f.view.editRecoveryVisible);
  const calls = f.requests.length;
  assert.equal(await f.current().retryEditSend(), false, 'the simulated backend refuses the send');
  assert.equal(f.requests.length, calls + 1);
  assert.equal(f.requests.at(-1).body.edit_group_id, branch.group_id);
  assert.equal(f.requests.filter(r => r.path.endsWith('/rewind')).length, 1);
  assert.equal(f.requests.at(-1).op, f.requests[1].op, 'reuse the original replacement key');
});

test('R39 a missing rewind receipt remains checkable after the logical transcript advances', async t => {
  const f = await fixture(t, { uncertain: true });
  await f.open();
  assert.deepEqual(f.render(), []);
  assert.ok(f.view.editRecoveryVisible && f.current().editCheckNeeded);
  await f.view.retryInPlaceEditSend();
  assert.equal(f.requests.at(-1).method, 'GET');
  assert.equal(f.requests.filter(r => r.method === 'POST').length, 1);
  assert.equal(f.current().editText, 'replacement text');
});

test('R39 a later clear and a new user turn cannot carry a failed edit or borrow its ordinal', async t => {
  const f = await fixture(t);
  f.render();
  assert.ok(f.window.acceptPage({ clearFloorSeq: 44, clearFloorAt: '2026-12-01T12:21:00Z' },
    f.model.repository, f.model.target(), [], f.window.intent));
  const other = { ...original, id: 'segment:new:other', seq: 45, ts: '2026-12-01T12:22:00Z' };
  assert.deepEqual(f.render([other], 'logical:other'), ['message:' + other.id]);
  const count = f.requests.length;
  await f.view.retryInPlaceEditSend();
  assert.equal(f.requests.length, count);
});

test('R39 neither a matching group alone nor a matching branch alone authorizes retry', async t => {
  const f = await fixture(t);
  const count = f.requests.length;
  for (const wrong of [{ ...branch, group_id: 'other' }, { ...branch, branch_id: 'newer' }]) {
    assert.deepEqual(f.render([], 'logical:next', [wrong]), []);
    assert.equal(await f.current().retryEditSend(), false);
    assert.equal(f.requests.length, count);
  }
});

test('R39 a valid same-history retry remains on its own bubble without duplicate dock controls', async t => {
  const f = await fixture(t, { receipt: 'logical:next' });
  assert.deepEqual(f.render(), [replacement]);
  assert.ok(!f.view.editRecoveryVisible);
});

// Hold the actual callbacks, including their original owner and presentation mode.
// Native hosts can deliver a queued tap after the list row has been recycled.
async function control(f, id) {
  const { readFileSync } = await import('node:fs');
  const { stripTypeScriptTypes } = await import('node:module');
  const source = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
  const end = source.indexOf(".id('chat.inline_edit." + id + "')");
  const raw = source.slice(source.lastIndexOf('.onClick(', end) + 9, end).trim();
  const body = stripTypeScriptTypes('const callback = ' + raw.slice(0, -1) + ';');
  const host = { messages: f.view, get revisions() { return f.current(); } };
  return Function('Haptics', 'editor', 'intent', body + '\nreturn callback;').call(
    host, { tap() {} }, f.current(), f.view.editControlKey?.());
}

test('R39 delayed cancellation cannot discard the recovery state of a newly mounted editor', async t => {
  const f = await fixture(t, { receipt: 'logical:next' });
  f.render();
  const cancel = await control(f, 'send_failed.cancel');
  await f.open();
  f.render();
  cancel();
  assert.equal(f.current().editState, 'send_failed');
  (await control(f, 'send_failed.cancel'))();
  assert.equal(f.current().editState, 'idle');
});

test('R39 a previously queued retry tap cannot send after a new editor opens on the same target', async t => {
  const f = await fixture(t, { receipt: 'logical:next' });
  f.render();
  const retry = await control(f, 'retry_send');
  await f.open();
  f.render();
  const count = f.requests.length;
  retry();
  await flush();
  assert.equal(f.requests.length, count);
  assert.equal(f.current().editState, 'send_failed');
  (await control(f, 'retry_send'))();
  await flush();
  assert.equal(f.requests.length, count + 1);
});

test('R39 clearing the branch removes projection proof and cannot re-enable an older recovery action', async t => {
  const f = await fixture(t);
  f.render([], 'logical:next', [branch]);
  const retry = await control(f, 'retry_send');
  f.render([], 'logical:another');
  const count = f.requests.length;
  retry();
  await flush();
  assert.equal(f.requests.length, count);
  assert.ok(f.view.editRecoveryVisible);
  assert.equal(f.checks(), 0);
  (await control(f, 'retry_send'))();
  await flush();
  assert.equal(f.checks(), 1);
  assert.equal(f.requests.length, count);
});
