import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import { stopClientTimers, testFixture, waitForRequest } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { InboxWorkspace } = await import('../entry/src/main/ets/models/InboxWorkspace.ets');
const { HttpFailure } = await import('client-boundary:../platform/HubTransport');
const { util } = await import('@kit.ArkTS');
util.generateRandomUUID = randomUUID;
const newClient = testFixture(ClientModel, stopClientTimers);
const newWorkspace = testFixture(InboxWorkspace, workspace => workspace.close());
const route = '/api/v1/mail/send';
const firstText = 'Confirmed first message';
const secondText = 'Only in the editor';
const draftKey = account => 'inbox:mail-compose:' + JSON.stringify(['profile', 'work', account]);

// Use the real repository, journal, ClientModel reconciler and editor against isolated in-memory SQLite.
// The transport barrier is between dispatch and receipt, after the original draft has been staged.
async function setup(t) {
  const open = localStoreDatabase(t);
  const posted = [], queried = [], started = Promise.withResolvers(), outcome = Promise.withResolvers();
  const remote = { state: 'pending', target: { path: route, query: 'manager=work' } };
  const transport = {
    close() {},
    async request(path, method, body, op) {
      const endpoint = path.split('?')[0];
      if (endpoint === '/api/v1/mail/accounts') return JSON.stringify({ accounts: [{ id: 'mail-a' }, { id: 'mail-b' }] });
      if (endpoint === route && method === 'POST') {
        posted.push({ op, body: JSON.parse(body) });
        started.resolve();
        return JSON.stringify(await outcome.promise);
      }
      if (endpoint.startsWith('/api/v1/ops/')) {
        queried.push(endpoint);
        if (remote.missing) throw new HttpFailure(404, 'no_such_operation');
        return JSON.stringify({ id: endpoint.slice('/api/v1/ops/'.length).toLowerCase(), ...remote });
      }
      return '{}';
    }
  };

  async function pane() {
    const local = await open('mail-receipts.db');
    const client = newClient(local);
    client.connected = true;
    client.generation = 1;
    client.profile.id = 'profile';
    client.profile.manager = 'work';
    client.features = ['module.mail', 'client_ops'];
    const repo = new HubRepository({ hubId: 'profile', managerId: 'work' }, local, () => {}, 'work', transport);
    client.repository = repo;
    const workspace = newWorkspace();
    await workspace.open(client);
    await workspace.openMailCompose();
    assert.equal(workspace.mailComposeAccount, 'mail-a');
    const saved = async (account = 'mail-a') => JSON.parse(await client.loadView(draftKey(account)));
    const send = () => {
      const snapshot = workspace.mailComposeSnapshot();
      return workspace.sendMailCompose(snapshot, workspace.mailComposeConfirmation(snapshot));
    };
    return { local, client, repo, workspace, saved, send };
  }

  const active = await pane();
  const { workspace, send, saved } = active;
  const pending = async (outcomeKind, edits = [], whileWaiting) => {
    workspace.setMailComposeField('to', 'recipient@example.test');
    workspace.setMailComposeField('subject', 'First subject');
    workspace.setMailComposeField('text', firstText);
    await workspace.composeWrite;
    const delivery = send();
    await waitForRequest(started.promise, delivery);
    for (const edit of edits) workspace.setMailComposeField('text', edit);
    await workspace.composeWrite;
    await whileWaiting?.();
    if (outcomeKind === 'timeout') outcome.reject(new HttpFailure(0, 'result_unknown', true));
    else outcome.resolve({ state: outcomeKind });
    assert.equal(await delivery, false);
    const staged = await saved();
    assert.equal(staged.operation_id, posted[0].op);
    assert.equal(workspace.mailComposeBlocked, true);
    if (edits.length) assert.equal(staged.submitted?.text, firstText, 'the immutable handoff distinguishes ABA successors');
    return posted[0].op;
  };
  return { ...active, pane, posted, queried, pending, remote, started, outcome };
}

for (const state of ['done', 'failed']) {
  test('B04 an open editor releases its successor when the timed-out send is confirmed ' + state, async t => {
    const f = await setup(t), w = f.workspace;
    const id = await f.pending('timeout', [secondText]);
    f.remote.state = state;
    await f.client.reconcileWrites();
    assert.deepEqual(f.queried, ['/api/v1/ops/' + id]);
    assert.equal(f.repo.mutations.record(id).state, state);
    assert.equal(w.mailComposeBlocked, false, 'the resolved receipt must release the editor without a reopen');
    assert.equal(w.mailComposeText, secondText);
    w.setMailComposeField('text', 'Next confirmed edit');
    await w.composeWrite;
    const saved = await f.saved();
    assert.equal(saved.text, 'Next confirmed edit');
    assert.equal(saved.operation_id, '');
    assert.equal(saved.submitted, undefined);
    assert.equal(f.posted.length, 1);
  });
}

for (const state of ['done', 'failed']) {
  test('B04 a pending send resolved as ' + state + ' survives a cold database reopen with the right draft', async t => {
    const f = await setup(t);
    const id = await f.pending('pending');
    await f.workspace.close();
    f.remote.state = state;
    await f.client.acknowledgeWrite(id);
    assert.equal(f.repo.mutations.record(id).state, state);
    assert.equal((await f.saved()).state, 'pending', 'the detached editor must release its observer');
    await f.local.close();
    const reopened = await f.pane();
    await reopened.workspace.composeWrite;
    const expected = state === 'done' ? '' : firstText;
    assert.equal(reopened.workspace.mailComposeText, expected);
    assert.equal(reopened.workspace.mailComposeBlocked, false);
    assert.equal((await reopened.saved()).text, expected);
    assert.equal(f.posted.length, 1);
  });
}

test('B04 success after reconnect keeps a successor even after an A to B to A edit and requires fresh confirmation', async t => {
  const f = await setup(t), w = f.workspace;
  const id = await f.pending('pending', [secondText, firstText]);
  const old = w.mailComposeSnapshot(), confirmation = w.mailComposeConfirmation(old);
  f.client.connected = false;
  w.onDisconnected();
  f.client.generation++;
  f.client.connected = true;
  await w.reconnect();
  f.remote.state = 'done';
  await f.client.reconcileWrites();
  assert.equal(f.repo.mutations.record(id).state, 'done');
  await w.composeWrite;
  assert.equal(w.mailComposeBlocked, false);
  assert.equal(w.mailComposeText, firstText);
  assert.equal((await f.saved()).state, 'draft');
  assert.equal(await w.sendMailCompose(old, confirmation), false);
  assert.equal(f.posted.length, 1);
});

test('B04 a detached sender and a cold ABA successor never settle against a different account', async t => {
  const f = await setup(t), w = f.workspace;
  const id = await f.pending('timeout', [secondText, firstText]);
  await w.selectMailComposeAccount('mail-b');
  w.setMailComposeField('text', 'Independent second account');
  await w.composeWrite;
  f.remote.state = 'done';
  await f.client.acknowledgeWrite(id);
  assert.equal(w.mailComposeText, 'Independent second account');
  assert.equal(w.mailComposeAccount, 'mail-b');
  await w.close();
  await f.local.close();
  const reopened = await f.pane();
  await reopened.workspace.composeWrite;
  assert.equal(reopened.workspace.mailComposeText, firstText);
  assert.equal(reopened.workspace.mailComposeBlocked, false);
  assert.equal((await reopened.saved()).state, 'draft');
  assert.equal((await reopened.saved('mail-b')).text, 'Independent second account');
  assert.equal(f.posted.length, 1);
});

test('B04 a manually checked uncertain delivery releases its text only after explicit review, without assuming success', async t => {
  const f = await setup(t), w = f.workspace;
  const id = await f.pending('timeout');
  f.remote.state = 'unknown';
  await f.client.reconcileWrites();
  assert.equal(w.mailComposeBlocked, true);
  const stale = w.mailComposeSnapshot(), confirmation = w.mailComposeConfirmation(stale);
  await f.client.acknowledgeWrite(id);
  assert.equal(f.repo.mutations.record(id).state, 'checked');
  assert.equal(w.mailComposeBlocked, false);
  assert.equal(w.mailComposeText, firstText);
  assert.equal(await w.sendMailCompose(stale, confirmation), false);
  assert.equal(f.posted.length, 1);
});

test('B04 a local admission refusal from a different pending mail cannot invent an unknown operation', async t => {
  const f = await setup(t), w = f.workspace;
  await f.pending('pending');
  await w.selectMailComposeAccount('mail-b');
  w.setMailComposeField('to', 'other@example.test');
  w.setMailComposeField('subject', 'Different account');
  w.setMailComposeField('text', secondText);
  assert.equal(await f.send(), false);
  await w.composeWrite;
  assert.equal(f.posted.length, 1);
  assert.equal(f.repo.mutations.blocked().length, 1);
  assert.equal(w.mailComposeBlocked, false, 'no mail for this account crossed admission');
  assert.equal((await f.saved('mail-b')).state, 'draft');
  assert.equal(w.mailComposeText, secondText);
});

// The journal retains only its 100 most recent terminal records. Recreate a cold read
// after the oldest receipt has gone, keeping the draft's original operation ID.
async function reopenPruned(t, target, receiptId) {
  const f = await setup(t);
  const id = await f.pending('timeout', [secondText]);
  await f.workspace.close();
  const journal = f.repo.mutations;
  await journal.finish(journal.record(id), 'done');
  for (let i = 0; i < 100; i++) {
    const other = await journal.begin('/api/v1/inbox/other/done', 'POST', '{}');
    await journal.finish(other, 'done');
  }
  assert.equal(journal.record(id), undefined);
  await f.local.close();
  f.remote.state = 'done';
  if (target) f.remote.target = target;
  if (receiptId) f.remote.id = receiptId;
  const reopened = await f.pane();
  await reopened.workspace.composeWrite;
  return { ...f, reopened, id };
}

test('B04 an evicted terminal record can release a staged successor through the original read-only receipt', async t => {
  const { reopened, id, queried, posted } = await reopenPruned(t);
  assert.deepEqual(queried, ['/api/v1/ops/' + id]);
  assert.equal(reopened.workspace.mailComposeBlocked, false);
  assert.equal((await reopened.saved()).text, secondText);
  assert.equal(posted.length, 1);
});

for (const wrong of ['operation', 'path', 'manager']) {
  test('B04 an evicted receipt belonging to a different ' + wrong + ' never consumes or releases the draft', async t => {
    const target = { path: wrong === 'path' ? '/api/v1/inbox/other/reply' : route,
      query: wrong === 'manager' ? 'manager=personal' : 'manager=work' };
    const { reopened, id, queried, posted } = await reopenPruned(t, target, wrong === 'operation' ? 'different-op' : '');
    assert.deepEqual(queried, ['/api/v1/ops/' + id]);
    assert.equal(reopened.workspace.mailComposeBlocked, true);
    assert.equal((await reopened.saved()).operation_id, id);
    assert.equal((await reopened.saved()).text, secondText);
    assert.equal(posted.length, 1);
  });
}

test('B04 the remaining window receives the terminal notification when a second composer closes', async t => {
  const f = await setup(t);
  const id = await f.pending('pending', [secondText]);
  const other = await f.pane();
  assert.equal(other.workspace.mailComposeBlocked, true);
  await other.workspace.close();
  f.remote.state = 'done';
  await f.client.acknowledgeWrite(id);
  await f.workspace.composeWrite;
  assert.equal(f.workspace.mailComposeBlocked, false);
  assert.equal(f.workspace.mailComposeText, secondText);
  assert.equal((await f.saved()).state, 'draft');
  assert.equal(f.posted.length, 1);
});

test('B04 a send first reported pending after reopening subscribes the replacement sheet to its own receipt', async t => {
  const f = await setup(t), w = f.workspace;
  const id = await f.pending('pending', [secondText], async () => {
    w.closeMailCompose();
    await w.openMailCompose();
    assert.equal(w.mailComposeBusy, true);
  });
  f.remote.state = 'done';
  await f.client.acknowledgeWrite(id);
  await w.composeWrite;
  assert.equal(w.mailComposeBlocked, false);
  assert.equal(w.mailComposeText, secondText);
  assert.equal((await f.saved()).state, 'draft');
  assert.equal(f.posted.length, 1);
});

for (const mode of ['background', 'manual']) {
  test('B04 ' + mode + ' receipt reconciliation ignores a different operation or destination', async t => {
    const f = await setup(t), w = f.workspace;
    const op = await f.pending('timeout');
    const reconcile = () => mode === 'background' ? f.client.reconcileWrites() : f.client.acknowledgeWrite(op);
    f.remote.state = 'done';
    f.remote.id = 'not-this-delivery';
    await reconcile();
    assert.equal(f.repo.mutations.record(op).state, 'unknown');
    f.remote.id = op;
    f.remote.target.query = 'manager=other';
    await reconcile();
    assert.equal(f.repo.mutations.record(op).state, 'unknown');
    f.remote.target.query = 'manager=work';
    f.remote.target.path = '/api/v1/inbox/other/reply';
    await reconcile();
    assert.equal(w.mailComposeBlocked, true);
    assert.equal(w.mailComposeText, firstText);
    f.remote.target.path = route;
    await reconcile();
    await w.composeWrite;
    assert.equal(w.mailComposeBlocked, false);
    assert.equal(w.mailComposeText, '');
    assert.equal(f.posted.length, 1);
  });
}

test('B04 a missing ops receipt preserves both drafts until the user explicitly checks the uncertain send', async t => {
  const f = await setup(t), w = f.workspace;
  const id = await f.pending('timeout', [secondText]);
  f.remote.missing = true;
  await f.client.reconcileWrites();
  assert.equal(w.mailComposeBlocked, true);
  assert.equal((await f.saved()).submitted?.text, firstText);
  assert.equal((await f.saved()).text, secondText);
  await f.client.acknowledgeWrite(id);
  await w.composeWrite;
  assert.equal(f.repo.mutations.record(id).state, 'checked');
  assert.equal(w.mailComposeBlocked, false);
  assert.equal((await f.saved()).state, 'draft');
  assert.equal((await f.saved()).text, secondText);
  assert.equal(f.posted.length, 1);
});

test('B04 server-normalized UUID casing still belongs to the same confirmed send', async t => {
  util.generateRandomUUID = () => randomUUID().toUpperCase();
  t.after(() => { util.generateRandomUUID = randomUUID; });
  const f = await setup(t), w = f.workspace;
  const id = await f.pending('pending', [secondText]);
  f.remote.state = 'done';
  await f.client.reconcileWrites();
  await w.composeWrite;
  assert.equal(f.repo.mutations.record(id).state, 'done');
  assert.equal(w.mailComposeBlocked, false);
  assert.equal((await f.saved()).text, secondText);
  assert.equal(f.posted.length, 1);
});

test('P2 failed post-send draft clear surfaces draft_save_failed and retries clearing persisted sending row on reopen', async t => {
  const f = await setup(t), w = f.workspace;
  w.setMailComposeField('to', 'recipient@example.test');
  w.setMailComposeField('subject', 'Subject');
  w.setMailComposeField('text', firstText);
  await w.composeWrite;

  // Fail only the post-send clear write (state === 'sent'), leaving state === 'sending' on disk.
  const origUpdate = f.local.updateRecords.bind(f.local);
  let failSentClear = true;
  f.local.updateRecords = async (mainKey, epoch, values, deletions, current, expected, unique, selection) => {
    const payload = values.get(mainKey) || '';
    if (failSentClear && payload.includes('"state":"sent"')) throw new Error('disk_full');
    return origUpdate(mainKey, epoch, values, deletions, current, expected, unique, selection);
  };

  const delivery = f.send();
  await waitForRequest(f.started.promise, delivery);
  f.outcome.resolve({ ok: true, state: 'sent' });
  assert.equal(await delivery, true);
  assert.equal(w.mailComposeOpen, true, 'sheet stays open so draft_save_failed is not silently masked');
  assert.equal(w.mailComposeError, 'draft_save_failed');
  assert.equal((await f.saved()).state, 'sending', 'persisted sending row still exists until clear succeeds');

  // Closing and reopening while storage is healthy retries clearing the persisted sending row.
  w.closeMailCompose();
  failSentClear = false;
  await w.openMailCompose();
  await w.composeWrite;
  assert.equal(w.mailComposeError, '');
  assert.equal(w.mailComposeState, 'draft');
  assert.equal(w.mailComposeText, '');
  assert.equal((await f.saved()).state, 'sent');
  assert.equal((await f.saved()).text, '');
});

test('P1 CAS conflict in mail begin rollback never overwrites a newer external draft', async t => {
  const f1 = await setup(t), w1 = f1.workspace;
  w1.setMailComposeField('to', 'recipient@example.test');
  w1.setMailComposeField('subject', 'Local subject');
  w1.setMailComposeField('text', 'Local text before begin');
  await w1.composeWrite;
  const externalA = JSON.stringify({
    account_id: 'mail-a', to: 'external@example.test', cc: '', bcc: '',
    subject: 'External subject', text: 'Newer external draft A', state: 'draft', operation_id: ''
  });
  await f1.local.put(f1.client.viewKey(draftKey('mail-a')), externalA);
  assert.equal(await f1.send(), false);
  assert.equal(w1.mailComposeError, 'request_updated');
  assert.equal((await f1.saved()).text, 'Newer external draft A', 'begin() rollback must never clobber newer external draft');
  assert.equal(f1.posted.length, 0);
});

test('P1 CAS conflict during post-send clearPending retry never overwrites a newer external draft', async t => {
  const f2 = await setup(t), w2 = f2.workspace;
  w2.setMailComposeField('to', 'recipient@example.test');
  w2.setMailComposeField('subject', 'Subject');
  w2.setMailComposeField('text', firstText);
  await w2.composeWrite;
  const origUpdate = f2.local.updateRecords.bind(f2.local);
  let failSentClear = true;
  f2.local.updateRecords = async (mainKey, epoch, values, deletions, current, expected, unique, selection) => {
    const payload = values.get(mainKey) || '';
    if (failSentClear && payload.includes('"state":"sent"')) throw new Error('disk_full');
    return origUpdate(mainKey, epoch, values, deletions, current, expected, unique, selection);
  };
  const delivery = f2.send();
  await waitForRequest(f2.started.promise, delivery);
  f2.outcome.resolve({ ok: true, state: 'sent' });
  assert.equal(await delivery, true);
  assert.equal(w2.mailComposeError, 'draft_save_failed');

  // External process writes a newer draft before the user reopens Mail Compose.
  failSentClear = false;
  const externalB = JSON.stringify({
    account_id: 'mail-a', to: 'peer@example.test', cc: '', bcc: '',
    subject: 'Peer subject', text: 'Newer external draft B', state: 'draft', operation_id: ''
  });
  await f2.local.put(f2.client.viewKey(draftKey('mail-a')), externalB);
  w2.closeMailCompose();
  await w2.openMailCompose();
  await w2.composeWrite;
  assert.equal((await f2.saved()).text, 'Newer external draft B', 'clearPending retry must never overwrite newer external draft');

  // Reopening again cleanly loads the external draft without retrying clearPending.
  w2.closeMailCompose();
  await w2.openMailCompose();
  await w2.composeWrite;
  assert.equal((await f2.saved()).text, 'Newer external draft B');
  assert.equal(w2.mailComposeText, 'Newer external draft B');
});
