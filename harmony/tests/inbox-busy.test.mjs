import test from 'node:test';
import assert from 'node:assert/strict';
import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import { stopClientTimers, testFixture, waitForRequest } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { InboxWorkspace } = await import('../entry/src/main/ets/models/InboxWorkspace.ets');
const clientModel = testFixture(ClientModel, stopClientTimers);
const inbox = testFixture(InboxWorkspace, workspace => workspace.close());
const doneAt = '2026-11-15T12:00:00Z';
const item = { id: 'mail-1', title: 'Review', source: 'mail', kind: 'mail', account: 'mail-a', manager: 'work' };
const targets = [{ id: item.id, version: 'v1' }];
const changed = { action: 'done', ids: [item.id], undo: { action: 'reopen', ids: [item.id] } };
const page = id => ({ items: [{ ...item, id, done_at: doneAt }] });

function gate() {
  const started = Promise.withResolvers(), release = Promise.withResolvers();
  return {
    pause() { started.resolve(); return release.promise; },
    started: started.promise,
    entered: operation => waitForRequest(started.promise, operation),
    resume: release.resolve
  };
}

// Keep the model, GET coalescing and journal admission real. Only the transport is controlled.
async function openInbox(t, intercept) {
  const local = await localStoreDatabase(t)('inbox-busy.db');
  const client = clientModel(local);
  client.connected = true;
  client.generation = 1;
  client.profile.id = 'inbox-profile';
  client.profile.manager = 'work';
  const transport = () => ({
    close() {},
    async request(path, method) {
      const [route, query] = path.split('?');
      const custom = await intercept(method + ' ' + route, new URLSearchParams(query));
      if (custom !== undefined) return JSON.stringify(custom);
      if (route === '/api/v1/inbox') return JSON.stringify({ items: [item] });
      if (route === '/api/v1/inbox/mail-1') return JSON.stringify(item);
      if (route === '/api/v1/inbox/done/days') return JSON.stringify({ days: [{ day: doneAt.slice(0, 10), count: 3 }] });
      return '{}';
    }
  });
  const repo = new HubRepository({ hubId: client.profile.id, managerId: 'work' }, local, () => {}, 'work', transport());
  client.repository = repo;
  const workspace = inbox();
  await workspace.open(client);
  assert.equal(workspace.items[0].id, item.id);
  async function reconnect() {
    client.connected = false;
    workspace.onDisconnected();
    client.generation++;
    repo.replaceTransport(transport());
    client.connected = true;
    await workspace.reconnect();
  }
  return { workspace, client, reconnect };
}

for (const interrupt of ['reconnect', 'open reply']) {
  test('B48 inbox history keeps the last committed cursor usable after ' + interrupt, async t => {
    const old = gate(), cursors = [];
    const { workspace, reconnect } = await openInbox(t, async (path, query) => {
      if (path !== 'GET /api/v1/inbox/done') return;
      cursors.push(query.get('before_id'));
      if (cursors.length === 1) return { ...page('first'), next: { before: doneAt, before_id: 'first' } };
      if (cursors.length === 2) return old.pause();
      return page('current');
    });
    workspace.statusFilter = 'done';
    await workspace.loadOlderDone();
    const stale = workspace.loadOlderDone();
    await old.entered(stale);
    if (interrupt === 'reconnect') await reconnect();
    else await workspace.openRow(workspace.items[0]);
    old.resume(page('retired'));
    await stale;
    assert.deepEqual(workspace.doneItems.map(row => row.id), ['first']);
    await workspace.loadOlderDone();
    assert.deepEqual(cursors, [null, 'first', 'first'], 'Load more must dispatch again at the committed cursor');
    assert.deepEqual(workspace.doneItems.map(row => row.id), ['first', 'current']);
    assert.equal(workspace.historyBusy, false);
  });
}

test('B48 inbox reconnect restores batch actions when the previous request retires', async t => {
  const old = gate(), actions = [];
  const { workspace, reconnect } = await openInbox(t, async path => {
    if (path !== 'POST /api/v1/inbox/bulk') return;
    actions.push(path);
    return actions.length === 1 ? old.pause() : changed;
  });
  const stale = workspace.bulkAction('done', targets);
  await old.entered(stale);
  await reconnect();
  old.resume(changed);
  assert.equal(await stale, null);
  assert.deepEqual(workspace.lastBulkUndoIds, []);
  const updated = await workspace.bulkAction('done', targets);
  assert.equal(actions.length, 2, 'The next confirmed action must reach the new transport');
  assert.deepEqual(updated?.undoIds, [item.id]);
  assert.equal(workspace.actionBusy, false);
});

test('B48 inbox a stale completion after same-client reopen cannot unlock another in-flight action', async t => {
  const old = gate(), current = gate(), writes = [];
  const { workspace, client } = await openInbox(t, async path => {
    if (path.startsWith('GET ')) return;
    writes.push(path);
    if (path === 'DELETE /api/v1/inbox/mutes/old') return old.pause();
    if (path === 'POST /api/v1/inbox/bulk') return current.pause();
    return changed;
  });
  const stale = workspace.deleteMute('old');
  await old.entered(stale);
  await workspace.close();
  await workspace.open(client);
  const pending = workspace.bulkAction('done', targets);
  await current.entered(pending);
  old.resume({ ok: true });
  const staleResult = await stale;
  const busy = workspace.actionBusy;
  const extra = await workspace.doneBatch(false, targets);
  current.resume(changed);
  const result = await pending;
  assert.deepEqual(writes, ['DELETE /api/v1/inbox/mutes/old', 'POST /api/v1/inbox/bulk'],
    'A stale finally must not admit a conflicting batch while the current one is pending');
  assert.equal(staleResult, false);
  assert.equal(busy, true);
  assert.equal(extra, null);
  assert.deepEqual(result?.ids, [item.id]);
  assert.equal(workspace.actionBusy, false);
});

test('B48 inbox a replacement history request starts before the old transport settles and keeps its lock', async t => {
  const old = gate(), current = gate();
  let reads = 0;
  const { workspace, reconnect } = await openInbox(t, async path => {
    if (path !== 'GET /api/v1/inbox/done') return;
    return ++reads === 1 ? old.pause() : current.pause();
  });
  const stale = workspace.loadOlderDone();
  await old.entered(stale);
  await reconnect();
  const pending = workspace.loadOlderDone();
  const admitted = await Promise.race([pending.then(() => false), current.started.then(() => true)]);
  old.resume(page('retired'));
  await stale;
  const busy = workspace.historyBusy;
  current.resume(page('current'));
  await pending;
  assert.equal(admitted, true, 'A retired transport cannot keep Load more disabled until its reply arrives');
  assert.equal(busy, true);
  assert.equal(reads, 2);
  assert.deepEqual(workspace.doneItems.map(row => row.id), ['current']);
  assert.equal(workspace.historyBusy, false);
});

test('B48 inbox the next chunk of a bulk write cannot dispatch from a previous visit', async t => {
  const old = gate();
  let posts = 0;
  const { workspace, client } = await openInbox(t, async path => {
    if (path !== 'POST /api/v1/inbox/bulk') return;
    return ++posts === 1 ? old.pause() : changed;
  });
  const many = Array.from({ length: 1001 }, (_, i) => ({ id: 'mail-' + (i + 1), version: 'v1' }));
  const pending = workspace.bulkAction('done', many);
  await old.entered(pending);
  await workspace.close();
  await workspace.open(client);
  old.resume(changed);
  const result = await pending;
  assert.equal(posts, 1, 'The next chunk needs the same live action as the first one');
  assert.equal(result, null);
  assert.deepEqual(workspace.lastBulkUndoIds, []);
  assert.equal(workspace.actionBusy, false);
});

test('B48 inbox an unrelated mute cannot take the slot of a pending batch', async t => {
  const batch = gate(), writes = [];
  const { workspace } = await openInbox(t, async path => {
    if (path.startsWith('GET ')) return;
    writes.push(path);
    if (path === 'POST /api/v1/inbox/bulk') return batch.pause();
    return { mute: { id: 'other' } };
  });
  const pending = workspace.bulkAction('done', targets);
  await batch.entered(pending);
  const mute = await workspace.muteItem(item.id, 'sender');
  const busy = workspace.actionBusy;
  batch.resume(changed);
  const result = await pending;
  assert.deepEqual(writes, ['POST /api/v1/inbox/bulk']);
  assert.equal(mute, null);
  assert.equal(busy, true);
  assert.deepEqual(result?.undoIds, [item.id]);
  assert.equal(workspace.actionBusy, false);
});

for (const followUp of [
  {
    name: 'mutes', route: 'mutes',
    write: w => w.muteItem(item.id, 'sender'), read: w => w.loadMutes(),
    response: id => ({ mutes: [{ id }] }), visible: w => w.mutes[0]?.id, loading: w => w.mutesLoading
  },
  {
    name: 'policies', route: 'policies',
    write: w => w.createPolicy(item.id, 'sender', 'fyi', 'never'), read: w => w.loadPolicies(),
    response: id => ({ policies: [{ id }] }), visible: w => w.policies[0]?.id, loading: w => w.policiesLoading
  },
  {
    name: 'item tree', route: 'tree/inbox/' + item.id,
    write: w => w.setParent(item.id, null), read: w => w.loadTree('inbox', item.id),
    response: title => ({ node: { kind: 'inbox', id: item.id }, item: { ...item, title } }),
    visible: w => w.itemTree?.item?.title, loading: w => w.itemTreeLoading
  }
]) {
  test('B48 inbox a saved action cannot publish a late ' + followUp.name + ' read in a new visit', async t => {
    const old = gate();
    let reads = 0;
    const { workspace, client } = await openInbox(t, async path => {
      if (path === 'GET /api/v1/inbox/' + followUp.route)
        return ++reads === 1 ? old.pause() : followUp.response('current');
      if (!path.startsWith('GET ')) return { policy: { id: 'created' }, mute: { id: 'created' }, item };
    });
    const saving = followUp.write(workspace);
    await old.entered(saving);
    await workspace.close();
    await workspace.open(client);
    await followUp.read(workspace);
    assert.equal(followUp.visible(workspace), 'current');
    old.resume(followUp.response('retired'));
    await saving;
    assert.equal(followUp.visible(workspace), 'current', 'Old readback replaced a newer server response');
    assert.equal(followUp.loading(workspace), false);
    assert.equal(workspace.actionBusy, false);
  });
}

for (const resource of [
  { name: 'mutes', read: w => w.loadMutes(), remove: w => w.deleteMute('removed') },
  { name: 'policies', read: w => w.loadPolicies(), remove: w => w.deletePolicy('removed') }
]) {
  test('B48 inbox a pending ' + resource.name + ' page cannot undo a confirmed deletion', async t => {
    const old = gate();
    const pageBeforeDelete = { [resource.name]: [{ id: 'removed' }, { id: 'retained' }] };
    let reads = 0;
    const { workspace } = await openInbox(t, async path => {
      if (path === 'GET /api/v1/inbox/' + resource.name) return ++reads === 1 ? pageBeforeDelete : old.pause();
      if (path === 'DELETE /api/v1/inbox/' + resource.name + '/removed') return { ok: true };
    });
    await resource.read(workspace);
    const stale = resource.read(workspace);
    await old.entered(stale);
    assert.equal(await resource.remove(workspace), true);
    const visible = () => workspace[resource.name].map(row => row.id);
    assert.deepEqual(visible(), ['retained']);
    old.resume(pageBeforeDelete);
    await stale;
    assert.deepEqual(visible(), ['retained'], 'An earlier GET resurrected the deleted entry');
    assert.equal(workspace[resource.name + 'Loading'], false);
  });
}
