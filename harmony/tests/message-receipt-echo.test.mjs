import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { stopClientTimers, waitForRequest } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ChatDraftStore } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');

function activeAgent(t, persisted) {
  const model = new ClientModel();
  t.after(() => stopClientTimers(model));
  model.profile = new HubProfile('synthetic-hub');
  model.profile.manager = 'personal';
  model.selected = new ResourceRow('chat-one', 'Chat', 'session');
  model.selected.machine = 'machine-one';
  model.selected.session = 'chat-one';
  model.decisionReadyTarget = model.target();
  model.connected = true;
  model.canSend = () => true;
  model.loadChat = async () => {}; // transcript deliveries are driven independently below
  if (persisted) model.local.data = new Map(persisted);
  else model.updateDraft('/compact keep the tests');
  const entered = Promise.withResolvers(), http = Promise.withResolvers(), posts = [];
  const repo = new HubRepository({ managerId: 'personal', hubId: model.profile.id }, model.local, () => {
    model.unresolvedWrites = repo.mutations.blocked();
  }, 'personal', {
    async request(path, method, body, op) {
      posts.push({ path, method, body: JSON.parse(body), op });
      entered.resolve(op);
      return JSON.stringify(await http.promise);
    }
  });
  model.repository = repo;
  return { model, repo, posts, entered, http, store: new ChatDraftStore(model.local) };
}

const compact = (id, seq = 2) => ({
  id: 'compact-notice', role: 'system', kind: 'notice', text: '压缩上下文', // i18n-ignore: Hub /compact notice fixture
  seq, client_msg_id: id
});
const optimisticIds = (model) => model.messages.filter(m => m.id.startsWith('local:')).map(m => m.id);
const drain = () => new Promise(resolve => setImmediate(resolve));

for (const state of ['done', 'pending', 'unknown']) {
  test('B23 /compact notice replaces exactly one ' + state + ' send in memory and durable storage', async t => {
    const { model, repo, posts, entered, http, store } = activeAgent(t);
    const sent = model.send();
    await waitForRequest(entered.promise, sent);
    const id = await entered.promise;
    http.resolve({ state });
    assert.equal(await sent, state === 'done');
    assert.equal(posts[0].body.client_msg_id, id);
    assert.equal((await store.list(model.scope()))[0]?.state, state);
    // A matching description, item ID or nested metadata is not a top-level authoritative tie.
    for (const unrelated of [compact('different-id'), { ...compact(''), id, metadata: { client_msg_id: id } }]) {
      model.publishTranscript([unrelated], false);
      await drain();
      assert.deepEqual(optimisticIds(model), ['local:' + id]);
    }
    const notice = compact(id.toUpperCase());
    model.publishTranscript([notice], false);
    await drain();
    assert.deepEqual(optimisticIds(model), [], 'authoritative notice must remove its optimistic bubble');
    const steps = model.messages.flatMap(row => row.work?.inspectionSteps || []);
    assert.deepEqual(steps.map(step => step.item?.id), [notice.id], 'the real transcript notice remains inspectable');
    assert.deepEqual(await store.list(model.scope()), [], 'the echo retires the persisted send too');
    assert.equal(repo.mutations.record(id)?.state, 'done');
    assert.deepEqual(model.unresolvedWrites.map(r => r.id), []);
    assert.equal(model.operationState, '');
    assert.ok(!['pending', 'result_unknown'].includes(model.error), 'no stale pending banner');
    model.publishTranscript([notice, { ...notice, id: 'another-part' }], false);
    await drain();
    await model.restoreLocalDelivery();
    model.publishTranscript([compact('')], false);
    assert.deepEqual(optimisticIds(model), [], 'reload without an ID cannot resurrect the copy');
    assert.equal(posts.length, 1);
  });
}

test('B23 exact system echo outranks a late ambiguous HTTP response without consuming a newer draft', async t => {
  const { model, repo, posts, entered, http, store } = activeAgent(t);
  const sent = model.send();
  await waitForRequest(entered.promise, sent);
  const id = await entered.promise;
  model.updateDraft('next message');
  model.publishTranscript([compact(id)], false);
  await drain();
  http.resolve({ state: 'unknown' });
  assert.equal(await sent, true, 'the earlier authoritative echo settles this operation');
  await drain();
  assert.equal(model.draft, 'next message');
  assert.equal(model.operationState, '', 'late response must not reintroduce an outbox state');
  assert.equal(repo.mutations.blocked().length, 0);
  assert.deepEqual(await store.list(model.scope()), []);
  assert.equal(posts.length, 1);
});

test('B23 send feedback uses the exact tie across roles and respects the pre-send sequence floor', async t => {
  const { model, entered, http } = activeAgent(t);
  model.publishTranscript([{ id: 'history', seq: 10, role: 'user', kind: 'text', text: 'prior' }], false);
  const sent = model.send();
  await waitForRequest(entered.promise, sent);
  const id = await entered.promise;
  http.resolve({ ok: true });
  assert.equal(await sent, true);
  const attempt = model.sendAttempts.get(model.target());
  model.publishTranscript([compact(id, 9), compact('other', 11)], false);
  assert.equal(attempt.echoSequence, -1);
  const notice = { ...compact(id.toUpperCase(), 12), text: 'Compacted context' };
  model.publishTranscript([notice], false);
  assert.equal(attempt.echoSequence, 12, 'the tagged non-user echo belongs to this send');
  assert.equal(model.sendFeedbackPhase(), 'processing');
  model.publishTranscript([notice, { id: 'answer', seq: 13, role: 'assistant', kind: 'text', text: 'ready' }], false);
  assert.equal(model.sendFeedbackPhase(), '');
});

test('B23 a matching ID outside this target cannot settle a send and unrelated statuses cannot clear it', async t => {
  const { model, entered, http, store } = activeAgent(t);
  const sent = model.send();
  await waitForRequest(entered.promise, sent);
  const id = await entered.promise;
  http.resolve({ state: 'unknown' });
  assert.equal(await sent, false);
  const original = model.selected;
  model.selected = new ResourceRow('chat-two', 'Chat two', 'session');
  model.publishTranscript([compact(id)], false);
  await drain();
  assert.deepEqual((await store.list(model.scope())).map(e => e.id), [id]);
  model.selected = original;
  await model.restoreLocalDelivery();
  await drain();
  assert.deepEqual(optimisticIds(model), ['local:' + id], 'the cached echo still belongs to chat-two');
  assert.equal(model.operationState, 'unknown');
  model.error = 'independent_failure';
  model.publishTranscript([{ ...compact(id), role: 'assistant', kind: 'text', text: 'rewritten' }], false);
  await drain();
  assert.deepEqual((await store.list(model.scope())).map(e => e.id), []);
  assert.equal(model.error, 'independent_failure');
});

for (const state of ['done', 'pending', 'unknown']) {
  test('B23 cold restart after ' + state + ' converges when transcript arrives before outbox restore', async t => {
    const first = activeAgent(t);
    const sent = first.model.send();
    await waitForRequest(first.entered.promise, sent);
    const id = await first.entered.promise;
    first.http.resolve({ state });
    assert.equal(await sent, state === 'done');

    // Carry only persisted bytes across the restart, not the old model, repository, or mutation journal.
    const { model, repo, store, posts } = activeAgent(t, first.model.local.data);
    await repo.mutations.load();
    model.unresolvedWrites = repo.mutations.blocked();
    assert.equal((await store.list(model.scope()))[0].state, state);
    assert.equal(model.unresolvedWrites.length, state === 'done' ? 0 : 1);
    model.publishTranscript([compact(id), { id: 'answer', seq: 3, role: 'assistant', kind: 'text', text: 'ready' }], false);
    await model.restoreLocalDelivery();
    await drain();
    assert.equal(model.sendFeedbackPhase(), '', 'a replayed answer cannot resurrect a processing indicator');
    assert.equal(model.operationState, '');
    assert.deepEqual(optimisticIds(model), []);
    assert.deepEqual(await store.list(model.scope()), []);
    assert.deepEqual(model.unresolvedWrites, []);
    assert.equal(repo.mutations.blocked().length, 0);
    assert.equal(posts.length, 0, 'cold recovery must never dispatch the command again');
  });
}

test('B23 repeated snapshots while cleanup is in flight retire only the matching target once', async t => {
  const { model, entered, http, store } = activeAgent(t);
  const sent = model.send();
  await waitForRequest(entered.promise, sent);
  const id = await entered.promise;
  http.resolve({ state: 'pending' });
  assert.equal(await sent, false);
  const other = new ResourceRow('chat-two', 'Chat two', 'session');
  const entry = model.localMessages.find(e => e.id === id);
  const neighbor = { ...entry, target: model.target(other) };
  model.localMessages.push(neighbor);
  const complete = model.completeLocalDelivery.bind(model);
  let completed = 0;
  model.completeLocalDelivery = (...args) => { completed++; return complete(...args); };
  model.publishTranscript([compact(id)], false);
  model.publishTranscript([compact(id), compact(id, 4)], false);
  await drain();
  assert.equal(completed, 1, 'no double attachment or draft settlement');
  assert.deepEqual(model.localMessages, [neighbor], 'same id in another target must survive');
  assert.equal(neighbor.state, 'pending');
  assert.deepEqual(await store.list(model.scope()), []);
});

test('B23 an echo during ambiguous outbox persistence wins over the stale failure handler', async t => {
  const { model, entered, http, store, posts } = activeAgent(t);
  const sent = model.send();
  await waitForRequest(entered.promise, sent);
  const id = await entered.promise;
  const writing = Promise.withResolvers(), release = Promise.withResolvers();
  const put = model.local.put.bind(model.local);
  model.local.put = async (key, value, ...args) => {
    if (key === 'outbox:' + model.scope() + ':' + id && JSON.parse(value).state === 'unknown') {
      writing.resolve();
      await release.promise;
    }
    await put(key, value, ...args);
  };
  http.resolve({ state: 'unknown' });
  await waitForRequest(writing.promise, sent);
  model.publishTranscript([compact(id)], false);
  release.resolve();
  assert.equal(await sent, true, 'the tied echo arrived before the failure could publish');
  await drain();
  assert.equal(model.operationState, '');
  assert.equal(model.error, '');
  assert.deepEqual(await store.list(model.scope()), []);
  assert.deepEqual(model.unresolvedWrites, []);
  assert.equal(posts.length, 1);
});
