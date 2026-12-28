import './support/client-model-host.mjs';
import { readFileSync } from 'node:fs';

import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers } from './support/test-resources.mjs';

// Keep the actual transcript reader, reducer, and connection controller. Substitute only
// the platform services, storage, and the connection to the computer.
registerHooks({
  resolve(specifier, context, next) {
    const parent = context.parentURL;
    if (parent?.endsWith('/ClientConnectionController.ets') && specifier === './ChatAttachments')
      return resolveArkTSImport(specifier, parent);
    if (parent?.endsWith('/ChatAttachments.ets')) {
      if (specifier.startsWith('../core/') || specifier === './Wire') return resolveArkTSImport(specifier, parent);
      return {url: 'r07:attachment-platform', shortCircuit: true};
    }
    if (parent?.endsWith('/ClientModel.ets') && specifier === './TranscriptModel' ||
        /\/(TranscriptModel|InteractionHistory|AssistantFeed|AssistantFeedActions|AssistantPlanController|AssistantTodoController|BriefRowActions|AssistantReceipt|TaskRouteCompat|TodoDomainRead)\.ets$/.test(parent) && specifier.startsWith('.')) {
      if (specifier === '../platform/LocalStore') return { url: 'client-boundary:' + specifier, shortCircuit: true };
      return resolveArkTSImport(specifier, parent);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'r07:attachment-platform') return {format: 'module', shortCircuit: true, source: `
      export const fileIo = {
        statSync() {return {size: 2};},
        async stat() {return {size: 2};},
        async mkdir() {},
        unlinkSync(path) {globalThis.r07Files.delete(path);},
        async unlink(path) {globalThis.r07Files.delete(path);}
      };
      export const common = {}, wantConstant = {}, util = {}, dataSharePredicates = {}, fileUri = {}, picker = {};
      export const image = {}, photoAccessHelper = {}, tr = key => key;
      export class HttpFailure extends Error {}
      export class DraftForwardImage {}
      export class LocalStore {
        async open() {} async close() {} revision(){ return 0; } accepts(){ return true; }
        async get(key) {return globalThis.r07Attachments.get(key) || '';}
        async remove(key) {globalThis.r07Attachments.delete(key);}
        async put(key,value) {globalThis.r07Attachments.set(key,value);}
      }`};
    return next(url, context);
  }
});

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile, ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');

function clientFixture(t, local) {
  const model = new ClientModel(local);
  const profile = new HubProfile('fixture', 'Workspace', 'https://primary.example.com/');
  profile.hubId = profile.id;
  profile.manager = 'work';
  model.profile = profile;
  model.profiles = [profile];
  model.ready = true;
  t.after(() => stopClientTimers(model));
  return model;
}

const settle = () => new Promise(resolve => setImmediate(resolve));
const item = seq => ({ id: seq + '#0', seq, kind: 'text', role: seq === 1 ? 'user' : 'assistant', text: 'line ' + seq });
const { feedMemoryCacheFor } = await import('../entry/src/main/ets/core/FeedCacheSync.ts');

function conversation(client, id = 'a', machine = 'host') {
  return Object.assign(new ResourceRow(id, id, 'conversation'), {
    group: client.profile.id, manager: client.profile.manager, machine, session: id
  });
}

function bindDeleteEvents(root) {
  const deletedNotices = [];
  const source = readFileSync(new URL('../entry/src/main/ets/pages/IndexRouteHelpers.ets', import.meta.url), 'utf8');
  const start = source.indexOf('export function bindIndexDeviceAndUrgentCalls(');
  const body = stripTypeScriptTypes(source.slice(start + 7, source.indexOf('\n}', start) + 2));
  const bind = new Function('Wire', 'deviceFeatures', 'urgentCallCenter', body + '\nreturn bindIndexDeviceAndUrgentCalls')(
    Wire, {setVoiceCallSessionHooks() {}}, {bind() {}, async refreshLiveCalls() {}});
  bind({getHostContext() {}}, root, () => {}, id => deletedNotices.push(id));
  return deletedNotices;
}

async function fixture(t, detached = false) {
  const root = clientFixture(t);
  const owner = detached ? clientFixture(t, root.local) : root;
  if (detached) {
    owner.detached = true;
    owner.directoryParent = root;
    owner.profile.id = owner.profile.hubId = 'remote';
    root.profiles = [root.profile, owner.profile];
    root.views.set(JSON.stringify([owner.profile.id, owner.profile.manager]), owner);
  }
  const a = conversation(owner), b = conversation(owner, 'b');
  const deletion = Promise.withResolvers();
  const reads = [], destinations = [];
  const sockets = new Map();
  async function connect(client) {
    const generation = client.connectionGeneration(), scope = client.scope();
    const transport = {async connect(frame, status) { sockets.set(client, frame); status('ready'); }, send() {return true;}, close() {}};
    client.repository = {
      transport,
      async decisions() { return []; },
      async deleteAssistantConversation() { return deletion.promise; },
      async call(path) {
        if (path === '/api/v1/assistant') { destinations.push(client.profile.id); return {}; }
        if (path.includes('/sessions/') && path.includes('/items?')) {
          reads.push(path);
          return {items: [item(1)], history: 'h1', from_seq: 0, to_seq: 1, has_more: false};
        }
        return {};
      }
    };
    await client.connection.connectHubSocket(transport, client.profile.hubId, () => client.owns(generation, scope), undefined, assert.fail);
  }
  root.listResources = () => {};
  await connect(root);
  if (detached) await connect(owner);
  owner.selected = a;
  owner.conversations = [a, b];
  await owner.showConversation(a);
  assert.equal(owner.transcript.history(), 'h1');
  const deletedNotices = bindDeleteEvents(root);
  const frame = JSON.stringify({type: 'conversation_deleted', machine_id: a.machine, session_id: a.session});
  const notify = (client = owner) => sockets.get(client)(frame);
  const clean = async () => {
    await Promise.allSettled([...owner.connection.chatPurges.values()]);
    await settle();
  };
  t.after(async () => {
    await owner.background(true);
    if (detached) await root.background(true);
  });
  return {root, owner, a, b, reads, deletedNotices, destinations, notify, clean, sockets, connect, frame, deletion};
}

for (const localCommand of [true, false]) {
  test('R07 detached detail closes once on ' + (localCommand ? 'a socket result preceding DELETE completion' : 'remote deletion'), async t => {
    const f = await fixture(t, true);
    const command = localCommand ? f.owner.deleteAssistantConversation(f.a) : undefined;
    f.notify();
    f.notify();
    f.deletion.resolve({deleted: true});
    const res = command ? await command : undefined;
    await f.clean();
    assert.equal(f.owner.transcript === undefined, true);
    assert.equal(res, undefined, 'duplicate DELETE completion must not re-dispatch route notice');
    assert.deepEqual(f.deletedNotices, ['a']);
    assert.equal(Wire.bool(f.owner.selected.readData(), 'deleted'), true);
    assert.equal(Wire.text(f.owner.selected.readData(), 'previousKey'), f.a.key());
  });
}

test('R07 deleting a hidden conversation does not emit a conversation_deleted route notice', async t => {
  const f = await fixture(t);
  f.owner.hideConversation();
  f.notify();
  await f.clean();
  assert.deepEqual(f.deletedNotices, []);
  assert.deepEqual(f.owner.conversations.map(row => row.id), ['b']);
});

test('R07 deleting a hidden root cannot displace a visible same-id conversation on another Hub', async t => {
  const f = await fixture(t, true);
  const rootRow = conversation(f.root);
  f.root.selected = rootRow;
  f.root.conversations = [rootRow];
  f.root.hideConversation();
  f.notify(f.root);
  await f.clean();
  assert.deepEqual([f.deletedNotices, f.owner.selected.key()], [[], f.a.key()]);
  assert.equal(f.owner.transcript !== undefined, true);
});

test('R07 only the current socket may release the detached route across reconnect', async t => {
  const f = await fixture(t, true);
  const stale = f.sockets.get(f.owner);
  f.owner.advanceConnection();
  await f.connect(f.owner);
  stale(f.frame);
  assert.equal(f.owner.selected.id, 'a');
  assert.deepEqual(f.deletedNotices, []);
  f.notify();
  await f.clean();
  assert.equal(f.owner.transcript === undefined, true);
  assert.deepEqual(f.deletedNotices, ['a']);
});

async function saveCurrent(f) {
  const {owner, a, b} = f;
  const backing = Object.assign(new ResourceRow('a', 'A', 'session'), {
    machine: a.machine, session: a.id, manager: a.manager, raw: JSON.stringify({assistant: true})
  });
  await owner.queueDraftStore().saveSessionSnapshot(owner.scope(), [backing], [a, b], [], () => true);
}

async function restored(t, owner) {
  const fresh = clientFixture(t, owner.local);
  fresh.profile = owner.profile.clone();
  await fresh.restoreSnapshot(fresh.connectionGeneration(), fresh.scope());
  return [fresh.conversations.map(row => row.id), fresh.sessions.map(row => row.id)];
}

test('R07 committed deletion writes through the directory throttle and survives a cold restart', async t => {
  const f = await fixture(t);
  await saveCurrent(f);
  f.owner.sessionStore.lastSnapshotSaveAt = Date.now();
  f.notify();
  await f.clean();
  assert.deepEqual(await restored(t, f.owner), [['b'], []]);
});

test('R07 a directory store already awaiting its write cannot overwrite the committed deletion', async t => {
  const f = await fixture(t);
  const db = f.owner.local, entered = Promise.withResolvers(), release = Promise.withResolvers();
  const put = db.put.bind(db);
  let first = true;
  db.put = async (key, ...args) => {
    if (first && key === 'snapshot:' + f.owner.scope()) {
      first = false;
      entered.resolve();
      await release.promise;
    }
    return put(key, ...args);
  };
  const older = saveCurrent(f);
  await entered.promise;
  f.notify();
  release.resolve();
  await older;
  await f.clean();
  assert.deepEqual(await restored(t, f.owner), [['b'], []]);
});

test('R07 a snapshot restore already in flight cannot reinsert a newly deleted row', async t => {
  const f = await fixture(t);
  await saveCurrent(f);
  const db = f.owner.local, entered = Promise.withResolvers(), release = Promise.withResolvers();
  const get = db.get.bind(db);
  let first = true;
  db.get = async key => {
    const data = await get(key);
    if (first && key === 'snapshot:' + f.owner.scope()) {
      first = false;
      entered.resolve();
      await release.promise;
    }
    return data;
  };
  const reading = f.owner.restoreSnapshot(f.owner.connectionGeneration(), f.owner.scope());
  await entered.promise;
  f.notify();
  release.resolve();
  await reading;
  await f.clean();
  assert.deepEqual(f.owner.conversations.map(row => row.id), ['b']);
});

test('R07 FeedCacheSync retireWrites revokes unstarted writers and drains in-flight puts before purge', async t => {
  const f = await fixture(t);
  const db = f.owner.local, target = f.owner.target();
  const cache = feedMemoryCacheFor(db);
  const unstarted = cache.beginWrite(target);
  const inFlight = cache.beginWrite(target);
  const gate = Promise.withResolvers();
  let putRan = false;
  const submitted = inFlight.submit(async () => {
    await gate.promise;
    await db.put('transcript:' + target, JSON.stringify({history: 'stale', items: [item(1)]}));
    putRan = true;
  });
  await f.owner.select(f.b, false);
  f.notify();
  await settle();
  assert.equal(unstarted.live, false, 'deletion must revoke unstarted writers before they submit');
  let lateCalled = false;
  await unstarted.submit(async () => { lateCalled = true; });
  assert.equal(lateCalled, false);
  gate.resolve();
  await submitted;
  await f.clean();
  assert.equal(putRan, true);
  assert.deepEqual([await db.get('transcript:' + target), cache.get(target)], ['', undefined]);
});

test('R07 deleting the destination during outgoing draft persistence cancels selection and transcript load', async t => {
  const f = await fixture(t);
  await f.owner.select(f.b, false);
  const offset = f.reads.length;
  const persist = f.owner.persistDraft.bind(f.owner);
  const gate = Promise.withResolvers();
  f.owner.persistDraft = () => gate.promise;
  const opening = f.owner.select(f.a);
  f.notify();
  await f.clean();
  f.owner.persistDraft = persist;
  gate.resolve();
  await opening;
  assert.deepEqual([f.owner.selected.id, f.reads.slice(offset)], ['b', []]);
});

test('R07 a successful side-window deletion retires the parent reader without waiting for a separate push', async t => {
  const f = await fixture(t);
  const side = f.owner.createSideOverlayModel(f.a);
  t.after(() => f.owner.releaseSideOverlayModel(side));
  await settle();
  assert.equal(side.selected.id, 'a');
  const pending = side.deleteAssistantConversation(f.a);
  f.deletion.resolve({deleted: true});
  await pending;
  await f.clean();
  assert.equal(side.transcript === undefined, true, 'the side window must release its reader');
  assert.equal(f.owner.transcript === undefined, true, 'the owning window must release the same target');
  assert.deepEqual(f.owner.conversations.map(row => row.id), ['b']);
  assert.deepEqual(f.deletedNotices, ['a']);
});

test('R07 a failed directory purge fails closed and cannot be reported as a locally completed DELETE', async t => {
  const f = await fixture(t);
  await saveCurrent(f);
  const db = f.owner.local;
  const before = db.put.bind(db), remove = db.remove.bind(db);
  db.put = async (key, ...args) => {
    if (key.startsWith('snapshot:')) throw new Error('unwritable');
    await before(key, ...args);
  };
  db.remove = async (key, ...args) => {
    if (key.startsWith('snapshot:')) throw new Error('unwritable');
    await remove(key, ...args);
  };
  const pending = f.owner.deleteAssistantConversation(f.a);
  f.deletion.resolve({deleted: true});
  const result = await pending.then(value => ({value}), error => ({error: error.message}));
  assert.equal(result.error, 'cache_unavailable');
  assert.equal(f.owner.transcript === undefined, true);
  assert.deepEqual(f.owner.conversations.map(row => row.id), ['b']);
});

test('R07 a take-back already dispatched before deletion cannot reinsert a receipt after the purge', async t => {
  const f = await fixture(t);
  const target = f.owner.target(), gate = Promise.withResolvers(), entered = Promise.withResolvers();
  const taking = f.owner.queueDraftStore().takeBackQueued(f.owner.scope(), target, async () => {
    entered.resolve();
    return gate.promise;
  });
  await entered.promise;
  f.notify();
  await f.clean();
  gate.resolve({text: 'retired draft', images: []});
  await taking.catch(error => assert.equal(error.message, 'scope_retired'));
  assert.equal(await f.owner.local.get('draftmedia:' + target + ':takeback'), '');
});

test('R07 deletion drops an already durable take-back receipt including its image chunks', async t => {
  const f = await fixture(t);
  const target = f.owner.target();
  const photo = {id: '12345678-1234-1234-1234-123456789abc', mime: 'image/png', data: 'eA=='};
  await f.owner.queueDraftStore().takeBackQueued(f.owner.scope(), target, async () => ({text: 'old', images: [photo]}));
  assert.ok(await f.owner.local.get('draftmedia:' + target + ':takeback'));
  f.notify();
  await f.clean();
  assert.deepEqual(await f.owner.local.keys('draftmedia:' + target + ':'), []);
});

test('R07 an inactive assistant session alias is purged while an unrelated Agent remains readable', async t => {
  const f = await fixture(t);
  const alias = ResourceRow.from({assistant: true, machine_id: 'host', session_id: 'a', manager: 'work'}, 'session');
  const agent = ResourceRow.from({machine_id: 'other', session_id: 'a', manager: 'work'}, 'session');
  f.owner.sessions = [alias, agent];
  const keys = [f.owner.target(alias), f.owner.target(agent)];
  for (const key of keys) {
    await f.owner.queueDraftStore().save(key, {text: 'persisted', context: '', revision: 'v1'});
    await f.owner.local.put('transcript:' + key, 'history');
  }
  await f.owner.select(f.b, false);
  f.notify();
  await f.clean();
  const values = [];
  for (const key of keys) values.push([(await f.owner.queueDraftStore().read(key)).text, await f.owner.local.get('transcript:' + key)]);
  assert.deepEqual(values, [['', ''], ['persisted', 'history']]);
});

test('R07 a separate attachment database cannot reopen old files after target deletion', async t => {
  const {ChatAttachments} = await import('../entry/src/main/ets/models/ChatAttachments.ets');
  const f = await fixture(t);
  const ctx = {filesDir: '/test'};
  f.owner.context = ctx;
  const id = '12345678-1234-1234-1234-123456789abc', localPath = ctx.filesDir + '/chat-attachments/' + id + '.txt';
  const target = JSON.stringify([f.owner.profile.hubId, 'work', 'host', 'a']);
  const attachment = {id, kind: 'file', name: 'item.txt', localPath, revision: 1, status: 'selected', size: 2};
  globalThis.r07Files = new Set([localPath]);
  globalThis.r07Attachments = new Map([['attachments:' + target, JSON.stringify({target, attachments: [attachment]})]]);
  const original = new ChatAttachments();
  await original.open(f.owner, ctx, f.a);
  assert.equal(original.attachments.length, 1);
  f.notify();
  await original.close();
  await f.clean();
  const fresh = conversation(f.owner);
  f.owner.conversations = [fresh];
  await f.owner.select(fresh);
  const reopened = new ChatAttachments();
  await reopened.open(f.owner, ctx, fresh);
  t.after(() => reopened.close());
  assert.deepEqual([reopened.attachments.length, globalThis.r07Files.size, globalThis.r07Attachments.size], [0, 0, 0]);
});

test('R07 deletion during async destination draft read cannot restore deleted draft text into memory', async t => {
  const f = await fixture(t);
  const targetA = f.owner.target(f.a);
  await f.owner.queueDraftStore().save(targetA, { text: 'secret deleted draft', context: '', revision: 'rev-a' });
  await f.owner.select(f.b, false);
  const offset = f.reads.length;
  const db = f.owner.local;
  const origGet = db.get.bind(db);
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  let blockedOnce = false;
  db.get = async key => {
    const val = await origGet(key);
    if (!blockedOnce && key === 'draft:' + targetA) {
      blockedOnce = true;
      entered.resolve();
      await release.promise;
    }
    return val;
  };
  const selecting = f.owner.select(f.a);
  await entered.promise;
  f.notify();
  db.get = origGet;
  release.resolve();
  await selecting;
  await f.clean();
  assert.equal(f.owner.draft, '', 'deleted draft must never be restored after async read resolves');
  assert.equal(f.owner.draftLoading, false);
  assert.equal(f.owner.transcript === undefined, true);
  assert.deepEqual(f.reads.slice(offset), [], 'no transcript GET may run after deletion during draft read');
});

test('R07 indexed deletion tombstones filter and prune 400 rows in linear time without quadratic scans', async t => {
  const f = await fixture(t);
  const N = 400;
  const convs = [], sessions = [];
  for (let i = 0; i < N; i++) {
    const cid = 'c-' + i;
    convs.push(conversation(f.owner, cid));
    sessions.push(ResourceRow.from({ assistant: true, machine_id: 'host', session_id: cid, manager: 'work' }, 'session'));
  }
  f.owner.conversations = convs;
  f.owner.sessions = sessions;
  for (let i = 0; i < N; i += 2) {
    assert.equal(f.owner.sessionStore.removeConversation('c-' + i, 'host', 'c-' + i), true);
  }
  assert.equal(f.owner.conversations.length, N / 2);
  assert.equal(f.owner.sessions.length, N / 2);
  // Stale roster still listing deleted rows stays filtered via O(T+N) lookup, then clean roster prunes tombstones.
  const staleAssistant = {
    machine_id: 'host',
    conversations: convs.map(r => ({ id: r.id, session_id: r.session, machine_id: 'host' }))
  };
  const ids = f.owner.sessionStore.deletedConversationIds(staleAssistant);
  assert.equal(ids.size, N / 2);
  const filteredSessions = f.owner.sessionStore.withoutDeletedSessions(sessions, ids);
  assert.equal(filteredSessions.length, N / 2);
  f.owner.sessionStore.reconcileDeletedConversations(f.owner.sessionStore.deletionEpoch, f.owner.sessions, f.owner.conversations);
  assert.equal(f.owner.sessionStore.deletedConversationTombstones.size, 0);
});

test('R07 landAssistantSnapshot builds deletion matcher once for 400 rows and deletedConversationIds resolves 400 shared-ID machines in O(1)', async t => {
  const f = await fixture(t);
  const store = f.owner.sessionStore;
  const N = 400;

  // Path 5a: landAssistantSnapshot must build deletedRowMatcher ONCE, not once per conversation row.
  const assistantConversations = [];
  for (let i = 0; i < N; i++) {
    const cid = 'bulk-' + i;
    assistantConversations.push({ id: cid, session_id: cid, machine_id: 'host' });
    if (i % 2 === 0) store.removeConversation(cid, 'host', cid);
  }
  let matcherBuilds = 0;
  const origMatcher = store.deletedRowMatcher.bind(store);
  store.deletedRowMatcher = ids => {
    matcherBuilds++;
    return origMatcher(ids);
  };
  try {
    const membership = { apply: (_hub, _mgr, row) => row, publishedRows() {} };
    store.landAssistantSnapshot({ machine_id: 'host', conversations: assistantConversations }, false, false, membership);
  } finally {
    store.deletedRowMatcher = origMatcher;
  }
  assert.equal(matcherBuilds, 1, 'landAssistantSnapshot must build deletedRowMatcher once per snapshot, not O(N) times');
  assert.equal(f.owner.conversations.length, N / 2);

  // Path 5b: 400 machines sharing the exact same session_id must resolve per-machine tombstones without quadratic scans.
  store.deletedConversationTombstones.clear();
  const sharedIncoming = [];
  let idReads = 0;
  for (let i = 0; i < N; i++) {
    const machineId = 'mac-' + i;
    const pubId = 'pub-' + i;
    const rawRow = { machine_id: machineId };
    Object.defineProperty(rawRow, 'id', { enumerable: true, get() { idReads++; return pubId; } });
    Object.defineProperty(rawRow, 'session_id', { enumerable: true, get() { return 'shared-session'; } });
    sharedIncoming.push(rawRow);
    store.removeConversation('shared-session', machineId, 'shared-session');
  }
  // Also include a wildcard-machine tombstone to confirm wildcard semantics stay intact.
  const wildcardRow = { id: 'wild-pub', session_id: 'wild-sess' };
  sharedIncoming.push(wildcardRow);
  store.removeConversation('wild-sess', '', 'wild-sess');

  const resolvedIds = store.deletedConversationIds({ conversations: sharedIncoming });
  assert.ok(resolvedIds.has('pub-0') && resolvedIds.has('pub-' + (N - 1)) && resolvedIds.has('wild-pub'),
    'every per-machine and wildcard tombstone must hydrate its public conversation id');
  // Linear work: each incoming row's `id` is read once during index build + once on matched tombstone hydration (~2*N),
  // never quadratic (N*N = 160,000).
  assert.ok(idReads <= N * 4, `expected linear O(T+N) property reads (<= ${N * 4}), got ${idReads}`);
});
