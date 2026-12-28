import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { inboxItem, inboxResultHost } from './support/inbox-result-host.mjs';
import { waitForRequest } from './support/test-resources.mjs';

const { HttpFailure } = await import('client-boundary:../platform/HubTransport');
const source = readFileSync(new URL('../entry/src/main/ets/components/InboxWorkspacePage.ets', import.meta.url), 'utf8');
function block(start, end) {
  const first = source.indexOf(start), last = source.indexOf(end, first + start.length);
  assert.ok(first >= 0 && last > first, start);
  return source.slice(first, last);
}
function handler(text, trigger) {
  const begin = text.indexOf('() => {', text.indexOf(trigger));
  assert.ok(begin >= 0 && text.includes(trigger));
  let depth = 0;
  for (let i = begin; i < text.length; i++) {
    if (text[i] === '{') depth++;
    if (text[i] === '}' && --depth === 0) return text.slice(begin, i + 1);
  }
  throw new Error('Unclosed gesture handler');
}

// Extract the actual two ArkUI entry points as well as the production command.
// Driving the keyboard helper alone cannot prove what a swipe dispatches.
const swipeButton = handler(block('  @Builder inboxSwipeStart(', '  @Builder inboxSwipeEnd('), '.onClick(');
const fullSwipe = handler(block('          }.swipeAction(', '            end: {'), 'onAction:');
const methods = stripTypeScriptTypes('class Page {\n' +
  block('  private openTodoDueFor(', '  private resolvedClearTier(') + '\n}');
const render = Function('Haptics', 'row', 'binding', methods +
  '\nreturn class extends Page { button() { return (' + swipeButton + ')(); } full() { return (' + fullSwipe + ')(); } };');
const drain = () => new Promise(resolve => setImmediate(resolve));

async function gesture(t, delivered, row = inboxItem('swipe-item')) {
  const signals = [];
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  const f = await inboxResultHost(t, [row], async call => {
    if (call.method !== 'POST') return;
    entered.resolve(call);
    await gate.promise;
    if (!delivered) throw new HttpFailure(500, 'failed');
    return delivered;
  });
  const workspace = await f.open();
  const Page = render({ success: () => signals.push('success') }, workspace.items[0], { value: workspace.items[0] });
  const page = Object.assign(new Page(), { workspace, model: f.client, active: true, visible: true });
  return { ...f, page, workspace, signals, entered, gate };
}

for (const kind of ['button', 'full']) {
  test('R36 ' + kind + ' swipe never claims success before or after an HTTP failure', async t => {
    const f = await gesture(t);
    f.page[kind]();
    await f.entered.promise;
    const before = f.signals.slice();
    f.gate.resolve();
    await drain();
    assert.deepEqual(before, []);
    assert.deepEqual(f.signals, []);
    assert.equal(f.posts().length, 1);
    assert.ok(f.workspace.error);
  });

  test('R36 ' + kind + ' swipe sends only the displayed version and vibrates exactly once on its changed receipt', async t => {
    const f = await gesture(t, { changed: [{ ...inboxItem('swipe-item'), done_at: '2026-12-25T00:00:00Z' }] });
    f.page[kind]();
    const sent = await f.entered.promise;
    f.page[kind === 'button' ? 'full' : 'button']();
    const before = f.signals.slice();
    f.gate.resolve();
    await drain();
    assert.equal(sent.route, '/api/v1/inbox/done');
    assert.deepEqual(sent.body, { done: true, items: [{ id: 'swipe-item', version: 'v1' }] });
    assert.deepEqual(before, []);
    assert.deepEqual(f.signals, ['success']);
    assert.equal(f.posts().length, 1);
  });
}

for (const [status, result] of [
  ['skipped', { changed: [], skipped: [{ id: 'swipe-item', reason: 'changed' }] }],
  ['unchanged', { unchanged: ['swipe-item'] }],
  ['unrelated', { unchanged: ['swipe-item'], changed: [inboxItem('other')] }],
  ['failed', { failed: ['swipe-item'] }]
]) {
  test('R36 full swipe suppresses success when the receipt is ' + status, async t => {
    const f = await gesture(t, result);
    f.page.full();
    await f.entered.promise;
    f.gate.resolve();
    await drain();
    assert.deepEqual(f.signals, []);
  });
}

const root = id => ({ id, position: '90071992547409952112', can_reply: true, thread: { count: 42 } });
const reply = { id: 'reply', text: 'Inside', position: '90071992547409952113', can_reply: true };
async function threadDelivery(t) {
  const record = { ...inboxItem('topic-item'), source: 'im', conversation: { id: 'channel', source: 'im', account: 'primary' } };
  const entered = Promise.withResolvers(), gate = Promise.withResolvers();
  const state = { allowed: true, sent: 0 };
  const host = await inboxResultHost(t, [record], async call => {
    if (call.route.startsWith('/api/v1/messaging/') && call.route.endsWith('/thread')) {
      const id = call.route.split('/').at(-2);
      const messages = [reply];
      if (state.sent) messages.push({ id: 'sent', mine: true, position: '90071992547409952114' });
      return { root: { ...root(id), can_reply: state.allowed }, account: 'primary', messages, has_older: false };
    }
    if (!call.route.endsWith('/messages')) return;
    if (call.method === 'GET') return { account: 'primary', messages: [root('ROOT'), root('NEXT')] };
    entered.resolve();
    await gate.promise;
    return { message_id: 'sent-' + (++state.sent) };
  });
  const workspace = await host.open(record);
  assert.equal(workspace.feedMessages[0]?.id, 'ROOT');
  await workspace.openThread(workspace.feedMessages[0]);
  assert.equal(workspace.canSendGeneric(), true);
  return { ...host, workspace, entered, gate, state, record };
}

for (const path of ['direct','header refresh','reply to child']) {
  test('R36 thread composer returns to the authorized standalone root after ' + path, async t => {
    const { workspace: w, posts, gate } = await threadDelivery(t);
    if (path === 'header refresh') await w.refreshDetail();
    if (path === 'reply to child') w.setThreadTarget('reply', true);
    w.setReplyDraft('First');
    await w.draftWrite;
    gate.resolve();
    assert.equal(await w.sendConversation(w.replyDraft), true);
    assert.equal(posts()[0].body.reply_to, path === 'reply to child' ? 'reply' : 'ROOT');
    assert.equal(w.replyDraft, '');
    assert.equal(w.threadRoot, 'ROOT');
    assert.equal(w.threadReplyTo, 'ROOT');
    assert.equal(w.threadReply, true);
    assert.equal(w.canSendGeneric(), true);
    await w.refreshConversation();
    assert.equal(w.threadReplyTo, 'ROOT');
    w.setReplyDraft('Second');
    assert.equal(await w.sendConversation(w.replyDraft), true);
    assert.equal(posts()[1].body.reply_to, 'ROOT');
    assert.equal(posts()[1].body.thread, true);
    assert.equal(posts().length, 2);
  });
}

test('R36 a late acknowledgement keeps the live window on its own thread and honors later permission loss', async t => {
  const f = await threadDelivery(t), first = f.workspace;
  first.setReplyDraft('Sent from ROOT');
  await first.draftWrite;
  const sending = first.sendConversation(first.replyDraft);
  await waitForRequest(f.entered.promise, sending);
  await first.close();
  const next = await f.open(f.record);
  await next.openThread(next.feedMessages.find(item => item.id === 'NEXT'));
  f.gate.resolve();
  await sending;
  assert.equal(next.replyDraft, '');
  assert.equal(next.threadRoot, 'NEXT');
  assert.equal(next.threadReplyTo, 'NEXT');
  assert.equal(next.canSendGeneric(), true);
  f.state.allowed = false;
  await next.refreshConversation();
  assert.equal(next.threadReplyTo, '');
  assert.equal(next.canSendGeneric(), false);
});

test('R36 a successor edit retains its own text and target through delivery and the next successful send', async t => {
  const f = await threadDelivery(t), w = f.workspace;
  w.setReplyDraft('First');
  await w.draftWrite;
  const sending = w.sendConversation(w.replyDraft);
  await waitForRequest(f.entered.promise, sending);
  await w.setThreadReply('Second', 'reply', true);
  await w.draftWrite;
  assert.equal(w.threadReplyTo, 'reply');
  f.gate.resolve();
  await sending;
  assert.equal(w.replyDraft, 'Second');
  assert.equal(w.threadReplyTo, 'reply');
  assert.equal(await w.sendConversation(w.replyDraft), true);
  assert.equal(f.posts()[1].body.reply_to, 'reply');
  assert.equal(w.threadReplyTo, 'ROOT');
  assert.equal(w.canSendGeneric(), true);
});

test('R36 unversioned swipe targets cannot silently fall back to a whole-item write', async t => {
  const f = await gesture(t, {}, inboxItem('swipe-item', ''));
  f.gate.resolve();
  f.page.full();
  await drain();
  assert.equal(f.posts().length, 0);
  assert.deepEqual(f.signals, []);
  assert.equal(f.workspace.error, 'request_updated');
});

test('R36 a stale gesture cannot follow a manager switch', async t => {
  const f = await gesture(t, {});
  f.gate.resolve();
  f.client.profile.manager = 'another';
  f.client.generation++;
  f.page.button();
  await drain();
  assert.equal(f.posts().length, 0);
  assert.deepEqual(f.signals, []);
});

test('R36 swipe receipt arriving after dismissal does not signal success in another page', async t => {
  const f = await gesture(t, { changed: [{ ...inboxItem('swipe-item'), done_at: '2026-12-25T00:00:00Z' }] });
  f.page.full();
  await f.entered.promise;
  f.page.active = false;
  f.page.visible = false;
  f.gate.resolve();
  await drain();
  assert.deepEqual(f.signals, []);
});

for (const kind of ['button', 'full']) {
  test('R36 queued ' + kind + ' swipe rechecks row eligibility after entering selection mode', async t => {
    const f = await gesture(t, { changed: [{ ...inboxItem('swipe-item'), done_at: '2026-12-25T00:00:00Z' }] });
    f.workspace.toggleSelecting();
    f.gate.resolve();
    f.page[kind]();
    await drain();
    assert.equal(f.posts().length, 0);
    assert.deepEqual(f.signals, []);
  });
}

for (const [reason, changed] of [
  ['manager mismatch', { ...inboxItem('swipe-item'), manager: 'foreign', done_at: '2026-12-25T00:00:00Z' }],
  ['wrong direction', inboxItem('swipe-item')]
]) {
  test('R36 rejects a changed receipt with ' + reason + ' before presenting success', async t => {
    const f = await gesture(t, { changed: [changed] });
    f.page.button();
    await f.entered.promise;
    f.gate.resolve();
    await drain();
    assert.deepEqual(f.signals, []);
    assert.equal(f.workspace.error, 'request_updated');
  });
}

test('R36 swipe reopens a completed entry using its displayed version and confirmed state', async t => {
  const item = { ...inboxItem('swipe-item', 'done-v2'), done_at: '2026-12-25T00:00:00Z' };
  const f = await gesture(t, { changed: [inboxItem('swipe-item', 'open-v3')] }, item);
  f.page.full();
  const sent = await f.entered.promise;
  f.gate.resolve();
  await drain();
  assert.equal(sent.route, '/api/v1/inbox/done');
  assert.deepEqual(sent.body, { done: false, items: [{ id: item.id, version: item.version }] });
  assert.deepEqual(f.signals, ['success']);
});
