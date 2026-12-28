import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { liveConversation, wire } from './support/live-conversation-host.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { ConversationFeedWindow } from '../entry/src/main/ets/core/ConversationFeedWindow.ts';
import { startCore } from './core-host/host.mjs';
import { createHostReplayTracker, createHostReplayContinuityFactory } from './core-host/continuity-client.mjs';

registerHooks({
  resolve(id, context, next) {
    if (id === 'tail:transport' || (context.parentURL?.endsWith('/SessionRevision.ets') && id === '../platform/HubTransport'))
      return { url: 'client-boundary:../platform/HubTransport', shortCircuit: true };
    if (id === '../platform/LocalStore') return { url: 'data:text/javascript,export class LocalStore {}', shortCircuit: true };
    if (id === './InteractionHistory') return { url: 'data:text/javascript,export function decisionSourceItem() {}', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && id.startsWith('.')) return resolveArkTSImport(id, context.parentURL);
    return next(id, context);
  }
});
const { SessionRevision } = await import('../entry/src/main/ets/models/SessionRevision.ets');
const { TranscriptModel } = await import('../entry/src/main/ets/models/TranscriptModel.ets');
const { HttpFailure } = await import('tail:transport');
const tick = () => new Promise(resolve => setImmediate(resolve));
const turn = (id, seq, role = 'user') => ({ id: 'segment:seg2:' + id + '#0', seq, role, kind: 'text', text: id,
  ts: '2026-12-01T12:20:' + seq + 'Z' });
const prefix = [turn('u0', 43), turn('a0', 44, 'assistant')];
const original = turn('u1', 45);
const issued = 'logical:initial', replaced = 'logical:rewound';
const branch = { branch_id: 'previous', group_id: 'edit-group', anchor_item_id: prefix[1].id,
  source: 'hub', kind: 'edit', item_count: 2 };

async function fixture(t, { rust = false, physical = true } = {}) {
  const { view, model } = liveConversation(t, 'conversation');
  const row = wire.ResourceRow.from({ id: 'chat', session_id: 'chat', machine_id: 'machine', manager: 'personal',
    status: 'idle', agent: 'claude', assistant: true, clear_floor_seq: 42,
    capabilities: { read: true, send: true, rewind: true, edit_in_place: true } }, 'conversation');
  model.selected = row;
  model.sessions = model.conversations = [row];
  model.connected = model.itemsAnchored = model.transcriptHistoryReady = true;
  model.decisionReadyTarget = model.target();
  model.viewerRole = 'full';
  const sent = [], window = new ConversationFeedWindow(), tracker = createHostReplayTracker();
  const feed = { items: [], plans: {}, timeline: window.timeline, conversationId: 'chat', owner: 'personal' };
  view.host.feed = () => feed;
  view.prefetchReplyCatalogPrices = () => {};
  const edit = new SessionRevision();
  view.host.revisions = () => edit;
  const sync = () => { view.syncRevision(); view.syncTimeline(); };
  let latest = { history: issued, from_seq: 42, to_seq: 46, clear_floor_seq: 42, has_more: false,
    items: [...prefix, original, turn('a1', 46, 'assistant')] };
  let render = true, beforeDispatch;
  const repo = { transport: { send() {} }, async call(path, method = 'GET', body = {}, op, admit) {
    if (path.endsWith('/messages') && beforeDispatch) await beforeDispatch();
    if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
    if (path.includes('/items?')) return latest;
    if (path.endsWith('/rewind')) {
      latest = { ...latest, history: replaced, items: prefix, to_seq: 44 };
      await transcript.latest();
      return { history: physical ? 'physical.r1' : replaced, restore: 'conversation', branch_id: branch.branch_id,
        branch_group_id: branch.group_id, input_cleared: true, first_message: false, prompt: 'u1' };
    }
    if (!path.endsWith('/messages')) throw new Error('unexpected local route');
    sent.push({ op, body });
    throw new HttpFailure(409, 'not_available');
  } };
  model.repository = repo;
  window.acceptPage({ clearFloorSeq: 42, clearFloorAt: '2026-12-01T12:20:00Z' },
    repo, model.target(), [], window.intent);
  t.after(async () => {
    edit.hide();
    try {
      await transcript.close();
      await tracker.whenSettled();
      if (core) await core.end();
      assert.equal(tracker.liveHandles.size, 0);
    } finally { core?.kill(); model.transcript = undefined; }
  });
  const core = rust ? startCore() : undefined;
  const transcript = new TranscriptModel(row, repo, model.local, model.target(), (items, more, ready) => {
    model.hasMoreMessages = more;
    model.transcriptHistoryReady = ready;
    model.publishTranscript(items, false, !more, true);
    if (render && edit.isCurrent()) sync();
  }, e => { throw e; }, undefined, undefined, false, {
    continuityCoreFactory: core ? createHostReplayContinuityFactory(core, tracker) : null, autoRetry: false
  });
  model.transcript = transcript;
  model.loadChat = async () => { await transcript.latest(); };
  await transcript.open();
  assert.equal(transcript.driver.usesRustCore, rust);
  sync();
  await tick();
  assert.equal(edit.beginEdit(original.id), true);
  edit.updateEditText('replacement text');
  assert.equal(await edit.submitEdit(), false);
  latest = { ...latest, tail_branches: [branch] };
  await transcript.latest();
  sync();
  assert.equal(edit.ownsReplacement(model.target(), replaced), true, 'initial tail must be a positive control');
  assert.equal(model.canSend(), true);
  async function push(items, update = true) {
    render = update;
    for (const item of items) {
      latest = { ...latest, items: latest.items.concat(item), to_seq: item.seq };
      delete latest.tail_branches;
      transcript.receive({ type: 'items', machine_id: 'machine', session_id: 'chat', history: replaced,
        clear_floor_seq: 42, from_seq: item.seq - 1, to_seq: item.seq, items: [item] });
      await transcript.receiveChain;
      await tracker.whenSettled();
      await tick();
    }
    if (render) sync();
  }
  return { edit, view, model, sent, push, transcript, sync, atDispatch(fn) { beforeDispatch = fn; } };
}
const next = [turn('different', 45), turn('response', 46, 'assistant')];

for (const rust of [false, true]) {
  const engine = rust ? 'Rust' : 'TS';
  test('R40 ' + engine + ' same-history WS user input invalidates an old edit tail before rendering', async t => {
    const f = await fixture(t, { rust });
    const lease = f.view.editControlKey();
    await f.push(next);
    assert.deepEqual(f.transcript.tailBranches(), []);
    assert.equal(f.edit.ownsReplacement(f.model.target(), replaced), false);
    assert.ok(!f.view.lines.some(line => line.message?.id.startsWith('edit-pending:')));
    assert.ok(f.view.editRecoveryVisible);
    assert.equal(f.view.acceptsEditControl(f.edit, lease), false);
    await f.view.retryInPlaceEditSend();
    assert.equal(f.sent.length, 0);
  });

  test('R40 ' + engine + ' a fresh tap on a displaced replacement cannot POST', async t => {
    const f = await fixture(t, { rust });
    await f.push(next);
    await f.edit.retryEditSend();
    assert.equal(f.sent.length, 0);
  });

  test('R40 ' + engine + ' a queued tap during the model to UI handoff is stale', async t => {
    const f = await fixture(t, { rust });
    const lease = f.view.editControlKey();
    await f.push(next, false);
    assert.equal(f.view.acceptsEditControl(f.edit, lease), false);
    await f.edit.retryEditSend();
    assert.equal(f.sent.length, 0);
    f.sync();
    assert.ok(f.view.editRecoveryVisible);
  });

  test('R40 ' + engine + ' the last admission check covers a push between retry and transport', async t => {
    const f = await fixture(t, { rust });
    f.atDispatch(() => f.push(next, false));
    await f.edit.retryEditSend();
    assert.equal(f.sent.length, 0);
  });
}

test('R40 a matching history string does not authorize resending into a later user turn', async t => {
  const f = await fixture(t, { physical: false });
  const count = f.sent.length;
  await f.push(next);
  assert.equal(f.edit.ownsReplacement(f.model.target(), replaced), false);
  await f.edit.retryEditSend();
  assert.equal(f.sent.length, count);
});

test('R40 a tool result and assistant progress keep the original edit tail live', async t => {
  const f = await fixture(t);
  await f.push([{ ...turn('result', 45), kind: 'tool_result', tool_use_id: 'work' }, turn('answer', 46, 'assistant')]);
  assert.equal(f.edit.ownsReplacement(f.model.target(), replaced), true);
  await f.edit.retryEditSend();
  assert.equal(f.sent.length, 1);
  assert.equal(f.sent[0].body.edit_group_id, branch.group_id);
});

test('R40 a missing anchor or a newer prompt defeats even an explicitly replayed tail summary', async t => {
  const f = await fixture(t);
  f.edit.updateItems(prefix, replaced, [{ ...branch, anchor_item_id: 'not-loaded' }]);
  assert.equal(f.edit.ownsReplacement(f.model.target(), replaced), false);
  f.edit.updateItems([...prefix, ...next], replaced, [branch]);
  assert.equal(f.edit.ownsReplacement(f.model.target(), replaced), false);
  await f.edit.retryEditSend();
  assert.equal(f.sent.length, 0);
});

test('R40 injected, queued, attributed and wake text are not owner turns in the Hub contract', async t => {
  const f = await fixture(t);
  const extra = [{ injected: {} }, { queued: true }, { from: 'helper' }, { wake: true }, { task: {} }, { source: {} }];
  f.edit.updateItems(prefix.concat(extra.map((fields, i) => ({ ...turn('meta' + i, i + 45), ...fields }))),
    replaced, [branch]);
  assert.equal(f.edit.ownsReplacement(f.model.target(), replaced), true);
});
