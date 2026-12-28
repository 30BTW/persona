import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { liveConversation } from './support/live-conversation-host.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { publishConversationClear } from '../entry/src/main/ets/core/ConversationClear.ts';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  }
});
const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const floor = { clear_floor_seq: 100, clear_floor_at: '2026-11-11T10:00:01Z' };
const notice = (id, epoch, seq) => ({
  id, conversation: 'chat', manager: 'personal', kind: 'notice', body: { text: id },
  causal_epoch: epoch, causal_seq: seq, at: '2026-11-11T10:07:00Z'
});
const previous = notice('retired', 5, 50);
const live = notice('live', 6, 51);

async function fixture(t, tail) {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: Date.parse('2026-11-11T10:12:00Z') });
  const { view, model } = liveConversation(t, 'conversation');
  const feed = new AssistantFeedModel();
  t.after(() => feed.close());
  view.host.feed = () => feed;
  view.prefetchReplyCatalogPrices = () => {};
  const page = (items, boundary = floor) => ({
    items, plans: {}, task_cards: [], views: {}, view_actions: {}, view_blocks: [], next_cursor: '',
    ...boundary, ...(tail ? { pending_items: [], pending_cursor: '', older_cursor: '', watermark: '2026-11-11T10:05:00Z' } : {})
  });
  const requests = [];
  let response = page([previous], {}), pending = 0, peak = 0;
  model.repository = {
    async call(path) {
      if (!path.includes('/feed')) return {};
      requests.push(path);
      peak = Math.max(peak, ++pending);
      try { return await response; } finally { pending--; }
    }
  };
  if (tail) {
    model.mainId = 'chat';
    model.managers = [{ id: 'personal', feed_tail: true }];
  }
  model.connected = model.itemsAnchored = model.transcriptHistoryReady = true;
  await feed.open(model, model.selected);
  assert.deepEqual(feed.items.map(row => row.id), ['retired']);
  publishConversationClear(model.repository, model.target(), floor);
  response = page([]);
  await feed.refresh();
  requests.length = 0;
  const push = item => {
    const raw = JSON.stringify({ type: 'assistant_feed', conversation: 'chat', manager: 'personal', item });
    for (const listener of model.eventListeners) listener(raw, 'assistant_feed');
  };
  const tick = async ms => {
    t.mock.timers.tick(ms);
    await new Promise(setImmediate);
  };
  function confirm(expectedReads) {
    assert.deepEqual(feed.items.map(item => item.id), ['live'], 'the withheld card needs a head newer than its delivery');
    assert.equal(feed.feedWindow.needsHead, false);
    assert.equal(requests.length, expectedReads, 'one read per delivery batch, with no duplicate after the throttle');
    assert.equal(peak, 1, 'the follow-up cannot overlap its predecessor');
    assert.doesNotMatch(requests.at(-1), /[?&](since|cursor|older_cursor|pending_cursor)=/);
    if (tail) assert.match(requests.at(-1), /[?&]tail=40/);
    model.publishTranscript([{ id: 'next', role: 'user', kind: 'text', text: 'next', seq: 101,
      ts: '2026-11-11T10:06:00Z' }], false, true, false, 'after-clear');
    view.syncTimeline();
    assert.deepEqual(view.lines.filter(line => line.card).map(line => line.card.id), ['live']);
  }
  return { feed, push, tick, page, requests, respond: result => { response = result; }, confirm };
}

for (const tail of [false, true]) {
  const lane = tail ? 'tail' : 'legacy';

  for (const outcome of ['empty', 'failure']) {
    test('R47 ' + lane + ' joining a pre-event read that ends in ' + outcome + ' preserves one trailing confirmation', async t => {
      const f = await fixture(t, tail);
      const barrier = Promise.withResolvers();
      f.respond(barrier.promise);
      const reading = f.feed.refresh();
      f.push(live);
      f.push(live);
      assert.deepEqual(f.feed.items, [], 'an ambiguous event cannot be applied before confirmation');
      await f.tick(200);
      const joined = [f.feed.refresh(), f.feed.refresh(true), f.feed.refresh()];
      assert.equal(f.requests.length, 1);
      f.respond(f.page([live]));
      if (outcome === 'failure') barrier.reject(new Error('offline'));
      else barrier.resolve(f.page([]));
      await Promise.all([reading, ...joined]);
      await f.tick(199);
      assert.equal(f.requests.length, 1, 'preserve the coalescing window');
      await f.tick(1);
      await f.tick(15000);
      f.confirm(2);
    });
  }

  test('R47 ' + lane + ' an actual event-driven refresh consumes the scheduled read', async t => {
    const f = await fixture(t, tail);
    f.push(live);
    await f.tick(200);
    f.respond(f.page([live]));
    await f.feed.refresh(true);
    await f.tick(400);
    await f.tick(15000);
    f.confirm(1);
  });

  test('R47 ' + lane + ' an expired timer waits for the in-flight read, and closing discards the next delivery', async t => {
    const f = await fixture(t, tail);
    const barrier = Promise.withResolvers();
    f.respond(barrier.promise);
    const reading = f.feed.refresh();
    f.push(live);
    await f.tick(500);
    const joined = f.feed.refresh();
    f.push(live);
    await f.tick(2200);
    assert.equal(f.requests.length, 1);
    f.respond(f.page([live]));
    barrier.resolve(f.page([]));
    await Promise.all([reading, joined]);
    await f.tick(2000);
    await f.tick(15000);
    f.confirm(2);
    f.push(notice('later', 6, 52));
    f.feed.close();
    await f.tick(15000);
    assert.deepEqual(f.feed.items, []);
    assert.equal(f.requests.length, 2);
  });

  test('R47 ' + lane + ' a pending todo cooldown cannot delay a new feed confirmation for ten seconds', async t => {
    const f = await fixture(t, tail);
    f.respond(f.page([live]));
    await f.feed.refresh();
    assert.equal(f.feed.todosReady, true);
    const task = { ...notice('task', 6, 52), kind: 'todo' };
    f.push(task);
    f.respond(f.page([live, task]));
    await f.tick(400);
    const before = f.requests.length;
    f.push({ id: 'urgent', conversation: 'chat', manager: 'personal', kind: 'notice', body: { text: 'pending' } });
    assert.equal(f.feed.feedWindow.needsHead, true);
    f.respond(f.page([live, task, notice('urgent', 6, 53)]));
    await f.tick(1500);
    assert.equal(f.requests.length, before + 1, 'a mandatory fresh head must run within the feed throttle');
    assert.ok(f.feed.items.some(item => item.id === 'urgent'));
    assert.equal(f.feed.feedWindow.needsHead, false);
    await f.tick(8400);
    assert.equal(f.requests.length, before + 2, 'todo refresh still settles once its own cooldown expires');
    await f.tick(20000);
    assert.equal(f.requests.length, before + 2);
  });

  test('R47 ' + lane + ' closing while a timer waits for the old response discards its pending confirmation', async t => {
    const f = await fixture(t, tail);
    const barrier = Promise.withResolvers();
    f.respond(barrier.promise);
    const reading = f.feed.refresh();
    f.push(live);
    await f.tick(500);
    f.feed.close();
    barrier.resolve(f.page([live]));
    await reading;
    await f.tick(15000);
    assert.deepEqual(f.feed.items, []);
    assert.equal(f.requests.length, 1);
  });

  test('R47 ' + lane + ' a confirmation in flight cannot acknowledge a second delivery it predates', async t => {
    const f = await fixture(t, tail);
    const next = notice('next', 6, 52);
    const barrier = Promise.withResolvers();
    f.push(live);
    f.respond(barrier.promise);
    const firstHead = f.feed.refresh();
    f.push(next);
    await f.tick(200);
    const joined = f.feed.refresh();
    f.respond(f.page([live, next]));
    barrier.resolve(f.page([live]));
    await Promise.all([firstHead, joined]);
    assert.deepEqual(f.feed.items.map(item => item.id), ['live']);
    assert.equal(f.feed.feedWindow.needsHead, true);
    await f.tick(200);
    await f.tick(15000);
    assert.deepEqual(f.feed.items.map(item => item.id).sort(), ['live', 'next']);
    assert.equal(f.feed.feedWindow.needsHead, false);
    assert.equal(f.requests.length, 2);
    assert.doesNotMatch(f.requests.at(-1), /[?&](since|cursor|older_cursor|pending_cursor)=/);
  });

  for (const timerExpiredDuringFlight of [false, true]) {
    test('R47 ' + lane + ' review P1-7: first-page clear advance preserves queued refresh (expired=' + timerExpiredDuringFlight + ')', async t => {
      t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: Date.parse('2026-11-11T10:12:00Z') });
      const { view, model } = liveConversation(t, 'conversation');
      const freshFeed = new AssistantFeedModel();
      t.after(() => freshFeed.close());
      view.host.feed = () => freshFeed;
      view.prefetchReplyCatalogPrices = () => {};
      const makePage = (items, boundary = floor) => ({
        items, plans: {}, task_cards: [], views: {}, view_actions: {}, view_blocks: [], next_cursor: '',
        ...boundary, ...(tail ? { pending_items: [], pending_cursor: '', older_cursor: '', watermark: '2026-11-11T10:05:00Z' } : {})
      });
      const calls = [];
      const barrier = Promise.withResolvers();
      let nextResponse = makePage([live], floor);
      model.repository = {
        async call(path) {
          if (!path.includes('/feed')) return {};
          calls.push(path);
          if (calls.length === 1) return barrier.promise;
          return nextResponse;
        }
      };
      if (tail) {
        model.mainId = 'chat';
        model.managers = [{ id: 'personal', feed_tail: true }];
      }
      model.connected = model.itemsAnchored = model.transcriptHistoryReady = true;
      const tick = async ms => { t.mock.timers.tick(ms); await new Promise(setImmediate); };
      const opening = freshFeed.open(model, model.selected);
      assert.equal(calls.length, 1);
      // Push a WS event while initial GET (pageRead === 1) is still in flight.
      const pushed = notice('raced-after-open', 6, 55);
      const raw = JSON.stringify({ type: 'assistant_feed', conversation: 'chat', manager: 'personal', item: pushed });
      for (const listener of model.eventListeners) listener(raw, 'assistant_feed');
      if (timerExpiredDuringFlight) {
        await tick(2000); // Fires timer while flight is active -> sets refreshAfterFlight.
        assert.equal(calls.length, 1);
      } else {
        await tick(100); // Keeps eventRefreshTimer armed across first-page advanceWindow.
      }
      nextResponse = makePage([live, pushed], floor);
      barrier.resolve(makePage([live], floor));
      await opening;
      await tick(2500);
      await tick(2500);
      assert.equal(calls.length, 2, 'first-page clear must not discard queued trailing refresh');
      assert.deepEqual(freshFeed.items.map(r => r.id).sort(), ['live', 'raced-after-open']);
    });
  }
}
