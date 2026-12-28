import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { liveConversation, wire } from './support/live-conversation-host.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { ConversationFeedWindow } from '../entry/src/main/ets/core/ConversationFeedWindow.ts';

registerHooks({
  resolve(id, context, next) {
    if (context.parentURL?.endsWith('/SessionRevision.ets')) {
      if (id === '../platform/HubTransport') return { url: 'client-boundary:' + id, shortCircuit: true };
      if (id.startsWith('.')) return resolveArkTSImport(id, context.parentURL);
    }
    return next(id, context);
  }
});
const { SessionRevision } = await import('../entry/src/main/ets/models/SessionRevision.ets');

const floor = { clearFloorSeq: 42, clearFloorAt: '2026-12-01T12:20:00Z' };
const turn = { id: 'u1', role: 'user', kind: 'text', text: 'before', seq: 43, ts: '2026-12-01T12:20:40Z' };

function fixture(t) {
  const { view, model } = liveConversation(t, 'conversation');
  const repo = { async call() { throw new Error('unexpected network'); } };
  model.repository = repo;
  model.connected = model.itemsAnchored = model.transcriptHistoryReady = true;
  const window = new ConversationFeedWindow();
  assert.ok(window.acceptPage(floor, repo, model.target(), [], window.intent));
  const feed = { items: [], plans: {}, timeline: window.timeline, conversationId: 'chat', owner: 'personal' };
  view.host.feed = () => feed;
  view.prefetchReplyCatalogPrices = () => {};
  const revisions = new SessionRevision();
  view.host.revisions = () => revisions;
  model.captureView = undefined;
  revisions.open(model, model.selected, [turn], true, 'initial', []);
  t.after(() => revisions.hide());
  function render(items, history, extra = []) {
    model.publishTranscript(items, false, true, false, history);
    revisions.updateItems(items, history);
    model.messages = model.messages.concat(extra);
    view.syncTimeline();
    return view.lines.map(line => line.id);
  }
  function bubble(held, at = turn.ts, target = model.target()) {
    const row = new wire.ChatMessage((held ? 'held:' : 'local:') + 'op', 'user', 'text');
    if (held) row.held = { id: 'op', text: 'text' };
    else row.localOperation = 'op';
    row.at = Date.parse(at);
    row.ownerTarget = target;
    return row;
  }
  return { render, revisions, bubble, model };
}

test('R34 first post-clear edit preserves its retry bubble after an acknowledged rewind emptied the transcript', t => {
  const { render, revisions, model } = fixture(t);
  assert.deepEqual(render([turn], 'initial'), ['message:u1']);
  revisions.showPendingEdit({ phase: 'ready', history: 'rewound', target: model.target(), itemId: 'u1',
    text: 'retry', images: false }, 'offline', false);
  assert.deepEqual(render([], 'rewound'), ['message:edit-pending:u1']);
  assert.equal(revisions.editState, 'send_failed');
  assert.deepEqual(render([], 'newer-clear'), [], 'an old receipt cannot create a new branch bubble');
});

test('R34 a held message replacing the local echo remains visible above an independent transcript floor', t => {
  const { render, bubble } = fixture(t);
  assert.deepEqual(render([], 'initial', [bubble(false)]), ['message:local:op']);
  assert.deepEqual(render([], 'initial', [bubble(true)]), ['message:held:op']);
});

test('R34 an older held row is not made current by an unrelated new user message', t => {
  const { render, bubble } = fixture(t);
  assert.deepEqual(render([turn], 'initial', [bubble(true, '2026-12-01T12:19:09Z')]), ['message:u1']);
});

test('R34 a held row from another target cannot inherit the selected history', t => {
  const { render, bubble } = fixture(t);
  assert.deepEqual(render([turn], 'initial', [bubble(true, turn.ts, 'other')]), ['message:u1']);
});

test('R34 a raw retired row cannot evade the floor through its display identifier', t => {
  const { render } = fixture(t);
  assert.deepEqual(render([{ ...turn, id: 'edit-pending:u1', seq: 3 }], 'initial'), []);
});
