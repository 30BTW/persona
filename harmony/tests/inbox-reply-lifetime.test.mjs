import test from 'node:test';
import assert from 'node:assert/strict';
import { inboxResultHost, inboxItem, asRow } from './support/inbox-result-host.mjs';
import { waitForRequest } from './support/test-resources.mjs';

const conversation = () => ({ ...inboxItem('A'), source: 'im',
  conversation: { id: 'conv', source: 'im', account: 'primary' } });
const mail = () => ({ ...inboxItem('A'), source: 'mail', kind: 'mail',
  mail: { account_id: 'primary', mailbox: 'INBOX', uids: [41] }, reply_target: { uid: 41, version: 'v1' } });
const contents = { message: { uid: 41, account_id: 'primary', mailbox: 'INBOX',
  from: { email: 'sender@example.test' }, text: 'Body' } };

async function sending(t, kind) {
  const record = kind === 'message' ? conversation() : mail();
  const ack = Promise.withResolvers(), entered = Promise.withResolvers();
  const host = await inboxResultHost(t, [record], call => {
    if (call.route.includes('/mail/messages/')) return contents;
    if (call.method === 'POST' && (call.route.endsWith('/reply') || call.route.endsWith('/messages'))) {
      entered.resolve();
      return ack.promise;
    }
  });
  const first = await host.open(record);
  first.setReplyDraft('Submitted once');
  await first.draftWrite;
  const send = workspace => kind === 'message'
    ? workspace.sendConversation(workspace.replyDraft)
    : workspace.replyInbox(workspace.replyDraft, workspace.replyConfirmationSnapshot(workspace.replyDraft));
  const pending = send(first);
  await waitForRequest(entered.promise, pending);
  return {
    ...host, first, pending, send, record,
    delivered() { ack.resolve(kind === 'message' ? { ok: true, message: { id: 'sent' } } : { item: record }); }
  };
}

for (const kind of ['message','reply']) {
  test('R16 ' + kind + ' receipt after close consumes only its captured revision in the reopened window', async t => {
    const f = await sending(t, kind);
    await f.first.close();
    const reopened = await f.open(f.record);
    const blocked = !reopened.canWrite();
    f.delivered();
    await f.pending;
    assert.equal(reopened.replyDraft, '', 'the visible editor cannot offer the delivered text for a second confirmation');
    assert.equal(blocked, true, 'the pending operation must be visible across editors');
    assert.equal(await f.send(reopened), false);
    assert.equal(f.posts().length, 1);
    await reopened.close();
    assert.equal((await f.open(f.record)).replyDraft, '');
  });

  test('R16 ' + kind + ' late success clears the original storage slot even with no mounted editor', async t => {
    const f = await sending(t, kind);
    await f.first.close();
    f.delivered();
    await f.pending;
    assert.equal((await f.open(f.record)).replyDraft, '');
    assert.equal(f.posts().length, 1);
  });

  test('R16 ' + kind + ' late success preserves an intervening edit even after the same text is typed again', async t => {
    const f = await sending(t, kind);
    await f.first.close();
    const successor = await f.open(f.record);
    const blocked = !successor.canWrite();
    successor.setReplyDraft('A successor');
    successor.setReplyDraft('Submitted once');
    await successor.draftWrite;
    f.delivered();
    await f.pending;
    assert.equal(blocked, true);
    assert.equal(successor.replyDraft, 'Submitted once');
    assert.equal(successor.canWrite(), true);
    await successor.close();
    assert.equal((await f.open(f.record)).replyDraft, 'Submitted once');
  });
}

test('R16 a Knowledge route with just an item ID binds the mailbox draft before the slow body loads', async t => {
  const gate = Promise.withResolvers(), entered = Promise.withResolvers(), record = mail();
  const f = await inboxResultHost(t, [record], call => {
    if (call.route.includes('/mail/messages/')) { entered.resolve(); return gate.promise; }
  });
  const sparse = asRow({ id: record.id, manager: 'work' });
  sparse.group = f.client.profile.id;
  const workspace = f.inbox(), opening = workspace.open(f.client, sparse);
  await waitForRequest(entered.promise, opening);
  assert.equal(workspace.draftReady, true);
  workspace.setReplyDraft('Typed before the attachment arrived');
  await workspace.draftWrite;
  gate.resolve(contents);
  await opening;
  assert.equal(workspace.replyDraft, 'Typed before the attachment arrived');
  await workspace.close();
  assert.equal((await f.open(record)).replyDraft, 'Typed before the attachment arrived');
});

test('R16 an obsolete detail refresh cannot resurrect an item after its processing receipt', async t => {
  const gate = Promise.withResolvers(), entered = Promise.withResolvers(), record = mail();
  let stale = false;
  const f = await inboxResultHost(t, [record], call => {
    if (call.route.includes('/mail/messages/')) return contents;
    if (stale && call.route === '/api/v1/inbox/A') { entered.resolve(); return gate.promise; }
    if (call.route === '/api/v1/inbox/A/done') return { ...record, done_at: '2026-12-25T00:00:00Z', version: 'v2' };
  });
  const editor = await f.open(record);
  stale = true;
  const reading = editor.refreshDetail();
  await waitForRequest(entered.promise, reading);
  assert.equal(await editor.processInbox(), true);
  assert.equal(editor.isHandled(), true);
  gate.resolve(record);
  await reading;
  assert.equal(editor.isHandled(), true);
  assert.equal(editor.detail.version, 'v2');
});

test('R16 latest detail refresh wins when two responses return in reverse order', async t => {
  const gate = Promise.withResolvers(), entered = Promise.withResolvers(), record = mail();
  let phase = 0;
  const f = await inboxResultHost(t, [record], call => {
    if (call.route.includes('/mail/messages/')) return contents;
    if (call.route !== '/api/v1/inbox/A') return;
    if (phase === 1) { entered.resolve(); return gate.promise; }
    return { ...record, version: phase === 2 ? 'v3' : 'v1' };
  });
  const editor = await f.open(record);
  phase = 1;
  const older = editor.refreshDetail();
  await waitForRequest(entered.promise, older);
  phase = 2;
  await editor.refreshDetail();
  gate.resolve({ ...record, version: 'v2' });
  await older;
  assert.equal(editor.detail.version, 'v3');
});
