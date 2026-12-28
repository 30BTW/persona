import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { mergeConversationTimeline, TimelineViewport } from '../entry/src/main/ets/core/ConversationTimeline.ts';
import { mergeFeedRows } from '../entry/src/main/ets/core/ConversationFeedWindow.ts';
import { timelineAnchors } from '../entry/src/main/ets/core/TimelineCoordinates.ts';

const contract = JSON.parse(readFileSync(new URL('../../spec/fixtures/chat-timeline/cases.json', import.meta.url)));
const byID = rows => new Map(rows.map(row => [row.id, row]));
const stamp = row => ({
  at: row.at_ms ?? 0, atNs: row.at_ns, turnId: row.turn_id, causalSeq: row.causal_seq
});
const message = row => ({
  ...stamp(row), id: row.id, itemId: row.id, role: row.role ?? 'user', turn: row.turn, echoOf: row.echo_of
});
const card = row => ({
  ...stamp(row), id: row.id, afterItemId: row.after_item_id, causalEpoch: row.causal_epoch
});
const ids = rows => rows.map(item => item.messageId || item.cardId);
const sorted = values => Array.from(values).sort();

// Drive only transport delivery and the transcript's incoming window. The production merge owns ordering,
// floors, hold, settlement, anchor membership, retirement and promotion. No expectations enter replay.
function replay({ initial, events, hub, anchor_window_limit }) {
  const hubLog = byID(initial.feed), nodeLog = byID(initial.transcript);
  const feed = byID(initial.feed);
  const transcript = byID(initial.transcript);
  const pending = byID(initial.optimistic);
  const frame = {
    causal: hub.causal_fields, anchorWindowLimit: anchor_window_limit, beforeClear: !!initial.before_clear,
    clearFloor: initial.clear_floor, hasMore: false, resolved: new Set(initial.resolved), settled: new Set(initial.settled)
  };
  const checkpoints = {};
  let order = [];
  let connected = true;
  for (const e of events) {
    frame.rewrite = undefined;
    if (typeof e.earlier_history_pending === 'boolean') frame.hasMore = e.earlier_history_pending;
    switch (e.type) {
      case 'hub_emits_feed': hubLog.set(e.card.id, e.card); break;
      case 'node_emits_user_item':
      case 'node_emits_assistant_item': nodeLog.set(e.item.id, e.item); break;
      case 'disconnect': connected = false; break;
      case 'reconnect': connected = true; break;
      case 'deliver_ws_feed':
      case 'catch_up_feed':
        assert.ok(connected);
        for (const id of e.ids ?? [e.id]) feed.set(id, hubLog.get(id));
        break;
      case 'deliver_ws_item':
      case 'catch_up_items':
        assert.ok(connected);
        for (const id of e.ids ?? [e.id]) transcript.set(id, nodeLog.get(id));
        break;
      case 'prepend_feed_page':
        for (const row of e.cards) feed.set(row.id, row);
        break;
      case 'prepend_transcript_page':
        for (const row of e.items) transcript.set(row.id, row);
        break;
      case 'deliver_optimistic_bubble': pending.set(e.bubble.id, e.bubble); break;
      case 'user_send_accepted': assert.ok(order.includes([...pending.values()].find(b => b.echo_of === e.id)?.id)); break;
      case 'echo_user_item':
        transcript.set(e.item.id, e.item);
        for (const [id, bubble] of pending) if (bubble.echo_of === e.item.id) pending.delete(id);
        break;
      case 'resolve_anchor': frame.resolved.add(e.id); break;
      case 'settle_fallback': frame.settled.add(e.id); break;
      case 'clear_floor': frame.clearFloor = e.seq; break;
      case 'enter_before_clear': frame.beforeClear = true; break;
      case 'leave_before_clear': frame.beforeClear = false; break;
      case 'scope_switch':
        if (e.before_clear !== undefined) frame.beforeClear = e.before_clear;
        if (e.items) {
          transcript.clear();
          for (const row of e.items) transcript.set(row.id, row);
        }
        break;
      case 'trim_transcript_prefix':
        for (const id of e.remove_ids) transcript.delete(id);
        for (const row of e.add_items ?? []) transcript.set(row.id, row);
        break;
      case 'branch_rewind': {
        // The simulated node supplies the retracted item/turn identities, including queued entries
        // that have not reached the client. The feed is left intact for the merger to classify.
        const removed = [], turns = [];
        for (const rows of [nodeLog, transcript, pending]) {
          for (const [id, row] of rows) {
            if ((row.causal_seq || row.turn) <= e.to_turn) continue;
            rows.delete(id);
            removed.push(id);
            if (row.turn_id) turns.push(row.turn_id);
          }
        }
        for (const row of e.replacement.items) {
          nodeLog.set(row.id, row);
          transcript.set(row.id, row);
        }
        for (const row of e.replacement.cards) {
          hubLog.set(row.id, row);
          feed.set(row.id, row);
        }
        frame.rewrite = {
          toTurn: e.to_turn, removedItemIds: [...new Set(removed)], removedTurnIds: [...new Set(turns)],
          replacementCardIds: e.replacement.cards.map(row => row.id)
        };
        break;
      }
      case 'render_timeline': break;
      default: assert.fail('unknown transport event ' + e.type);
    }

    const rows = [...transcript.values(), ...pending.values()].map(message);
    order = ids(mergeConversationTimeline(rows, [...feed.values()].map(card), frame));
    assert.equal(new Set(order).size, order.length, 'duplicate inline identity after ' + e.type);
    if (e.type === 'hub_emits_feed') assert.ok(!order.includes(e.card.id), 'only delivered feed belongs inline');
    if (e.checkpoint) {
      const visible = new Set(order);
      const held = sorted(frame.timeline?.heldIds ?? [...feed.keys()].filter(id => !visible.has(id)));
      for (const id of held) assert.ok(!visible.has(id), id + ' flashed before resolution');
      const window = sorted(frame.timeline?.anchorWindow ?? []);
      assert.ok(window.length <= (anchor_window_limit ?? 512));
      checkpoints['held_after_' + e.checkpoint] = held;
      checkpoints['window_after_' + e.checkpoint] = window;
      checkpoints['deferred_after_' + e.checkpoint] = sorted(frame.timeline?.deferredIds ?? []);
    }
  }
  return { final_order: order, ...checkpoints };
}

for (const { expected, ...scenario } of contract.cases) {
  test('B22 U7 ' + scenario.name, () => {
    const actual = replay(scenario);
    const failures = [];
    for (const [field, value] of Object.entries(expected)) {
      if (field === 'forbidden_before') {
        for (const [first, second] of value) {
          const a = actual.final_order.indexOf(first), b = actual.final_order.indexOf(second);
          if (a < 0 || b < 0 || a < b) failures.push({ field, first, second, actual: actual.final_order });
        }
      } else if (JSON.stringify(actual[field]) !== JSON.stringify(value)) {
        failures.push({ field, expected: value, actual: actual[field] });
      }
    }
    assert.deepEqual(failures, []);
  });
}


import { stripTypeScriptTypes } from 'node:module';
import * as engine from '../entry/src/main/ets/core/ConversationTimeline.ts';
import { transcriptRecord } from '../entry/src/main/ets/core/Domain.ts';
import { directStartFeedIds } from '../entry/src/main/ets/core/AssistantDispatch.ts';
import { onlyPlanUpdates } from '../entry/src/main/ets/core/ConversationPlan.ts';
import { extractFeedViewId, placeCardReplies } from '../entry/src/main/ets/core/CardReplyPlace.ts';
import { conversationImageEntries } from '../entry/src/main/ets/core/MessageImageGallery.ts';

// Run the real syncTimeline projection and line reconciliation. No native row, network, or viewport is needed.
function mount() {
  const source = name => readFileSync(new URL('../entry/src/main/ets/models/' + name + '.ets', import.meta.url), 'utf8');
  const module = source('ConversationMessages');
  const methods = module.slice(module.indexOf('  syncTimeline(): void {'), module.indexOf('  private extractRefusalFallbackMeta'));
  const lineSource = source('ConversationTranscriptReading');
  const lineStart = lineSource.indexOf('export class ConversationLine {');
  const line = lineSource.slice(lineStart + 'export '.length, lineSource.indexOf('\n}', lineStart) + 2);
  const identity = x => x, noop = () => {};
  const scope = {
    ...engine, transcriptRecord, directStartFeedIds, onlyPlanUpdates, extractFeedViewId, placeCardReplies,
    conversationImageEntries, Wire: { text: (item, key, fallback = '') => item[key] ?? fallback },
    nativeTemplateStore: { plainMainChat: false }, chatTrace: { isEnabled: () => false },
    lineSummaryViewKey: () => '', computeMessageExchangeUsages: noop
  };
  const View = new Function(...Object.keys(scope), stripTypeScriptTypes(line + '\nclass View {\n' + methods + '\n}') + '\nreturn View;')(...Object.values(scope));
  const view = new View();
  const state = {
    model: {
      selected: { id: 'main', kind: 'conversation', machine: 'm' }, target: () => 'main', scope: () => 'scope',
      profile: { id: 'group', manager: 'm' }, connected: true, messages: [], items: [], personaQuestions: [],
      transcriptHistoryReady: true, itemsLoadedOnce: true, itemsAnchored: true, hasMoreMessages: false,
      itemsPageError: '', chatHistoryLoading: false, transcriptVersion: 0, transcriptHistory: () => 'first',
      transcriptItems() { return this.items; }, feedInBackground: () => false,
      cardReplyFor: noop, executionPlan: noop, prefetchOlder: noop, turnWorking: () => false,
      sentForwards: () => [], sentOtherSourceTitle: () => ''
    },
    host: { isAssistantConversationRow: () => true, displayLines: identity, activityFeed: identity },
    feed: { items: [], hasLoaded: true, loading: false, conversationId: 'main',
      timeline: engine.ConversationCausality && new engine.ConversationCausality() },
    timelineViewport: engine.TimelineViewport && new engine.TimelineViewport(),
    reading: { markLatest: noop, readingPlace: noop, restoreRelationAnchor: noop, keepReadingPlace: noop, pinLatest: noop, followReading: noop },
    revisions: { branchView: () => ({ viewing_history: false }) }, imageIndices: new Map(), lines: [], linesPosVersion: 0,
    active: true, processLines: identity, insertModelChangeDividers: identity, virtualWorkLines: identity,
    syncHistoryRevisionVisibility(viewing) { this.viewingHistory = viewing; },
    prefetchReplyCatalogPrices: noop, quoteSplit: () => ({ hasQuotes: false }), dismissedNextStep: ''
  };
  Object.assign(view, state);
  function publish(items, cards) {
    view.feed.items = cards;
    view.model.items = items;
    view.model.transcriptVersion++;
    view.model.messages = items.map(it => ({
      id: 'visible-' + it.id, itemId: it.id, at: Date.parse(it.ts), role: it.role,
      ownerTarget: 'main', imagePaths: [], imageIds: [], filePaths: []
    }));
    view.syncTimeline();
    return view.lines.map(row => row.message?.itemId ?? row.card?.id);
  }
  return { model: view.model, feed: view.feed, publish };
}

const first = { id: 'u1', kind: 'text', role: 'user', seq: 11, ts: '2026-12-10T00:00:01Z' };
const reply = { id: 'a1', kind: 'text', role: 'assistant', seq: 12, ts: '2026-12-10T00:00:02Z' };
const next = { id: 'u2', kind: 'text', role: 'user', seq: 13, ts: '2026-12-10T00:00:03Z' };
const receipt = { id: 'f1', kind: 'notice', after_item_id: 'u1', causal_seq: 907, at: '2026-12-10T00:00:09Z' };

test('B22 syncTimeline keeps a delayed receipt behind its answer and before the next user', () => {
  const { publish } = mount();
  assert.deepEqual(publish([first, reply, next], [receipt]), ['u1', 'a1', 'f1', 'u2']);
});

test('B22 syncTimeline holds a missing anchor while earlier pages exist, then resolves it on prepend', () => {
  const { model, publish } = mount();
  model.hasMoreMessages = true;
  assert.deepEqual(publish([next], [receipt]), ['u2']);
  model.hasMoreMessages = false;
  assert.deepEqual(publish([first, reply, next], [receipt]), ['u1', 'a1', 'f1', 'u2']);
});

test('B22 syncTimeline never flashes a receipt during an unanchored read and settles it after an error', () => {
  const { model, publish } = mount();
  Object.assign(model, { itemsLoadedOnce: false, transcriptHistoryReady: false, itemsAnchored: false, chatHistoryLoading: true });
  assert.deepEqual(publish([], [receipt]), []);
  Object.assign(model, { chatHistoryLoading: false, itemsPageError: 'history_fetch_failed' });
  assert.deepEqual(publish([next], [receipt]), ['u2', 'f1']);
});

test('B22 syncTimeline preserves nine-digit wire timestamp precision when IDs sort the other way', () => {
  const { publish } = mount();
  const a = { ...receipt, id: 'a', at: '2026-12-10T00:00:09.000000002Z' };
  const z = { ...receipt, id: 'z', at: '2026-12-10T00:00:09.000000001Z' };
  assert.deepEqual(publish([first], [a, z]), ['u1', 'z', 'a']);
});

test('B22 syncTimeline retires only the superseded tail on a history rewrite and rejects stale pages', () => {
  const { model, publish } = mount();
  const old = { ...next, turn_id: 'turn:old' };
  const replacement = { ...next, id: 'replacement', turn_id: 'turn:new' };
  const anchored = { ...receipt, after_item_id: old.id, causal_seq: 1 };
  const turnOnly = { ...receipt, id: 'f2', after_item_id: undefined, turn_id: old.turn_id };
  const cards = [anchored, turnOnly];
  assert.deepEqual(publish([first, reply, old], cards), ['u1', 'a1', 'u2', 'f1', 'f2']);
  model.transcriptHistory = () => 'second';
  assert.deepEqual(publish([first, reply, replacement], []), ['u1', 'a1', 'replacement']);
  assert.deepEqual(publish([first, reply, replacement], cards), ['u1', 'a1', 'replacement']);
  const fresh = { ...anchored, id: 'f3', after_item_id: replacement.id };
  assert.deepEqual(publish([first, reply, replacement], [...cards, fresh]), ['u1', 'a1', 'replacement', 'f3']);
});

test('B22 syncTimeline reconciles earlier pages after a history switch without overlapping deletion evidence', () => {
  const { model, publish } = mount();
  assert.deepEqual(publish([first], [receipt]), ['u1', 'f1']);
  model.transcriptHistory = () => 'second';
  model.hasMoreMessages = true;
  assert.deepEqual(publish([next], [receipt]), ['u2']);
  model.hasMoreMessages = false;
  assert.deepEqual(publish([first, reply, next], [receipt]), ['u1', 'a1', 'f1', 'u2']);
});

test('B22 syncTimeline does not treat leading window trims or an unanchored reload as a rewind', () => {
  const { model, publish } = mount();
  const anchored = { ...receipt, after_item_id: next.id };
  assert.deepEqual(publish([first, next], [anchored]), ['u1', 'u2', 'f1']);
  model.transcriptHistory = () => 'second';
  model.transcriptHistoryReady = false;
  model.itemsAnchored = false;
  assert.deepEqual(publish([], [anchored]), []);
  model.transcriptHistoryReady = true;
  model.itemsAnchored = true;
  model.hasMoreMessages = true;
  assert.deepEqual(publish([next], [anchored]), ['u2', 'f1']);
  model.hasMoreMessages = false;
  assert.deepEqual(publish([first, next], [anchored]), ['u1', 'u2', 'f1']);
});

test('B22 a resolved card below the clear floor leaves with its user despite its high feed counter', () => {
  const frame = { causal: true, ready: true };
  const messages = [{ id: 'user', role: 'user', at: 4, turn: 1 },
    { id: 'kept', role: 'user', at: 6, turn: 2 }, { id: 'pending', echoOf: 'echo', role: 'user', at: 3, turn: 1 }];
  const cards = [{ id: 'old', afterItemId: 'user', at: 9, causalSeq: 999 }];
  mergeConversationTimeline(messages, cards, frame);
  frame.clearFloor = 2;
  assert.deepEqual(ids(mergeConversationTimeline(messages, cards, frame)), ['kept']);
});

test('B22 upsert replay cannot duplicate a transcript item or inline card', () => {
  const frame = { causal: true, ready: true };
  const item = { id: 'u', role: 'user', at: 3, turn: 1 };
  const c = { id: 'card', at: 1, afterItemId: 'u', causalSeq: 1 };
  assert.deepEqual(ids(mergeConversationTimeline([item, item], [c, c], frame)), ['u', 'card']);
});

test('B22 a settled fallback cannot jump ahead of an already displayed user without a rewrite', () => {
  const frame = { causal: true, ready: true };
  const older = { id: 'u1', role: 'user', at: 1, turn: 1 };
  const user = { id: 'u2', role: 'user', at: 3, turn: 2 };
  const cards = [{ id: 'card', at: 2, afterItemId: 'u1', causalSeq: 703 }];
  assert.deepEqual(ids(mergeConversationTimeline([user], cards, frame)), ['u2', 'card']);
  assert.deepEqual(ids(mergeConversationTimeline([older, user], cards, frame)), ['u1', 'u2', 'card']);
});

test('B22 legacy and causal receipts keep independent placement and share one stable nanosecond key', () => {
  const { publish } = mount();
  const old = { id: 'old', at: '2026-12-10T00:00:00Z', kind: 'notice' };
  assert.deepEqual(publish([first, reply, next], [old, receipt]), ['old', 'u1', 'a1', 'f1', 'u2']);
});

test('B22 a partial disjoint page does not discard rewrite evidence before a retained boundary arrives', () => {
  const { model, publish } = mount();
  const obsolete = { ...receipt, after_item_id: next.id };
  const later = { ...next, id: 'later', seq: 32 };
  assert.deepEqual(publish([first, next], [obsolete]), ['u1', 'u2', 'f1']);
  model.transcriptHistory = () => 'rewrite';
  model.hasMoreMessages = true;
  assert.deepEqual(publish([later], [obsolete]), ['later']);
  model.hasMoreMessages = false;
  assert.deepEqual(publish([first, later], [obsolete]), ['u1', 'later']);
});

test('B22 old Hub receipts preserve their exchange while causal receipts are held with bounded state', () => {
  const frame = { ready: false };
  const cards = Array.from({length: 2500}, (_, i) => ({ id: 'pending:' + i, afterItemId: 'future:' + i, at: i + 1 }));
  assert.deepEqual(ids(mergeConversationTimeline([], [{ id: 'legacy', at: 1 }, ...cards], frame)).slice(0, 2), ['legacy']);
  assert.ok(frame.timeline.heldIds.size <= 2000);
  const entries = mergeConversationTimeline([{ id: 'future:2499', role: 'user', at: 9999, turn: 1 }], cards, frame);
  assert.deepEqual(ids(entries), ['future:2499', 'pending:2499']);
});

test('B22 syncTimeline cannot publish old feed cards between a model switch and the next feed open', () => {
  const { model, publish, feed } = mount();
  assert.deepEqual(publish([first], [receipt]), ['u1', 'f1']);
  model.selected = { ...model.selected, id: 'other' };
  model.target = () => 'other';
  assert.deepEqual(publish([first], [receipt]), ['u1']);
  feed.conversationId = 'other';
  assert.deepEqual(publish([first], [receipt]), ['u1', 'f1']);
});

test('B22 a same-ID conversation under a new manager must wait for its own feed', () => {
  const { model, publish, feed } = mount();
  feed.owner = 'm';
  assert.deepEqual(publish([first], [receipt]), ['u1', 'f1']);
  model.selected.manager = 'new-owner';
  model.profile.manager = 'new-owner';
  assert.deepEqual(publish([first], [receipt]), ['u1']);
});

test('review P1-3: rewinding beyond retained anchorWindowLimit retires removed cards including rewind plus new turn', () => {
  const frame = { causal: true, ready: true, authoritative: true, hasMore: false, anchorWindowLimit: 2, history: 'A' };
  const msgs = [1, 2, 3, 4, 5].map(n => ({ id: 'u' + n, itemId: 'u' + n, role: 'user', at: n * 10, turn: n, causalSeq: n }));
  const cards = [
    { id: 'c2', afterItemId: 'u2', at: 21, causalSeq: 21 },
    { id: 'c3', afterItemId: 'u3', at: 31, causalSeq: 31 },
    { id: 'c4', afterItemId: 'u4', at: 41, causalSeq: 41 }
  ];
  assert.deepEqual(ids(mergeConversationTimeline(msgs, cards, frame)), ['u1', 'u2', 'c2', 'u3', 'c3', 'u4', 'c4', 'u5']);
  // Complete authoritative shorter history ends strictly before the retained 2-anchor tail [u4, u5].
  frame.history = 'B';
  assert.deepEqual(ids(mergeConversationTimeline(msgs.slice(0, 2), cards, frame)), ['u1', 'u2', 'c2']);
  // Also handle rewind beyond window plus a newly appended turn u6.
  const frame2 = { causal: true, ready: true, authoritative: true, hasMore: false, anchorWindowLimit: 2, history: 'A' };
  mergeConversationTimeline(msgs, cards, frame2);
  frame2.history = 'C';
  const u6 = { id: 'u6', itemId: 'u6', role: 'user', at: 60, turn: 6, causalSeq: 6 };
  const c6 = { id: 'c6', afterItemId: 'u6', at: 61, causalSeq: 61 };
  assert.deepEqual(ids(mergeConversationTimeline([...msgs.slice(0, 2), u6], [...cards, c6], frame2)), ['u1', 'u2', 'c2', 'u6', 'c6']);
});

test('review P1-4: empty intermediate history ID does not destroy rewind evidence for subsequent history B', () => {
  const frame = { causal: true, ready: true, authoritative: true, hasMore: false, history: 'A' };
  const msgs = [1, 2, 3, 4].map(n => ({ id: 'u' + n, itemId: 'u' + n, role: 'user', at: n * 10, turn: n, causalSeq: n }));
  const c4 = { id: 'c4', afterItemId: 'u4', at: 41, causalSeq: 41 };
  assert.deepEqual(ids(mergeConversationTimeline(msgs, [c4], frame)), ['u1', 'u2', 'u3', 'u4', 'c4']);
  // Intermediate frame with empty history ID must not overwrite history A's before anchors.
  frame.history = '';
  mergeConversationTimeline(msgs.slice(0, 2), [c4], frame);
  frame.history = 'B';
  assert.deepEqual(ids(mergeConversationTimeline(msgs.slice(0, 2), [c4], frame)), ['u1', 'u2']);
});

test('review P2-10: retaining an anchor across rewrite with shifted coordinate does not falsely retire its card', () => {
  const frame = { causal: true, ready: true, authoritative: true, hasMore: false, history: 'A' };
  const before = [
    { id: 'u1', itemId: 'u1', role: 'user', at: 10, turn: 1, causalSeq: 1 },
    { id: 'u2', itemId: 'u2', role: 'user', at: 20, turn: 2, causalSeq: 2 },
    { id: 'u3', itemId: 'u3', role: 'user', at: 30, turn: 3, causalSeq: 3 }
  ];
  const c2 = { id: 'c2', afterItemId: 'u2', at: 25, causalSeq: 25 };
  assert.deepEqual(ids(mergeConversationTimeline(before, [c2], frame)), ['u1', 'u2', 'c2', 'u3']);
  // Rewind removes u3 while u2 survives with shifted effective coordinate 2 -> 12.
  frame.history = 'B';
  frame.rewrite = { toTurn: 2, removedItemIds: ['u3'], removedTurnIds: [] };
  const after = [
    { id: 'u1', itemId: 'u1', role: 'user', at: 10, turn: 1, causalSeq: 1 },
    { id: 'u2', itemId: 'u2', role: 'user', at: 20, turn: 12, causalSeq: 12 }
  ];
  assert.deepEqual(ids(mergeConversationTimeline(after, [c2], frame)), ['u1', 'u2', 'c2']);
  frame.rewrite = undefined;
  assert.deepEqual(ids(mergeConversationTimeline(after, [c2], frame)), ['u1', 'u2', 'c2']);
});

test('review P2-11: equal assistant timestamps preserve transcript order when causal cards are merged', () => {
  const frame = { causal: true, ready: true, authoritative: true };
  const rows = [
    { id: 'u1', itemId: 'u1', role: 'user', at: 10, turn: 1, causalSeq: 1 },
    { id: 'z-reply', itemId: 'z-reply', role: 'assistant', at: 20, turn: 1, causalSeq: 1 },
    { id: 'a-reply', itemId: 'a-reply', role: 'assistant', at: 20, turn: 1, causalSeq: 1 }
  ];
  const c = { id: 'c1', afterItemId: 'u1', at: 25, causalSeq: 50 };
  assert.deepEqual(ids(mergeConversationTimeline(rows, [c], frame)), ['u1', 'z-reply', 'a-reply', 'c1']);
});

test('review P2-12: TimelineViewport cache invalidates when clearFloor, beforeClear, causal or rewrite changes', () => {
  const viewport = new TimelineViewport();
  const raw = [
    { id: 'u1', role: 'user', kind: 'text', text: 'one', seq: 1 },
    { id: 'u2', role: 'user', kind: 'text', text: 'two', seq: 2 }
  ];
  const display = [
    { id: 'u1', itemId: 'u1', role: 'user', at: 10 },
    { id: 'u2', itemId: 'u2', role: 'user', at: 20 }
  ];
  const cards = [{ id: 'c2', afterItemId: 'u2', at: 25, causalSeq: 2 }];
  const timeline = new engine.ConversationCausality();
  const firstOrder = viewport.render(display, raw, cards, { timeline, ready: true, authoritative: true, clearFloor: 0 }, 1);
  assert.deepEqual(ids(firstOrder), ['u1', 'u2', 'c2']);
  // Same rows, raw, cards, timeline version and revision, only clearFloor changed -> must not return stale cached order.
  const clipped = viewport.render(display, raw, cards, { timeline, ready: true, authoritative: true, clearFloor: 2 }, 1);
  assert.deepEqual(ids(clipped), ['u2', 'c2']);
});

test('review P2-14: timelineAnchors normalizes negative and non-finite start indices without throwing', () => {
  const raw = [
    { id: 'u1', role: 'user', kind: 'text', text: 'one', seq: 1 },
    { id: 'u2', role: 'user', kind: 'text', text: 'two', seq: 2 }
  ];
  assert.deepEqual(Array.from(timelineAnchors(raw, -1).keys()), ['u1', 'u2']);
  assert.deepEqual(Array.from(timelineAnchors(raw, Number.NaN).keys()), ['u1', 'u2']);
});

test('review r2-3: deep rewind 1026 -> 513 preserves surviving early card m0001 in project and mergeFeedRows while retiring removed tail cards', () => {
  const msgs = Array.from({ length: 1026 }, (_, i) => {
    const n = i + 1;
    const id = 'm' + String(n).padStart(4, '0');
    return { id, itemId: id, role: 'user', at: n * 10, turn: n, causalSeq: n };
  });
  const cardEarly = { id: 'c-m0001', afterItemId: 'm0001', at: 15, causalSeq: 1 };
  const cardGap = { id: 'c-m0514', afterItemId: 'm0514', at: 5145, causalSeq: 514 };
  const cardTail = { id: 'c-m0700', afterItemId: 'm0700', at: 7005, causalSeq: 700 };
  const frame = { causal: true, ready: true, authoritative: true, hasMore: false, history: 'A' };
  mergeConversationTimeline(msgs, [cardEarly, cardGap, cardTail], frame);

  // Authoritative complete rewind to 513 messages (drops m0001 from both 512-entry bounded tail windows).
  frame.history = 'B';
  const projected = ids(mergeConversationTimeline(msgs.slice(0, 513), [cardEarly, cardGap, cardTail], frame));
  assert.ok(projected.includes('c-m0001'), 'surviving early card m0001 must remain projected after 1026 -> 513 rewind');
  assert.equal(projected.indexOf('c-m0001'), projected.indexOf('m0001') + 1);
  assert.ok(!projected.includes('c-m0514'), 'removed mid-gap card m0514 must be retired');
  assert.ok(!projected.includes('c-m0700'), 'removed tail card m0700 must be retired');

  // Authoritative HTTP feed merge via mergeFeedRows must also keep c-m0001 and reject removed cards.
  const merged = mergeFeedRows([], [
    { id: 'c-m0001', kind: 'notice', after_item_id: 'm0001', causal_seq: 1, at: '2026-11-11T10:00:01Z' },
    { id: 'c-m0514', kind: 'notice', after_item_id: 'm0514', causal_seq: 514, at: '2026-11-11T10:05:14Z' },
    { id: 'c-m0700', kind: 'notice', after_item_id: 'm0700', causal_seq: 700, at: '2026-11-11T10:07:00Z' }
  ], frame.timeline);
  assert.deepEqual(merged.map(r => r.id), ['c-m0001']);
  assert.equal(frame.timeline.isRetired(cardEarly), false);
  assert.equal(frame.timeline.isRetired(cardGap), true);
  assert.equal(frame.timeline.isRetired(cardTail), true);
});

test('review r2-4: rewind to empty 1026 -> 0 retires evicted turn-only card m0001 in isRetired and subsequent projections', () => {
  const msgs = Array.from({ length: 1026 }, (_, i) => {
    const n = i + 1;
    const id = 'm' + String(n).padStart(4, '0');
    return { id, itemId: id, turnId: id, role: 'user', at: n * 10, turn: n, causalSeq: n };
  });
  const turnOnlyCard = { id: 'c-turn-m0001', turnId: 'm0001', at: 15, causalSeq: 1 };
  const frame = { causal: true, ready: true, authoritative: true, hasMore: false, history: 'A' };
  mergeConversationTimeline(msgs, [turnOnlyCard], frame);

  // Authoritative complete empty history replaces all 1026 turns.
  frame.history = 'B';
  assert.deepEqual(ids(mergeConversationTimeline([], [turnOnlyCard], frame)), []);
  assert.equal(frame.timeline.isRetired(turnOnlyCard), true);
  assert.deepEqual(ids(mergeConversationTimeline([], [turnOnlyCard], frame)), []);
});

test('review r3-2: transient error projection after 1026 -> 513 deep rewind never permanently retires surviving early card m0001', () => {
  const msgs = Array.from({ length: 1026 }, (_, i) => {
    const n = i + 1;
    const id = 'm' + String(n).padStart(4, '0');
    return { id, itemId: id, turnId: id, role: 'user', at: n * 10, turn: n, causalSeq: n };
  });
  const cardEarly = { id: 'cm0001', afterItemId: 'm0001', at: 15, causalSeq: 1 };
  const turnEarly = { id: 'tm0001', turnId: 'm0001', at: 16, causalSeq: 2 };
  const cardRemoved = { id: 'cm0700', afterItemId: 'm0700', at: 7005, causalSeq: 700 };
  const frame = { causal: true, ready: true, authoritative: true, hasMore: false, history: 'A' };
  mergeConversationTimeline(msgs, [cardEarly, turnEarly, cardRemoved], frame);

  // Authoritative complete deep rewind 1026 -> 513.
  frame.history = 'B';
  const surviving = msgs.slice(0, 513);
  const afterRewind = ids(mergeConversationTimeline(surviving, [cardEarly, turnEarly, cardRemoved], frame));
  assert.ok(afterRewind.includes('cm0001'));
  assert.ok(afterRewind.includes('tm0001'));
  assert.ok(!afterRewind.includes('cm0700'));

  // Transient error: true projection runs while liveAnchors is withheld; must NOT permanently retire surviving cards.
  mergeConversationTimeline(surviving, [cardEarly, turnEarly, cardRemoved], {
    timeline: frame.timeline, causal: true, ready: true, error: true, hasMore: false, history: 'B'
  });

  // Recovery projection + mergeFeedRows must still keep cm0001 and tm0001 while keeping cm0700 retired.
  const recovered = ids(mergeConversationTimeline(surviving, [cardEarly, turnEarly, cardRemoved], frame));
  assert.ok(recovered.includes('cm0001'), 'cm0001 must survive transient error projection after deep rewind');
  assert.ok(recovered.includes('tm0001'), 'tm0001 must survive transient error projection after deep rewind');
  assert.ok(!recovered.includes('cm0700'), 'removed card cm0700 must remain retired');
  assert.equal(frame.timeline.isRetired(cardEarly), false);
  assert.equal(frame.timeline.isRetired(turnEarly), false);
  assert.equal(frame.timeline.isRetired(cardRemoved), true);
  const merged = mergeFeedRows([], [
    { id: 'cm0001', kind: 'notice', after_item_id: 'm0001', causal_seq: 1, at: '2026-11-11T10:00:01Z' },
    { id: 'tm0001', kind: 'notice', turn_id: 'm0001', causal_seq: 2, at: '2026-11-11T10:00:02Z' },
    { id: 'cm0700', kind: 'notice', after_item_id: 'm0700', causal_seq: 700, at: '2026-11-11T10:07:00Z' }
  ], frame.timeline);
  assert.deepEqual(merged.map(r => r.id), ['cm0001', 'tm0001']);
});
