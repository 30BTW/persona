import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { stopClientTimers, waitForRequest } from './support/test-resources.mjs';
import { sideSessionPage } from './support/side-session-page.mjs';

const { HttpFailure } = await import('client-boundary:../platform/HubTransport');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile, ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ChatDraftStore, ChatOutboxEntry } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');
const Page = await sideSessionPage(Wire);
const drain = () => new Promise(resolve => setImmediate(resolve));
let serial = 0;

function sideSession(t) {
  const root = new ClientModel(), mounted = new Set();
  root.profile = new HubProfile('synthetic-side-' + (++serial));
  root.profile.manager = 'personal';
  const row = new ResourceRow('side-one', 'Side', 'session');
  row.machine = 'machine-one';
  row.session = row.id;
  row.raw = JSON.stringify({ capabilities: { read: true, send: true } });
  const entered = Promise.withResolvers(), http = Promise.withResolvers(), posts = [];
  const repo = new HubRepository({ managerId: 'personal', hubId: root.profile.id }, root.local, () => {
    for (const model of mounted) model.unresolvedWrites = repo.mutations.blocked();
  }, 'personal', {
    async request(path, method, body, op) {
      posts.push({ path, method, body: JSON.parse(body), op });
      entered.resolve(op);
      return JSON.stringify(await http.promise);
    }
  });
  // Each fold creates an independent model over the original store and repository.
  root.createSideOverlayModel = target => {
    const model = new ClientModel(root.local);
    model.profile = root.profile;
    model.selected = target;
    model.decisionReadyTarget = model.target();
    model.connected = true;
    model.canSend = () => true;
    model.loadChat = async () => {};
    model.repository = repo;
    model.unresolvedWrites = repo.mutations.blocked();
    mounted.add(model);
    return model;
  };
  const pages = [];
  const show = () => {
    const page = Object.assign(new Page(), { sideRow: row, parentModel: root });
    pages.push(page);
    page.aboutToAppear();
    return page;
  };
  t.after(() => {
    for (const page of pages) page.aboutToDisappear();
    for (const model of mounted) stopClientTimers(model);
    stopClientTimers(root);
  });
  const view = show();
  return { root, row, view, model: view.sideModel, show, repo, posts, entered, http, store: new ChatDraftStore(root.local) };
}

function type(view, text) {
  view.replyDraft = text;
  view.rememberDraft(view.currentDraftKey, text);
}

const echo = id => ({ id: 'item-one', seq: 1, role: 'user', kind: 'text', text: 'do the action', client_msg_id: id });

async function submit(fixture, text = 'do the action') {
  type(fixture.view, text);
  fixture.view.sendFollowUp();
  await drain();
  assert.equal(fixture.posts.length, 1, 'the actual side composer must submit once');
  return fixture.entered.promise;
}

for (const state of ['unknown', 'pending']) {
  test('B23 side ' + state + ' followed by its transcript echo cannot submit the same draft twice', async t => {
    const f = sideSession(t), id = await submit(f);
    f.http.resolve({ state });
    await drain();
    assert.equal(f.model.operationState, state);
    f.model.publishTranscript([echo('another-operation')], false);
    await drain();
    assert.equal(f.view.replyDraft, 'do the action');
    f.view.sendFollowUp();
    await drain();
    assert.equal(f.posts.length, 1);
    f.model.publishTranscript([echo(id)], false);
    await drain();
    assert.equal(f.repo.mutations.record(id)?.state, 'done');
    assert.deepEqual(await f.store.list(f.model.scope()), []);
    assert.equal(f.model.operationState, '');
    f.view.sendFollowUp();
    await drain();
    assert.equal(f.posts.length, 1, 'repeated submit cannot create a different operation for acknowledged text');
    assert.equal(f.view.replyDraft, '');
  });
}

for (const text of ['do the action', '  do the action  ']) {
  test('B23 side fold before direct ACK clears the remounted revision ' + JSON.stringify(text), async t => {
    const f = sideSession(t);
    await submit(f, text);
    f.view.aboutToDisappear();
    const remount = f.show();
    assert.equal(remount.replyDraft, text);
    f.http.resolve({ ok: true });
    await drain();
    const live = remount.replyDraft;
    remount.aboutToDisappear();
    assert.deepEqual([live, f.show().replyDraft], ['', ''], 'an acknowledged revision must retire on every mount');
    assert.equal(f.posts.length, 1);
  });
}

test('B23 side unknown recovered by a fresh model consumes only its original draft revision', async t => {
  const f = sideSession(t), id = await submit(f);
  f.http.resolve({ state: 'unknown' });
  await drain();
  f.view.aboutToDisappear();
  const next = f.show();
  await next.sideModel.restoreLocalDelivery();
  next.sideModel.publishTranscript([echo(id)], false);
  await drain();
  assert.equal(next.replyDraft, '');
  next.aboutToDisappear();
  assert.equal(f.show().replyDraft, '');
  assert.equal(f.posts.length, 1);
});

test('B23 side a late ACK preserves ABA edits while the newer operation can still settle', async t => {
  const f = sideSession(t), id = await submit(f);
  f.view.aboutToDisappear();
  const next = f.show();
  type(next, 'new work');
  type(next, 'do the action');
  f.http.resolve({ state: 'unknown' });
  await drain();
  await next.sideModel.restoreLocalDelivery();
  next.sideModel.publishTranscript([echo(id)], false);
  await drain();
  assert.equal(next.replyDraft, 'do the action', 'same text typed again is a new revision');
  next.sendFollowUp();
  await drain();
  assert.equal(f.posts.length, 2);
  const nextId = f.posts[1].op;
  assert.notEqual(nextId, id);
  next.sideModel.publishTranscript([echo(id)], false);
  await drain();
  assert.equal(next.replyDraft, 'do the action', 'repeating an old echo cannot erase the newer submission');
  next.sideModel.publishTranscript([{ ...echo(nextId), id: 'item-two', seq: 2 }], false);
  await drain();
  assert.equal(next.replyDraft, '');
});

test('B23 side restored outbox still recognizes an echo during ambiguous persistence', async t => {
  const { model, entered, http, store, posts } = sideSession(t);
  const sent = model.send(undefined, 'do the action');
  await waitForRequest(entered.promise, sent);
  const id = await entered.promise;
  await model.restoreLocalDelivery();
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
  model.publishTranscript([echo(id)], false);
  release.resolve();
  assert.equal(await sent, true, 'the tied echo arrived before the failure could publish');
  await drain();
  assert.equal(model.operationState, '');
  assert.equal(model.error, '');
  assert.deepEqual(await store.list(model.scope()), []);
  assert.deepEqual(model.unresolvedWrites, []);
  assert.equal(posts.length, 1);
});

test('B23 side restore reads each completed outbox row once and does not rewrite it', async t => {
  const { model, store } = sideSession(t);
  const count = 16;
  for (let i = 0; i < count; i++) {
    const entry = Object.assign(new ChatOutboxEntry(), {
      id: 'accepted-' + i, target: model.target(), revision: 'revision-' + i, text: 'saved', state: 'done'
    });
    await store.stage(model.scope(), entry);
  }
  const get = model.local.get.bind(model.local), put = model.local.put.bind(model.local);
  let reads = 0, writes = 0;
  model.local.get = async (key, ...args) => { if (key.startsWith('outbox:')) reads++; return get(key, ...args); };
  model.local.put = async (key, ...args) => { if (key.startsWith('outbox:')) writes++; return put(key, ...args); };
  await model.restoreLocalDelivery();
  assert.deepEqual({ reads, writes }, { reads: count + 1, writes: 0 }, 'one index read plus one read per row');
  assert.equal(model.messages.filter(m => m.id.startsWith('local:')).length, count);
});

test('B23 side direct ACK releases a restored in-flight row without discarding a newer edit', async t => {
  const f = sideSession(t);
  await submit(f);
  f.view.aboutToDisappear();
  const remount = f.show();
  await remount.sideModel.restoreLocalDelivery();
  assert.equal(remount.sideModel.operationState, 'pending');
  type(remount, 'next command');
  f.http.resolve({ state: 'done' });
  await drain();
  assert.equal(remount.replyDraft, 'next command');
  assert.equal(remount.sideModel.operationState, 'done', 'a retired model must release its restored pending bubble');
  remount.sendFollowUp();
  await drain();
  assert.deepEqual(f.posts.map(post => post.body.text), ['do the action', 'next command']);
});

test('B23 side explicit rejection releases a remounted pending indicator and retains the draft', async t => {
  const f = sideSession(t);
  await submit(f);
  f.view.aboutToDisappear();
  const remount = f.show();
  await remount.sideModel.restoreLocalDelivery();
  assert.equal(remount.sideModel.operationState, 'pending');
  f.http.reject(new HttpFailure(409, 'request_updated'));
  await drain();
  assert.equal(remount.replyDraft, 'do the action');
  assert.equal(remount.sideModel.operationState, 'failed');
  assert.equal(f.posts.length, 1);
});

test('B23 side terminal restoration repairs the original draft and attachments once without replaying the ACK', async t => {
  const { model, store, posts } = sideSession(t);
  const commits = [], previous = globalThis.clientAttachmentCommits;
  globalThis.clientAttachmentCommits = commits;
  t.after(() => { globalThis.clientAttachmentCommits = previous; });
  model.context = {};
  model.updateDraft('already delivered');
  await model.persistDraft();
  const target = model.target(), entry = Object.assign(new ChatOutboxEntry(), {
    id: 'accepted-attachment', target, revision: model.draftRevision, text: model.draft,
    state: 'done', attachmentSnapshot: 'attachment-transaction'
  });
  await store.stage(model.scope(), entry);
  const put = model.local.put.bind(model.local);
  let outboxWrites = 0;
  model.local.put = async (key, ...args) => {
    if (key.startsWith('outbox:')) outboxWrites++;
    return put(key, ...args);
  };
  await model.restoreLocalDelivery();
  await model.restoreLocalDelivery();
  assert.equal(commits.length, 1);
  assert.equal(model.draft, '');
  assert.equal((await store.read(target)).text, '');
  assert.equal((await store.list(model.scope()))[0].attachmentSnapshot, '');
  assert.equal(outboxWrites, 1, 'only the unfinished attachment commit requires a write');
  assert.equal(posts.length, 0);
});

test('B23 side identical row IDs in a different profile cannot inherit or submit a prior editor', async t => {
  const f = sideSession(t);
  type(f.view, 'for the original profile only');
  const original = f.root.profile;
  f.root.profile = new HubProfile('different-hub');
  f.root.profile.manager = original.manager;
  f.view.sideRowChanged();
  assert.equal(f.view.replyDraft, '');
  f.view.sendFollowUp();
  await drain();
  assert.equal(f.posts.length, 0);
  f.root.profile = original;
  f.view.sideRowChanged();
  assert.equal(f.view.replyDraft, 'for the original profile only');
});

test('B23 side removing a pairing invalidates even a retained draft for the same row and hub', async t => {
  const f = sideSession(t);
  type(f.view, 'old pairing');
  f.view.aboutToDisappear();
  const nextPairing = f.root.pairingRevision() + 1;
  f.root.pairingRevision = () => nextPairing;
  assert.equal(f.show().replyDraft, '');
  assert.equal(f.posts.length, 0);
});

test('B23 side isolates drafts across A/B switches and preserves newer draft across older ACK', async () => {
  const targetKey = row => JSON.stringify(['hub-ab:work', row.kind, row.machine, row.id]);
  const dA = Promise.withResolvers();
  const dispatched = [];
  const rowA = ResourceRow.from({ id: 'side-a', session_id: 'side-a' }, 'session');
  const rowB = ResourceRow.from({ id: 'side-b', session_id: 'side-b' }, 'session');
  const modelA = { target: () => targetKey(rowA), canCompose: () => true, operationState: '', key: 'a', send: async (_u, text) => { dispatched.push(['A', text]); return dA.promise; } };
  const modelB = { target: () => targetKey(rowB), canCompose: () => true, operationState: '', key: 'b', send: async (_u, text) => { dispatched.push(['B', text]); return true; } };
  const makeView = () => Object.assign(new Page(), {
    parentModel: {
      scope: () => 'hub-ab:work', target: targetKey, pairingRevision: () => 0,
      createSideOverlayModel: (target) => target.id === 'side-a' ? modelA : modelB,
      releaseSideOverlayModel() {}
    }
  });

  const view = makeView();
  view.sideRow = rowA;
  view.aboutToAppear();
  type(view, 'draft for A');
  view.sideRow = rowB;
  view.sideRowChanged();
  assert.equal(view.replyDraft, '', 'switching A -> B must not leak A draft into B');
  type(view, 'draft for B');
  view.sideRow = rowA;
  view.sideRowChanged();
  assert.equal(view.replyDraft, 'draft for A', 'switching back to A restores A draft');
  view.sendFollowUp();
  view.aboutToDisappear();

  const remountA = makeView();
  remountA.sideRow = rowA;
  remountA.aboutToAppear();
  assert.equal(remountA.replyDraft, 'draft for A');
  type(remountA, 'newer A2');
  dA.resolve(true);
  await drain();
  assert.equal(remountA.replyDraft, 'newer A2', 'older A1 ACK must never delete newer unsent draft A2');
  const secondPane = makeView();
  secondPane.sideRow = rowA;
  secondPane.aboutToAppear();
  assert.equal(secondPane.replyDraft, 'newer A2', 'a second mounted pane reflects the retained newer revision');
  remountA.aboutToDisappear();
  secondPane.aboutToDisappear();
  assert.deepEqual(dispatched, [['A', 'draft for A']]);
});

test('B23 side pre-dispatch abort after staging releases a remounted pending indicator', async t => {
  const f = sideSession(t);
  const stageGate = Promise.withResolvers();
  const stageEntered = Promise.withResolvers();
  const origPut = f.root.local.put.bind(f.root.local);
  let blockedOnce = false;
  f.root.local.put = async (key, value, ...args) => {
    const res = await origPut(key, value, ...args);
    if (!blockedOnce && key === 'outbox:' + f.model.scope()) {
      blockedOnce = true;
      stageEntered.resolve();
      await stageGate.promise;
    }
    return res;
  };
  type(f.view, 'staged then folded');
  f.view.sendFollowUp();
  await stageEntered.promise;
  // Unmount view1 while dispatchMessage is parked right after store.stage() writes the index.
  f.view.aboutToDisappear();
  const remount = f.show();
  stageGate.resolve();
  await remount.sideModel.restoreLocalDelivery();
  await drain();
  assert.equal(f.posts.length, 0, 'retired view must abort before dispatching HTTP');
  assert.notEqual(remount.sideModel.operationState, 'pending', 'remounted view must not stay stuck in pending after pre-dispatch abort');
  assert.equal(remount.replyDraft, 'staged then folded');
});

test('B23 side cross-window echo marks live delivery done while original persists unknown', async t => {
  const f = sideSession(t), id = await submit(f);
  const second = f.show();
  await second.sideModel.restoreLocalDelivery();
  const writing = Promise.withResolvers(), release = Promise.withResolvers();
  const origPut = f.root.local.put.bind(f.root.local);
  f.root.local.put = async (key, value, ...args) => {
    if (key === 'outbox:' + f.model.scope() + ':' + id && JSON.parse(value).state === 'unknown') {
      writing.resolve();
      await release.promise;
    }
    return origPut(key, value, ...args);
  };
  f.http.resolve({ state: 'unknown' });
  await writing.promise;
  second.sideModel.publishTranscript([echo(id)], false);
  await drain();
  release.resolve();
  await drain();
  assert.equal(f.view.replyDraft, '');
  assert.equal(second.replyDraft, '');
  assert.equal(f.model.operationState, 'done');
  assert.equal(second.sideModel.operationState, '');
  assert.equal(f.model.error, '');
  assert.deepEqual(await f.store.list(f.model.scope()), []);
});

test('B23 side late ACK retires draft under captured hub pairing even after profile switches', async t => {
  const f = sideSession(t);
  const hubA = f.root.profile;
  const hubB = new HubProfile('other-hub-' + (++serial));
  hubB.manager = 'personal';
  const basePairing = f.root.pairingRevision.bind(f.root);
  const pairingMap = new Map([[hubA.id, 3], [hubB.id, 0]]);
  f.root.pairingRevision = (id = f.root.profile.id) => pairingMap.get(id) ?? basePairing(id);
  f.view.sideRowChanged();
  f.view.sideModel.pairingRevision = (id = f.view.sideModel.profile.id) => pairingMap.get(id) ?? basePairing(id);
  await submit(f, 'hub A reply');
  // Switch view1's model profile to Hub B before Hub A's HTTP ACK settles.
  f.view.aboutToDisappear();
  f.model.profile = hubB;
  const remountA = f.show();
  assert.equal(remountA.replyDraft, 'hub A reply');
  f.http.resolve({ ok: true });
  await drain();
  assert.equal(remountA.replyDraft, '', 'captured Hub A pairing must retire Hub A draft despite model profile switch');
});

test('P1 #1: restore awaiting old completed row cleanup does not resurrect a pending row settled by 409', async t => {
  const f = sideSession(t);
  const commits = [], prevCommits = globalThis.clientAttachmentCommits, prevGate = globalThis.clientAttachmentCommitGate;
  globalThis.clientAttachmentCommits = commits;
  t.after(() => {
    globalThis.clientAttachmentCommits = prevCommits;
    globalThis.clientAttachmentCommitGate = prevGate;
  });

  // Seed an older completed row with an unfinished attachment snapshot so restoreOutbox awaits cleanup.
  const oldDone = Object.assign(new ChatOutboxEntry(), {
    id: 'old-done-cleanup',
    target: f.model.target(),
    revision: 'rev-old',
    text: 'older completed',
    state: 'done',
    attachmentSnapshot: 'pending-commit-snapshot'
  });
  await f.store.stage(f.model.scope(), oldDone);

  // Submit a new side reply and unmount to a replacement pane before HTTP settles.
  await submit(f, 'retryable after 409');
  f.view.aboutToDisappear();
  const remount = f.show();
  remount.sideModel.context = {};

  const gateEntered = Promise.withResolvers(), releaseGate = Promise.withResolvers();
  let gated = false;
  globalThis.clientAttachmentCommitGate = async () => {
    if (!gated) {
      gated = true;
      gateEntered.resolve();
      await releaseGate.promise;
    }
  };

  const restoring = remount.sideModel.restoreLocalDelivery();
  await gateEntered.promise;
  assert.equal(remount.sideModel.operationState, '', 'pending state has not been published yet during old-row cleanup');

  // HTTP 409 settles the pending row while remount's restoreOutbox is parked in old-row cleanup!
  f.http.reject(new HttpFailure(409, 'request_updated'));
  await drain();
  releaseGate.resolve();
  await restoring;
  await drain();

  assert.equal(remount.sideModel.operationState, 'failed', 'restore must re-read and never resurrect stale pending state');
  assert.equal(remount.replyDraft, 'retryable after 409');
  remount.sendFollowUp();
  await drain();
  assert.equal(f.posts.length, 2, 'remount must be able to retry immediately without remounting');
});

for (const mode of ['reconcileWrites', 'acknowledgeWrite']) {
  test('P1 #2: parent ' + mode + ' settling an unknown operation unblocks peer side pane without remount', async t => {
    const f = sideSession(t);
    let opStatus = 'failed';
    const baseTransportRequest = f.repo.transport.request.bind(f.repo.transport);
    f.repo.transport.request = async (path, method, body, op) => {
      if (method === 'GET' && path.startsWith('/api/v1/ops/')) {
        return JSON.stringify({ state: opStatus });
      }
      return baseTransportRequest(path, method, body, op);
    };
    f.root.repository = f.repo;
    f.root.connected = true;
    f.root.features = mode === 'reconcileWrites' ? ['client_ops'] : [];

    const opId = await submit(f, 'recover via parent');
    f.http.resolve({ state: 'unknown' });
    await drain();
    f.view.aboutToDisappear();

    const peer = f.show();
    await peer.sideModel.restoreLocalDelivery();
    assert.equal(peer.sideModel.operationState, 'unknown', 'peer side pane holds restored unknown operation');
    peer.sendFollowUp();
    await drain();
    assert.equal(f.posts.length, 1, 'peer side pane is blocked while operation is unknown');

    // Parent reconciles/checks the unknown operation without remounting or manually restoring the peer!
    if (mode === 'reconcileWrites') {
      await f.root.reconcileWrites();
    } else {
      await f.root.acknowledgeWrite(opId);
    }
    await drain();
    await drain();

    assert.equal(peer.sideModel.operationState, 'failed', 'peer side pane must unblock via settled notification');
    assert.equal(peer.replyDraft, 'recover via parent');
    peer.sendFollowUp();
    await drain();
    assert.equal(f.posts.length, 2, 'peer side pane must be able to submit retry immediately without remount');
  });
}

test('P1 #3: SideReplyDrafts uses true LRU so reopening and editing the oldest retained draft survives 65th draft', async () => {
  const { SideReplyDrafts } = await import('../entry/src/main/ets/core/SideReplyDrafts.ts');
  const drafts = new SideReplyDrafts();
  const keyFor = (i) => drafts.key(`["hub:m","session","mac","s-${i}"]`, 1);

  for (let i = 0; i < 64; i++) {
    const k = keyFor(i);
    const stop = drafts.observe(k, () => {}, () => {});
    drafts.edit(k, `draft-${i}`);
    stop();
  }

  // Reopen & edit the oldest retained draft (s-0), then close it.
  const k0 = keyFor(0);
  const stop0 = drafts.observe(k0, () => {}, () => {});
  drafts.edit(k0, 'edited-oldest');
  stop0();

  // Open, edit, and close a 65th draft (s-64): true LRU must evict s-1, NOT s-0!
  const k64 = keyFor(64);
  const stop64 = drafts.observe(k64, () => {}, () => {});
  drafts.edit(k64, 'draft-64');
  stop64();

  let read0 = '', read1 = '', read64 = '';
  drafts.observe(k0, (v) => { read0 = v; }, () => {})();
  drafts.observe(keyFor(1), (v) => { read1 = v; }, () => {})();
  drafts.observe(k64, (v) => { read64 = v; }, () => {})();
  assert.equal(read0, 'edited-oldest', 'recently edited oldest draft must survive 65th draft insertion');
  assert.equal(read1, '', 'true least-recently-used idle draft (s-1) should be evicted');
  assert.equal(read64, 'draft-64');

  // Reopening s-2 without editing also refreshes its recency, so s-65 evicts s-3 instead of s-2.
  const k2 = keyFor(2);
  drafts.observe(k2, () => {}, () => {})();
  const k65 = keyFor(65);
  const stop65 = drafts.observe(k65, () => {}, () => {});
  drafts.edit(k65, 'draft-65');
  stop65();

  let read2 = '', read3 = '';
  drafts.observe(k2, (v) => { read2 = v; }, () => {})();
  drafts.observe(keyFor(3), (v) => { read3 = v; }, () => {})();
  assert.equal(read2, 'draft-2', 'reopened draft must refresh LRU recency even without editing');
  assert.equal(read3, '', 'least-recently-used idle draft (s-3) should be evicted');
});

test('R2 P1 #1: restoreOutbox never publishes a stale pending snapshot after 8+ concurrent version bumps', async t => {
  const f = sideSession(t);
  const prevCommits = globalThis.clientAttachmentCommits, prevGate = globalThis.clientAttachmentCommitGate;
  globalThis.clientAttachmentCommits = [];
  t.after(() => {
    globalThis.clientAttachmentCommits = prevCommits;
    globalThis.clientAttachmentCommitGate = prevGate;
  });

  // Seed an older completed row with unfinished attachment cleanup so every pass hits the cleanup await.
  const oldDone = Object.assign(new ChatOutboxEntry(), {
    id: 'old-done-exhaust',
    target: f.model.target(),
    revision: 'rev-old-exhaust',
    text: 'older done',
    state: 'done',
    attachmentSnapshot: 'snap-exhaust'
  });
  await f.store.stage(f.model.scope(), oldDone);

  await submit(f, 'exhaustion guard');
  f.view.aboutToDisappear();
  const remount = f.show();
  remount.sideModel.context = {};

  // 7 unrelated same-scope bumps during store.list() exhaust passes 0..6, then on pass 7 (final pass)
  // a 409 settles the pending row during old-row cleanup: restoreOutbox MUST return without publishing stale pending!
  const origGet = f.root.local.get.bind(f.root.local);
  const scope = f.model.scope();
  const indexKey = 'outbox:' + scope;
  let listPasses = 0;
  f.root.local.get = async (key, ...args) => {
    const val = await origGet(key, ...args);
    if (!gated && key === indexKey) {
      listPasses++;
      if (listPasses <= 7) remount.sideModel.messaging.bumpOutboxVersion(scope);
    }
    return val;
  };
  const gateEntered = Promise.withResolvers(), releaseGate = Promise.withResolvers();
  let gated = false;
  globalThis.clientAttachmentCommitGate = async () => {
    if (!gated) {
      gated = true;
      gateEntered.resolve();
      await releaseGate.promise;
    }
  };

  const restoring = remount.sideModel.restoreLocalDelivery();
  await gateEntered.promise;
  f.http.reject(new HttpFailure(409, 'request_updated'));
  await drain();
  releaseGate.resolve();
  await restoring;

  assert.equal(listPasses, 8, 'restoreOutbox must run all 8 passes before bailing out on final-pass mismatch');
  assert.equal(remount.sideModel.operationState, '', 'final-pass cleanup mismatch must never publish a stale pending snapshot');
  assert.deepEqual(remount.sideModel.localMessages, [], 'final-pass cleanup mismatch must not write stale localMessages');

  // Once the burst subsides, a fresh restore publishes the authoritative failed state cleanly.
  await remount.sideModel.restoreLocalDelivery();
  assert.equal(remount.sideModel.operationState, 'failed');
});

test('R2 P1 #2: mid-flight edit on a sibling pane keeps draft.sending locked, preserves the edit after ACK, then allows sending', async t => {
  const f = sideSession(t);
  const sibling = f.show();
  type(f.view, 'first draft');
  f.view.sendFollowUp();
  await drain();
  assert.equal(f.posts.length, 1);
  assert.equal(sibling.replyDraft, 'first draft');

  // Sibling appends whitespace / edits while pane A's HTTP POST is still in flight.
  type(sibling, 'first draft ');
  sibling.sendFollowUp();
  assert.equal(sibling.sending, false, 'mid-flight edit must not clear draft.sending or allow sibling to enter sending=true');
  await drain();
  assert.equal(f.posts.length, 1, 'editing mid-flight must not clear draft.sending or allow a concurrent second POST');
  assert.equal(sibling.sideModel.error, '', 'blocked sibling submit must not hit store.stage pending_action');

  type(sibling, 'second draft after edit');
  sibling.sendFollowUp();
  assert.equal(sibling.sending, false, 'further mid-flight edits must still keep draft.sending locked');
  await drain();
  assert.equal(f.posts.length, 1, 'further mid-flight edits must still respect draft.sending lock');
  assert.equal(sibling.sideModel.error, '');

  // Pane A's POST succeeds: lock releases, sibling's newer draft is preserved, and sibling can now send!
  f.http.resolve({ ok: true });
  await drain();
  assert.equal(sibling.replyDraft, 'second draft after edit', 'ACK of earlier revision must preserve newer edited text');
  assert.equal(f.view.replyDraft, 'second draft after edit');

  sibling.sendFollowUp();
  await drain();
  assert.equal(f.posts.length, 2, 'after pane A finishes, draft.sending releases so sibling can send its new text');
  assert.equal(f.posts[1].body.text, 'second draft after edit');
});

test('ma-review P1: concurrent send staged during restoreOutbox old-row cleanup stays in localMessages with live identity', async t => {
  const f = sideSession(t);
  const prevCommits = globalThis.clientAttachmentCommits, prevGate = globalThis.clientAttachmentCommitGate;
  globalThis.clientAttachmentCommits = [];
  t.after(() => {
    globalThis.clientAttachmentCommits = prevCommits;
    globalThis.clientAttachmentCommitGate = prevGate;
  });

  // Seed an older completed row with unfinished attachment cleanup so restoreOutbox pauses mid-restore.
  const oldDone = Object.assign(new ChatOutboxEntry(), {
    id: 'old-done-before-send',
    target: f.model.target(),
    revision: 'rev-old-done',
    text: 'older completed',
    state: 'done',
    attachmentSnapshot: 'snap-old-done'
  });
  await f.store.stage(f.model.scope(), oldDone);
  f.model.context = {};

  const gateEntered = Promise.withResolvers(), releaseGate = Promise.withResolvers();
  let gated = false;
  globalThis.clientAttachmentCommitGate = async () => {
    if (!gated) {
      gated = true;
      gateEntered.resolve();
      await releaseGate.promise;
    }
  };

  // Start restoreOutbox and park inside old completed-row cleanup before localMessages is published.
  const restoring = f.model.restoreLocalDelivery();
  await gateEntered.promise;

  // While restoreOutbox is parked, user submits a new side reply (staging a fresh optimistic row!).
  const newOpId = await submit(f, 'staged during restore cleanup');
  const liveEntry = f.model.localMessages.find(e => e.id === newOpId);
  assert.ok(liveEntry, 'newly staged optimistic row must exist in localMessages immediately');
  assert.equal(f.model.operationState, 'pending');

  // Resume restoreOutbox: the version fence MUST detect the newly staged row and never overwrite it with stale entries.
  releaseGate.resolve();
  await restoring;
  await drain();

  const retained = f.model.localMessages.find(e => e.id === newOpId);
  assert.equal(retained, liveEntry, 'restoreOutbox must preserve exact live ChatOutboxEntry identity without flicker');
  assert.equal(f.model.operationState, 'pending', 'in-flight send must remain pending while HTTP is unresolved');
  assert.ok(f.model.messages.some(m => m.localOperation === newOpId && m.deliveryState === 'pending'),
    'optimistic message bubble must stay visible while POST is in flight');

  // Verify the preserved live identity still settles cleanly on an ambiguous HTTP + transcript echo race!
  f.http.resolve({ state: 'unknown' });
  await drain();
  assert.equal(f.model.operationState, 'unknown', 'failed/unknown receipt UI must stay bound to the staged send');
  f.model.publishTranscript([echo(newOpId)], false);
  await drain();
  assert.equal(f.view.replyDraft, '');
  assert.equal(f.model.operationState, 'done', 'only the older completed row remains once the new send echoes');
  assert.equal(f.model.localMessages.some(e => e.id === newOpId), false);
  assert.deepEqual((await f.store.list(f.model.scope())).filter(e => e.id === newOpId), []);
});
