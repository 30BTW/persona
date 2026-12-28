import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { liveConversation, wire } from './support/live-conversation-host.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { conversationFeedWindow, ConversationFeedWindow, FeedPageOrder } from '../entry/src/main/ets/core/ConversationFeedWindow.ts';
import { parseFeedTimeMs, publishConversationClear } from '../entry/src/main/ets/core/ConversationClear.ts';
import { timelineFeedCard } from '../entry/src/main/ets/core/TimelineCoordinates.ts';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  }
});
const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');

// Only the HTTP response and WS delivery order are controlled. The wire carries transcript
// clear_floor_seq and clear_floor_at, never the manager's private feed clear epoch or feed cutoff.
const boundary = { clear_floor_seq: 100, clear_floor_at: '2026-11-11T10:00:01.000000500Z' };
const later = { clear_floor_seq: 120, clear_floor_at: '2026-11-11T10:05:00Z' };
const card = (id, epoch, seq, at = '2026-11-11T10:00:00.000000001Z') => ({
  id, kind: 'notice', at, conversation: 'chat', manager: 'personal', body: { text: id },
  causal_epoch: epoch, causal_seq: seq
});
const loaded = card('loaded', 5, 50, '2026-11-11T10:01:59Z');
const live = card('live', 6, 51);
const user = { id: 'u1', role: 'user', kind: 'text', text: 'first', seq: 1, ts: '2026-11-11T09:59:00Z' };
const answer = { ...user, id: 'a1', role: 'assistant', seq: 2, text: 'answer' };
const next = { ...user, id: 'u2', seq: 3, text: 'second' };
const newUser = { ...user, id: 'u3', seq: 102, text: 'new' };
const receipt = { ...loaded, after_item_id: next.id, turn_id: 'turn2' };
const page = (items, fields = {}) => ({ items, plans: {}, task_cards: [], views: {}, view_actions: {},
  view_blocks: [], next_cursor: '', ...fields });

async function open(t, initial = [loaded], tail = false) {
  const { view, model } = liveConversation(t, 'conversation');
  const feed = new AssistantFeedModel();
  view.host.feed = () => feed;
  view.prefetchReplyCatalogPrices = () => {}; // Catalog pricing uses a separate native service.
  t.after(() => feed.close());
  const requests = [];
  let response = page(initial, tail ? { pending_items: [], pending_cursor: '', older_cursor: '' } : {});
  model.connected = true;
  model.repository = {
    async call(path) {
      if (!path.includes('/feed')) return {};
      requests.push(path);
      if (response instanceof Error) throw response;
      return response;
    }
  };
  if (tail) {
    model.managers = [{ id: 'personal', feed_tail: true }];
    model.mainId = 'chat';
  }
  model.itemsAnchored = model.transcriptHistoryReady = true;
  await feed.open(model, model.selected);
  assert.equal(feed.hasLoaded, true);
  const ids = () => feed.items.map(row => row.id).sort();
  const clear = (fields = boundary) => publishConversationClear(model.repository, model.target(), fields);
  const push = item => {
    const raw = JSON.stringify({ type: 'assistant_feed', conversation: 'chat', manager: 'personal', item });
    for (const listener of model.eventListeners) listener(raw, 'assistant_feed');
  };
  const refresh = async result => { response = result; await feed.refresh(); };
  function render(items, history = 'first') {
    model.publishTranscript(items, false, true, false, history);
    view.syncTimeline();
    return view.lines.map(row => row.card?.id ?? row.message?.itemId).filter(Boolean);
  }
  return { model, feed, requests, ids, clear, push, refresh, render };
}

test('R05 a loaded pre-clear epoch never revives through skewed WS replay on an empty head', async t => {
  const f = await open(t);
  f.clear();
  await f.refresh(page([], boundary));
  f.push(loaded);
  assert.deepEqual(f.ids(), []);
});

test('R05 a live card ahead of the transcript clear survives an unavailable feed read and reprojects once', async t => {
  const f = await open(t);
  assert.deepEqual(f.render([user]), ['u1', 'loaded']);
  f.push(live);
  assert.deepEqual(f.render([user]), ['u1', 'live', 'loaded']);
  f.clear();
  await f.refresh(new Error('offline'));
  assert.deepEqual(f.ids(), ['live']);
  assert.deepEqual(f.render([newUser], 'cleared'), ['u3', 'live']);
  await f.refresh(page([live], boundary));
  f.push(loaded);
  assert.deepEqual(f.ids(), ['live']);
});

test('R05 an early WS card outside the returned 40-row head survives with its older cursor', async t => {
  const f = await open(t, [loaded], true);
  f.push(live);
  assert.deepEqual(f.ids(), ['live', 'loaded']);
  f.clear();
  const head = Array.from({ length: 40 }, (_, i) => card('item-' + i, 6, 52 + i, '2026-11-11T10:02:00Z'));
  await f.refresh(page(head, { ...boundary, pending_items: [], pending_cursor: '', older_cursor: 'older-page' }));
  assert.ok(f.requests.some(path => path.includes('tail=40')));
  assert.equal(f.feed.nextCursor, 'older-page');
  assert.ok(!f.ids().includes('loaded'));
  assert.equal(f.ids().length, 41);
  assert.ok(f.ids().includes('live'));
});

test('R05 HTTP confirmation promotes a raced WS row to loaded evidence for the next clear', async t => {
  const f = await open(t);
  f.push(live);
  await f.refresh(page([live]));
  f.clear();
  assert.deepEqual(f.ids(), []);
});

test('R05 an in-place live edit of a loaded identity is not a newly arrived card', async t => {
  const f = await open(t);
  f.push({ ...loaded, body: { text: 'edited' } });
  f.clear();
  assert.deepEqual(f.ids(), []);
});

test('R05 an unconfirmed cold generation, a skipped generation and a reused feed sequence stay hidden', async t => {
  const cold = await open(t, []);
  cold.push(live);
  cold.clear();
  assert.deepEqual(cold.ids(), []);
  const f = await open(t);
  f.push(card('same-epoch', 5, 52));
  f.push(card('unknown-generation', 9, 81));
  f.push(card('reused-seq', 6, 50));
  f.clear();
  assert.deepEqual(f.ids(), []);
});

test('R05 a live-only card never survives two clears and a same-ID stale replay cannot overwrite the replacement', async t => {
  const f = await open(t);
  f.push(live);
  f.clear();
  f.clear(later);
  assert.deepEqual(f.ids(), []);
  const replacement = card(live.id, 7, 52);
  await f.refresh(page([replacement], later));
  f.push(live);
  assert.deepEqual(f.feed.items, [replacement]);
});

test('R05 mixed loaded generations remain valid until the next clear advances past both', async t => {
  const f = await open(t);
  const rewound = card('replacement', 7, 52);
  f.clear();
  await f.refresh(page([rewound, live], boundary));
  assert.deepEqual(f.ids(), ['live', 'replacement']);
  f.clear(later);
  await f.refresh(page([card('new', 8, 53)], later));
  for (const stale of [loaded, live, rewound]) f.push(stale);
  assert.deepEqual(f.ids(), ['new']);
});

test('R05 authoritative rewind to an empty transcript rejects late delivery of a removed card', async t => {
  const f = await open(t, [receipt]);
  assert.deepEqual(f.render([user, answer, next]), ['u1', 'a1', 'u2', 'loaded']);
  await f.feed.open(f.model, f.model.selected, false);
  assert.deepEqual(f.render([], 'revision'), []);
  assert.equal(f.model.transcriptHistory(), 'revision');
  assert.equal(f.model.hasMoreMessages, false);
  f.push(receipt);
  assert.deepEqual(f.render([], 'revision'), []);
});

test('R05 a mixed prefix and tail trim cannot retire an anchor on a non-tail rewrite', async t => {
  const f = await open(t, [receipt]);
  f.render([user, answer, next]);
  f.model.hasMoreMessages = true;
  assert.deepEqual(f.render([answer], 'revision'), ['a1']);
  f.model.hasMoreMessages = false;
  assert.deepEqual(f.render([user, answer, next], 'revision'), ['u1', 'a1', 'u2', 'loaded']);
});

test('R05 a real tail withdrawal still rejects old anchored WS receipts', async t => {
  const f = await open(t, [receipt]);
  f.render([user, answer, next]);
  assert.deepEqual(f.render([user, answer], 'revision'), ['u1', 'a1']);
  f.push(receipt);
  assert.deepEqual(f.render([user, answer], 'revision'), ['u1', 'a1']);
});

test('R05 a temporary unanchored empty snapshot cannot retract an old card', async t => {
  const f = await open(t, [receipt]);
  f.render([user, answer, next]);
  f.model.itemsAnchored = false;
  assert.deepEqual(f.render([], 'revision'), []);
  f.model.itemsAnchored = true;
  assert.deepEqual(f.render([user, answer, next], 'revision'), ['u1', 'a1', 'u2', 'loaded']);
});

test('R05 retaining live text cannot restore view actions, decisions, drafts, plans or inline blocks', async t => {
  const f = await open(t);
  const payload = { ...live, ref: 'v1', body: { text: 'live', draft: 'x', view: { id: 'v1', version: 3 } } };
  f.push(payload);
  Object.assign(f.feed, {
    views: { v1: { id: 'v1', version: 3 } }, viewBlocks: ['v1#0'], viewActions: { action: { key: 'action' } },
    decisionOutcomes: { task: 'accept' }, decisionArmedKey: 'task', plans: { p: {} }, taskCards: [{ id: 'task' }],
    messageDrafts: { live: 'secret draft' }, replyDrafts: { v1: 'reply' }, verifyReturnDrafts: { task: 'return' }
  });
  f.clear();
  assert.deepEqual(f.ids(), ['live']);
  assert.deepEqual(f.feed.items[0].body, { text: 'live' });
  assert.ok(!f.feed.items[0].ref);
  assert.equal(f.feed.decisionArmedKey, '');
  for (const key of ['taskCards', 'viewBlocks']) assert.deepEqual(f.feed[key], []);
  for (const key of ['views', 'viewActions', 'plans', 'decisionOutcomes', 'messageDrafts', 'replyDrafts', 'verifyReturnDrafts']) {
    assert.deepEqual(f.feed[key], {}, key);
  }
  f.push(payload);
  f.push({ ...live, kind: 'message', body: { draft: 'new' } });
  assert.deepEqual(f.feed.views, {});
  assert.deepEqual(f.feed.items[0].body, { text: 'live' });
  await f.refresh(page([payload], { ...boundary, views: { v1: { id: 'v1', version: 3 } } }));
  assert.equal(f.feed.views.v1.id, 'v1');
});

test('R05 a loaded ID cannot relabel a pre-clear card as a first live delivery', async t => {
  const f = await open(t);
  f.push({ ...live, id: loaded.id });
  f.clear();
  assert.deepEqual(f.ids(), []);
});

test('R05 a local rewind invalidates unconfirmed next-epoch provenance before clearing', async t => {
  const f = await open(t, [receipt]);
  f.render([user, answer, next]);
  f.push(live);
  f.render([user, answer], 'revision');
  f.clear();
  assert.deepEqual(f.ids(), []);
});

test('R05 an anchored empty interim page with older history is insufficient evidence of a full rewind', async t => {
  const f = await open(t, [receipt]);
  f.render([user, answer, next]);
  f.model.hasMoreMessages = true;
  assert.deepEqual(f.render([], 'revision'), []);
  f.model.hasMoreMessages = false;
  assert.deepEqual(f.render([user, answer, next], 'revision'), ['u1', 'a1', 'u2', 'loaded']);
});

test('R05 post-clear live text respects the transcript floor by anchor, not its independent card sequence', async t => {
  const f = await open(t);
  f.render([user, answer, next]);
  f.push({ ...live, after_item_id: newUser.id });
  f.push({ ...card('old-anchor', 6, 52), after_item_id: user.id });
  f.push({ ...card('old-turn', 6, 53), turn_id: next.id });
  f.clear();
  assert.deepEqual(f.ids(), ['live']);
  assert.deepEqual(f.render([newUser], 'cleared'), ['u3', 'live']);
});

test('R05 post-clear older HTTP history is allowed below a later rewind generation', async t => {
  const f = await open(t, [loaded], true);
  f.clear();
  const replacement = card('rewritten', 8, 54);
  await f.refresh(page([replacement], { ...boundary, pending_items: [], pending_cursor: '', older_cursor: 'older' }));
  f.push(live);
  assert.deepEqual(f.ids(), ['rewritten']);
  await f.refresh(page([live, replacement], { ...boundary, pending_items: [], pending_cursor: '', older_cursor: '' }));
  assert.deepEqual(f.ids(), ['live', 'rewritten']);
  f.push({ ...loaded, id: live.id, body: { text: 'pre-clear update' } });
  assert.deepEqual(f.feed.items.find(row => row.id === live.id).body, live.body);
});

test('R05 a same-generation WS edit cannot raise its own epoch by reusing a live-only identity', async t => {
  const f = await open(t);
  f.push({ ...live, causal_epoch: 5 });
  f.push({ ...live, causal_seq: 52 });
  f.clear();
  assert.deepEqual(f.ids(), []);
});

// Fill the real eight-owner window LRU without closing the mounted original view.
// A cache miss creates a new window, but the still-mounted feed retains its original one.
async function evict(f) {
  const original = f.model.selected;
  const key = f.feed.windowKey;
  const retained = f.feed.timeline;
  for (let n = 0; n < 8; n++) {
    const other = new AssistantFeedModel();
    f.model.selected = wire.ResourceRow.from({ id: 'other' + n, machine_id: 'machine', manager: 'personal' }, 'conversation');
    await other.open(f.model, f.model.selected, false);
    assert.equal(other.conversationId, 'other' + n);
    other.close();
  }
  f.model.selected = original;
  assert.notEqual(conversationFeedWindow(f.model, key).timeline, retained);
  assert.equal(f.feed.timeline, retained);
  assert.deepEqual(f.ids(), ['loaded']);
}

test('R05 an evicted but mounted window distinguishes its cached HTTP row from a subsequent WS-only row', async t => {
  const f = await open(t);
  await evict(f);
  f.push(live);
  f.clear();
  assert.deepEqual(f.ids(), ['live']);
  f.feed.close();
  assert.deepEqual(f.ids(), []);
  await f.feed.open(f.model, f.model.selected, false);
  f.push(loaded);
  assert.deepEqual(f.ids(), []);
});

test('R05 an in-place WS edit after real LRU eviction never promotes the previously loaded identity', async t => {
  const f = await open(t);
  await evict(f);
  f.push({ ...loaded, body: { text: 'in-place' } });
  f.clear();
  assert.deepEqual(f.ids(), []);
});

test('R05 a lower-generation same-ID HTTP response cannot confirm pending text or admit sibling WS events', async t => {
  const f = await open(t);
  f.push({ ...live, causal_seq: 60 });
  f.clear();
  await f.refresh(page([{ ...loaded, id: live.id, kind: 'message', body: { draft: 'stale' } }], boundary));
  f.push(card('stale-sibling', 5, 54));
  f.push({ ...live, causal_seq: 60, kind: 'message', body: { draft: 'unconfirmed' } });
  assert.deepEqual(f.ids(), ['live']);
  assert.equal(f.feed.items[0].kind, 'notice');
  assert.deepEqual(f.feed.items[0].body, { text: 'live' });
});

test('R05 a bounded WS provenance window retains only the newest 2000 identities across one clear', async t => {
  const f = await open(t);
  const rows = Array.from({ length: 2004 }, (_, i) => card('live-' + i, 6, 51 + i));
  for (const row of rows) assert.ok(f.feed.feedWindow.acceptsPush(row));
  f.feed.mergeItems(rows);
  f.clear();
  const retained = new Set(f.ids());
  assert.equal(retained.size, 2000);
  assert.ok(!retained.has('live-3') && retained.has('live-4') && retained.has('live-2003'));
  f.clear(later);
  assert.deepEqual(f.ids(), []);
});

test('R05 an obsolete HTTP confirmation cannot publish related views or advance the older cursor', async t => {
  const f = await open(t, [loaded], true);
  f.push(live);
  f.clear();
  const tail = { ...boundary, pending_items: [], pending_cursor: '', older_cursor: 'obsolete',
    views: { stale: { id: 'stale', version: 3 } }, view_actions: { a1: { key: 'a1', revision: 4 } }, view_blocks: ['stale#0'] };
  await f.refresh(page([{ ...loaded, id: live.id }], tail));
  assert.deepEqual(f.feed.views, {});
  assert.deepEqual(f.feed.viewActions, {});
  assert.deepEqual(f.feed.viewBlocks, []);
  assert.equal(f.feed.nextCursor, '');
  await f.refresh(page([live], { ...boundary, pending_items: [], pending_cursor: '', older_cursor: 'valid',
    views: { latest: { id: 'latest', version: 4 } } }));
  assert.equal(f.feed.views.latest.version, 4);
  assert.equal(f.feed.nextCursor, 'valid');
});

test('R05 a live notice edited to cite a retired turn does not carry that turn through clear', async t => {
  const f = await open(t);
  f.render([user, answer, next]);
  f.push({ ...live, after_item_id: newUser.id });
  f.push({ ...live, after_item_id: user.id });
  f.clear();
  assert.deepEqual(f.ids(), []);
});

test('R05 a live notice anchored to an already visible later turn survives a partial floor', async t => {
  const f = await open(t);
  f.render([user, answer, next, newUser]);
  f.push({ ...live, after_item_id: newUser.id });
  f.clear();
  assert.deepEqual(f.ids(), ['live']);
});

// The Hub archives cards by position as well as explicit anchors.
test('R33 a committed rewrite retires unanchored activity and orphaned projections before the next paint', async t => {
  const f = await open(t, [receipt, live]);
  f.render([user, answer, next]);
  f.feed.views = { menu: { id: 'menu', version: 4 } };
  f.feed.decisionArmedKey = 'old';
  assert.deepEqual(f.render([user, answer], 'shorter'), ['u1', 'a1']);
  assert.deepEqual(f.ids(), []);
  assert.deepEqual(f.feed.views, {});
  assert.equal(f.feed.decisionArmedKey, '');
  f.push(live);
  assert.deepEqual(f.ids(), []);
});

test('R33 rewrite reads a fresh head without a time cursor and accepts surviving older generations', async t => {
  const f = await open(t, [receipt, live]);
  f.render([user, answer, next]);
  f.render([user, answer], 'shorter');
  const kept = card('keep', 4, 10);
  await f.refresh(page([kept]));
  assert.equal(f.requests.length, 2);
  assert.doesNotMatch(f.requests.at(-1), /[?&](since|cursor|older_cursor)=/);
  f.push(live);
  assert.deepEqual(f.ids(), ['keep']);
  await f.refresh(page([kept, card('new', 7, 55)]));
  assert.deepEqual(f.ids(), ['keep', 'new']);
});

test('R33 an outstanding read predating a rewrite cannot restore an archived row, view or cursor', async t => {
  const f = await open(t, [receipt, live]);
  f.render([user, answer, next]);
  const old = Promise.withResolvers();
  const reading = f.refresh(old.promise);
  f.render([user, answer], 'shorter');
  old.resolve(page([live], { views: { bad: { id: 'bad' } }, next_cursor: 'old' }));
  await reading;
  assert.deepEqual([f.ids(), f.feed.views, f.feed.nextCursor], [[], {}, '']);
});

const draft = { ...loaded, kind: 'message', ref: 'msg', body: { draft: 'Can we meet?', todo_id: 'todo' } };
const stateAt = '2026-11-11T10:04:00.000001Z';
const sent = { ...draft, body: { ...draft.body, sent_at: stateAt, sent: 'Can we meet?' } };
const filed = { ...draft, body: { ...draft.body, filed_at: stateAt } };
const dismissed = { ...draft, body: { ...draft.body, dismissed_at: stateAt,
  dismissal_updated_at: stateAt, dismissal_id: 'dec_1' } };
const undone = { ...draft, body: { ...draft.body, dismissal_updated_at: '2026-11-11T10:04:00.000002Z' } };
for (const [current, stale, state] of [[sent, draft, 'sent'], [dismissed, draft, 'dismissed'],
  [undone, dismissed, 'open'], [filed, draft, 'filed']]) {
  test('R33 same-coordinate ' + state + ' push wins against a page already in flight', async t => {
    const f = await open(t, []);
    const old = Promise.withResolvers();
    const reading = f.refresh(old.promise);
    f.push(current);
    old.resolve(page([stale]));
    await reading;
    assert.equal(f.feed.messageState(f.feed.items[0]), state);
    if (state !== 'open') assert.equal(f.feed.messageCanSend(f.feed.items[0]), false);
  });
}

test('R33 sent is terminal on the same message and undo has microsecond precedence over old dismissal', async t => {
  const f = await open(t, [sent, { ...undone, id: 'second' }]);
  f.push(draft);
  f.push({ ...dismissed, id: 'second' });
  await f.refresh(page([draft, { ...dismissed, id: 'second' }]));
  assert.equal(f.feed.messageState(f.feed.items.find(row => row.id === sent.id)), 'sent');
  assert.equal(f.feed.messageState(f.feed.items.find(row => row.id === 'second')), 'open');
});

test('R33 a fresh read is allowed to reverse a read-time filed projection and replace a reused ID', async t => {
  const f = await open(t, [filed]);
  await f.refresh(page([draft]));
  assert.equal(f.feed.messageState(f.feed.items[0]), 'open');
  f.push(sent);
  await f.refresh(page([{ ...draft, causal_epoch: 7, causal_seq: 55 }]));
  assert.equal(f.feed.messageState(f.feed.items[0]), 'open');
});

test('R33 an event timer overtaken by a slow refresh produces exactly one trailing read', async t => {
  const f = await open(t, []);
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: Date.parse('2026-11-11T10:00:00Z') });
  const old = Promise.withResolvers();
  const reading = f.refresh(old.promise);
  f.push(sent);
  f.push(sent);
  t.mock.timers.tick(2000);
  old.resolve(page([draft]));
  await reading;
  const before = f.requests.length;
  await new Promise(resolve => setImmediate(resolve));
  t.mock.timers.tick(2000);
  await new Promise(resolve => setImmediate(resolve));
  t.mock.timers.tick(3000);
  assert.equal(f.requests.length, before + 1);
  assert.equal(f.feed.messageState(f.feed.items[0]), 'sent');
});

test('R33 re-confirmed original rows recover their message edits while a new identity cannot inherit one', async t => {
  const f = await open(t, [draft, { ...draft, id: 'other', causal_seq: 51 }]);
  f.feed.setMessageDraft(draft.id, 'mine');
  f.feed.setMessageDraft('other', 'never carry');
  f.render([user, answer, next]);
  f.render([user, answer], 'shorter');
  await f.refresh(page([draft, { ...draft, id: 'other', causal_epoch: 6, causal_seq: 52 }]));
  assert.equal(f.feed.messageDraft(f.feed.items.find(row => row.id === draft.id)), 'mine');
  assert.equal(f.feed.messageDraft(f.feed.items.find(row => row.id === 'other')), draft.body.draft);
});

for (const [current, stale, state] of [[sent, draft, 'sent'], [dismissed, draft, 'dismissed'], [undone, dismissed, 'open']]) {
  test('R38 a newer HTTP ' + state + ' receipt beats an earlier push before the tail watermark commits', async t => {
    const f = await open(t, [], true);
    await f.feed.open(f.model, f.model.selected, false);
    const pageOne = Promise.withResolvers();
    const reading = f.refresh(pageOne.promise);
    f.push(stale);
    const marker = '2026-11-11T10:06:00Z';
    pageOne.resolve(page([current], { pending_items: [], watermark: marker }));
    await reading;
    assert.equal(f.feed.messageState(f.feed.items[0]), state);
    await f.refresh(page([], { watermark: '2026-11-11T10:06:01Z' }));
    assert.equal(f.feed.messageState(f.feed.items[0]), state);
    if (state !== 'open') assert.equal(f.feed.messageCanSend(f.feed.items[0]), false);
  });
}

test('R38 a strictly newer generation in the HTTP result survives a WS race on the old ID', async t => {
  const f = await open(t, []);
  const gate = Promise.withResolvers();
  const reading = f.refresh(gate.promise);
  f.push(sent);
  const replacement = { ...draft, causal_epoch: 8, causal_seq: 83 };
  gate.resolve(page([replacement]));
  await reading;
  assert.deepEqual(f.feed.items, [replacement]);
});

test('R38 an unversioned filed projection triggers one head read even when the initial watermark advanced', async t => {
  const f = await open(t, [], true);
  await f.feed.open(f.model, f.model.selected, false);
  const pending = Promise.withResolvers();
  const reading = f.refresh(pending.promise);
  f.push(filed);
  pending.resolve(page([draft], { pending_items: [], older_cursor: '', watermark: '2026-11-11T10:06:00Z' }));
  await reading;
  assert.equal(f.feed.messageState(f.feed.items[0]), 'filed');
  await f.refresh(page([draft], { pending_items: [], older_cursor: '', watermark: '2026-11-11T10:06:01Z' }));
  assert.match(f.requests.at(-1), /[?&]tail=40/);
  assert.equal(f.feed.messageState(f.feed.items[0]), 'open');
  await f.refresh(page([], { watermark: '2026-11-11T10:06:02Z' }));
  assert.match(f.requests.at(-1), /[?&]since=/);
});

test('R38 a newer generation is not downgraded by a lower causal epoch', async t => {
  const f = await open(t, []);
  const gate = Promise.withResolvers();
  const reading = f.refresh(gate.promise);
  f.push({ ...draft, causal_epoch: 8, causal_seq: 83 });
  gate.resolve(page([sent]));
  await reading;
  assert.equal(f.feed.items[0].causal_epoch, 8);
  assert.equal(f.feed.messageState(f.feed.items[0]), 'open');
});

test('review P1-1: stale time-only HTTP page cannot cross an established clear fence awaiting its timestamp', async t => {
  const f = await open(t, [loaded]);
  const firstClear = { clear_floor_seq: 10, clear_floor_at: '2026-11-11T10:00:01Z' };
  const oldRow = card('before-20', 6, 55, '2026-11-11T10:00:02Z');
  await f.refresh(page([oldRow], firstClear));
  assert.deepEqual(f.ids(), ['before-20']);
  // Transcript advances clear_floor_seq to 20 (timestamp pending).
  f.clear({ clear_floor_seq: 20 });
  assert.deepEqual(f.ids(), []);
  // Older HTTP page carrying only clear_floor_at=T1 (no clear_floor_seq) must be rejected.
  await f.refresh(page([oldRow], { clear_floor_at: firstClear.clear_floor_at }));
  assert.deepEqual(f.ids(), []);
  // Old epoch must not have been restored, so pre-clear WS pushes stay blocked.
  f.push(card('pre-clear-push', 6, 56, '2026-11-11T10:00:03Z'));
  assert.deepEqual(f.ids(), []);
});

test('review P1-2: outstanding HTTP read started before rewind cannot resurrect an archived unanchored card', async t => {
  // Direct ConversationFeedWindow check at intent 0 / rewriteEpoch 0.
  const win = new ConversationFeedWindow();
  const repo = {};
  win.timeline.project(
    [{ id: 'u1', itemId: 'u1', role: 'user', at: 1, turn: 1 }, { id: 'u2', itemId: 'u2', role: 'user', at: 2, turn: 2 }],
    [],
    { history: 'A', ready: true, authoritative: true }
  );
  const intentBefore = win.intent;
  const epochBefore = win.rewriteEpoch;
  win.timeline.project(
    [{ id: 'u1', itemId: 'u1', role: 'user', at: 1, turn: 1 }],
    [],
    { history: 'B', ready: true, authoritative: true }
  );
  assert.equal(win.acceptPage({ clearFloorSeq: undefined, clearFloorAt: '' }, repo, 'chat',
    [card('unanchored', 5, 50)], intentBefore, epochBefore), false);
  assert.equal(win.acceptPage({ clearFloorSeq: undefined, clearFloorAt: '' }, repo, 'chat',
    [card('unanchored', 5, 50)], intentBefore), false);

  // Full AssistantFeedModel check: initial GET starts at intent 0, transcript rewinds, GET delivers old unanchored row.
  const f = await open(t, [], false);
  f.render([user, answer, next], 'h1');
  const gate = Promise.withResolvers();
  const staleRead = f.refresh(gate.promise);
  f.render([user, answer], 'h2');
  gate.resolve(page([card('archived-unanchored', 5, 51)]));
  await staleRead;
  assert.deepEqual(f.ids(), []);
});

test('review P1-6: pre-clear older page advancing clear boundary does not merge into freshly cleared state', async t => {
  const f = await open(t, [loaded]);
  f.feed.nextCursor = 'pre-clear-cursor';
  const olderGate = Promise.withResolvers();
  const origCall = f.model.repository.call;
  f.model.repository.call = async path => {
    if (path.includes('cursor=pre-clear-cursor')) return olderGate.promise;
    return origCall(path);
  };
  const loading = f.feed.loadMore();
  olderGate.resolve(page([card('from-older-cursor', 6, 51)], {
    ...boundary,
    views: { v_old: { id: 'v_old', version: 2 } },
    view_blocks: ['old#0/0']
  }));
  const ok = await loading;
  assert.equal(ok, false);
  assert.deepEqual(f.ids(), []);
  assert.deepEqual(f.feed.views, {});
  assert.deepEqual(f.feed.viewBlocks, []);
});

test('review P1-8: rejected or ambiguous page automatically schedules bounded head recovery without manual refresh', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: Date.parse('2026-11-11T10:12:00Z') });
  const f = await open(t, [loaded]);
  f.push(live);
  f.clear();
  let calls = 0;
  f.model.repository.call = async path => {
    if (!path.includes('/feed')) return {};
    calls++;
    f.requests.push(path);
    // Conflicts with pending live provenance -> acceptPage returns false.
    return page([{ ...loaded, id: live.id }], boundary);
  };
  // Persistent conflict must auto-retry up to bounded limit (3) and stop (1 initial + 3 retries = 4).
  await f.feed.refresh();
  for (let i = 0; i < 6; i++) {
    t.mock.timers.tick(2000);
    await new Promise(setImmediate);
  }
  assert.equal(calls, 4, 'rejected pages self-recover with a bounded retry cap of 3');

  // Manual refresh resets retry budget; transient conflict recovers on the automatic retry without a second manual call.
  calls = 0;
  f.model.repository.call = async path => {
    if (!path.includes('/feed')) return {};
    calls++;
    f.requests.push(path);
    if (calls === 1) return page([{ ...loaded, id: live.id }], boundary);
    return page([live], boundary);
  };
  await f.feed.refresh();
  assert.equal(calls, 1);
  assert.equal(f.feed.hasLoaded, false);
  t.mock.timers.tick(2000);
  await new Promise(setImmediate);
  assert.equal(calls, 2, 'automatic head recovery fires without manual second refresh');
  assert.equal(f.feed.hasLoaded, true);
  assert.deepEqual(f.ids(), ['live']);

  // Ambiguous FeedPageOrder.select (filed vs draft on equal coordinate) must also self-recover via head timer.
  const f2 = await open(t, [filed], true);
  let ambCalls = 0;
  const gate = Promise.withResolvers();
  f2.model.repository.call = async path => {
    if (!path.includes('/feed')) return {};
    ambCalls++;
    f2.requests.push(path);
    if (ambCalls === 1) return gate.promise;
    return page([draft], { pending_items: [], older_cursor: '', watermark: '2026-11-11T10:06:02Z' });
  };
  const inFlight = f2.feed.refresh();
  f2.push(filed);
  // Cancel the WS event timer so ONLY scheduleHeadRecovery from pageOrder.select can drive recovery.
  f2.feed.clearEventRefreshTimer();
  gate.resolve(page([draft], { pending_items: [], older_cursor: '', watermark: '2026-11-11T10:06:01Z' }));
  await inFlight;
  assert.equal(f2.feed.feedWindow.needsHead, true);
  t.mock.timers.tick(2000);
  await new Promise(setImmediate);
  assert.equal(ambCalls, 2, 'ambiguous pageOrder.select must schedule automatic head recovery');
  assert.equal(f2.feed.feedWindow.needsHead, false);
  assert.equal(f2.feed.messageState(f2.feed.items[0]), 'open');
});

test('review P2-13: FeedPageOrder stashed edits are bounded and obsolete drafts retire after complete head recovery', () => {
  const order = new FeedPageOrder();
  const rows = [];
  const drafts = {};
  for (let i = 0; i < 5000; i++) {
    const id = 'msg-' + i;
    rows.push({ id, kind: 'message', causal_epoch: 1, causal_seq: i + 1, body: { draft: 'orig' } });
    drafts[id] = 'edited-' + i;
  }
  order.stash(rows, drafts);
  // Only the newest 256 stashed edits are retained.
  const survivor = rows[4999];
  const evicted = rows[0];
  const recovered = order.recover([survivor, evicted], {}, true);
  assert.equal(recovered['msg-4999'], 'edited-4999');
  assert.equal(recovered['msg-0'], undefined);
  // After complete head recovery with retireMissing=true, vanished drafts are retired and cannot resurrect later.
  const second = order.recover([rows[4998]], {}, false);
  assert.equal(second['msg-4998'], undefined);
});

test('review P2-15: sub-millisecond 9-digit fractional ISO timestamps parse identically across Clear and TimelineCoordinates', () => {
  const iso = '2026-11-11T10:00:01.123456789Z';
  const expected = Date.parse('2026-11-11T10:00:01.123Z');
  assert.equal(parseFeedTimeMs(iso), expected);
  const timelineCard = timelineFeedCard({ id: 'nano', at: iso, kind: 'notice' });
  assert.equal(timelineCard.at, expected);
  assert.equal(timelineCard.subMs, 456789);
});

test('review r2-2: clear-fence guard is symmetric for seq-only HTTP pages and accepts clearFloorAt after clear_floor_seq 0', () => {
  // Repro A: (seq=10, at=T1) -> (seq=undefined, at=T2) awaiting seq -> delayed seq-only (seq=10, at='') rejected.
  const winA = new ConversationFeedWindow();
  const repoA = {};
  assert.equal(winA.acceptPage({ clearFloorSeq: 10, clearFloorAt: '2026-01-01T00:00:00Z' }, repoA, 'x', [], 0), true);
  assert.equal(winA.acceptPage({ clearFloorSeq: undefined, clearFloorAt: '2026-01-02T00:00:00Z' }, repoA, 'x', [], winA.intent), true);
  assert.equal(winA.acceptPage({ clearFloorSeq: 10, clearFloorAt: '' }, repoA, 'x', [], winA.intent), false,
    'delayed seq-only HTTP response must not cross an established newer clear timestamp awaiting its seq');
  // A matching (seq=20, at=T2) still succeeds cleanly.
  assert.equal(winA.acceptPage({ clearFloorSeq: 20, clearFloorAt: '2026-01-02T00:00:00Z' }, repoA, 'x', [], winA.intent), true);

  // Repro B: clear_floor_seq: 0 followed by time-advancing HTTP clearFloorAt is accepted cleanly.
  const winB = new ConversationFeedWindow();
  const repoB = {};
  const unbind = winB.bind(repoB, 'x', () => {});
  try {
    publishConversationClear(repoB, 'x', { clear_floor_seq: 0 });
    assert.equal(winB.acceptPage({ clearFloorSeq: undefined, clearFloorAt: '2026-01-02T00:00:00Z' }, repoB, 'x', [], winB.intent), true,
      'zero seq floor must not falsely reject a valid time-advancing HTTP clearFloorAt');
  } finally {
    unbind();
  }
});
