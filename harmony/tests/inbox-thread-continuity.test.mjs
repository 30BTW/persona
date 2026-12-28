import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { inboxResultHost, inboxItem } from './support/inbox-result-host.mjs';
import { waitForRequest } from './support/test-resources.mjs';
import { formatCrossPaneComposerSnippet } from '../entry/src/main/ets/core/DragDropPayload.ts';
const { createInboxListPage } = await import('./support/inbox-list-page.mjs');

const message = (id, position, extra = {}) => ({ id, position, text: id, can_reply: true, ...extra });
const root = message('root', '9007199254740993', { thread: { count: 18 } });
const leaf = message('leaf', '9007199254740995');
const feedRoute = '/api/v1/messaging/im/conversations/channel/messages';
const threadRoute = '/api/v1/messaging/im/messages/root/thread';
const threadPage = (messages = [leaf], extra = {}) => ({
  account: 'primary', root, messages, has_older: true, older_cursor: 'thread/older', ...extra
});
async function fixture(t, custom = () => {}, capabilities = ['threads', 'accounts']) {
  const record = { ...inboxItem('A'), source: 'im', conversation: { id: 'channel', source: 'im', account: 'primary' } };
  const host = await inboxResultHost(t, [record], async call => {
    const response = await custom(call);
    if (response !== undefined) return response;
    if (call.route === '/api/v1/messaging') return { sources: [{ id: 'im', capabilities }] };
    if (call.route === feedRoute) return { account: 'primary', messages: [root], has_older: true };
    if (call.route === threadRoute) return threadPage();
  });
  const view = await host.open(record);
  const openThread = async () => {
    await view.openThread(view.feedMessages.find(entry => entry.id === 'root'));
    assert.equal(view.threadRoot, 'root');
  };
  return { ...host, view, openThread };
}

test('R30 position-only history preserves exact large decimal positions and stops on a non-advancing page', async t => {
  const f = await fixture(t, call => {
    if (call.route === feedRoute && call.query.has('before')) {
      return { account: 'primary', messages: [root, root], has_older: true };
    }
  });
  await f.view.loadOlder();
  const request = f.calls.find(call => call.query.has('before'));
  assert.equal(request?.query.get('before'), root.position);
  assert.deepEqual(f.view.feedMessages.map(item => item.id), ['root']);
  assert.equal(f.view.feedHasOlder, false);
});

test('R30 a thread cursor cannot enter the conversation endpoint or import unrelated channel rows', async t => {
  const f = await fixture(t, call => {
    if (!call.query.has('before')) return;
    if (call.route === threadRoute) return threadPage([message('older', '9007199254740994'), leaf], { has_older: false });
    return { account: 'primary', messages: [message('outside', '100')] };
  });
  await f.openThread();
  await f.view.loadOlder();
  const request = f.calls.find(call => call.query.has('before'));
  assert.equal(request.route, threadRoute);
  assert.equal(request.query.get('before'), 'thread/older');
  assert.deepEqual(f.view.feedMessages.map(item => item.id), ['older', 'leaf']);
  assert.equal(f.view.threadReplyTo, 'root');
});

for (const refresh of ['refreshConversation','refreshDetail']) {
  test('R30 ' + refresh + ' reloads a separate thread root without replacing the selected reply target', async t => {
    let version = 0;
    const f = await fixture(t, call => {
      if (call.route === threadRoute) return threadPage([leaf, message('reply-' + (++version), '9007199254740996')]);
    });
    await f.openThread();
    f.view.setThreadTarget('leaf', true);
    await f.view[refresh]();
    assert.equal(version, 2);
    assert.deepEqual(f.view.feedMessages.map(item => item.id), ['leaf', 'reply-2']);
    assert.equal(f.view.threadRoot, 'root');
    assert.equal(f.view.threadReplyTo, 'leaf');
  });
}

test('R30 deliberately unadvertised read capability suppresses writes even at flush time', async t => {
  const f = await fixture(t);
  await f.view.markMessageVisible(f.view.feedMessages[0]);
  clearTimeout(f.view.readTimer);
  await f.view.flushVisibleRead(f.view.visibleReadTarget);
  assert.deepEqual(f.posts(), []);
  f.view.sourceCapabilities = ['read'];
  await f.view.markMessageVisible(f.view.feedMessages[0]);
  clearTimeout(f.view.readTimer);
  f.view.sourceCapabilities = [];
  await f.view.flushVisibleRead(f.view.visibleReadTarget);
  assert.deepEqual(f.posts(), []);
});

test('R30 a delayed thread page cannot prepend replies into the conversation after closing the thread', async t => {
  const wait = Promise.withResolvers(), entered = Promise.withResolvers();
  const f = await fixture(t, call => {
    if (call.query.has('before')) { entered.resolve(); return wait.promise; }
  });
  await f.openThread();
  const paging = f.view.loadOlder();
  await waitForRequest(entered.promise, paging);
  await f.view.closeThread();
  wait.resolve(threadPage([message('stale', '10')]));
  await paging;
  assert.deepEqual(f.view.feedMessages.map(item => item.id), ['root']);
  assert.equal(f.view.threadRoot, '');
});

test('R30 a stale thread open cannot replace the later chosen thread and target', async t => {
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  const other = message('other', '23');
  const f = await fixture(t, call => {
    if (call.route === feedRoute) return { account: 'primary', messages: [root, other] };
    if (call.route === threadRoute) { entered.resolve(); return gate.promise; }
    if (call.route.endsWith('/other/thread')) return threadPage([message('correct','24')], { root: other });
  });
  const [first, second] = f.view.feedMessages;
  const opening = f.view.openThread(first);
  await waitForRequest(entered.promise, opening);
  await f.view.openThread(second);
  gate.resolve(threadPage());
  await opening;
  assert.equal(f.view.threadRoot, 'other');
  assert.equal(f.view.threadReplyTo, 'other');
  assert.deepEqual(f.view.feedMessages.map(item => item.id), ['correct']);
});

test('R30 mismatched thread roots cannot replace the chosen message or enable a wrong reply', async t => {
  const f = await fixture(t, call => call.route === threadRoute ?
    threadPage([message('outside', '41')], { root: message('another-root', '40') }) : undefined);
  await f.view.openThread(f.view.feedMessages[0]);
  assert.equal(f.view.error, 'inbox_reference_changed');
  assert.notEqual(f.view.threadReplyTo, 'another-root');
  assert.equal(f.view.feedMessages.some(item => item.id === 'outside'), false);
});

test('R30 the thread root can revoke reply permission independently of the original channel preview', async t => {
  const f = await fixture(t, call => call.route === threadRoute ?
    threadPage([leaf], { root: { ...root, can_reply: false } }) : undefined);
  await f.openThread();
  assert.equal(f.view.threadReplyTo, '');
  assert.equal(f.view.canSendGeneric(), false);
});

test('R30 a pending channel read is retired when the thread replaces that viewport', async t => {
  const f = await fixture(t, () => undefined, ['threads','accounts','read']);
  await f.view.markMessageVisible(f.view.feedMessages[0]);
  clearTimeout(f.view.readTimer);
  const stale = f.view.visibleReadTarget;
  await f.openThread();
  await f.view.flushVisibleRead(stale);
  assert.deepEqual(f.posts(), []);
  await f.view.markMessageVisible(f.view.feedMessages[0]);
  clearTimeout(f.view.readTimer);
  await f.view.flushVisibleRead(f.view.visibleReadTarget);
  assert.equal(f.posts().length, 1);
  assert.deepEqual(f.posts()[0].body, { position: leaf.position, message_ids: [leaf.id] });
});

test('R30 a position-only thread cursor uses the oldest reply rather than the separate root', async t => {
  const f = await fixture(t, call => {
    if (call.route === threadRoute) return call.query.has('before')
      ? threadPage([message('older', '9007199254740994')], { has_older: false })
      : threadPage([leaf], { older_cursor: '' });
  });
  await f.openThread();
  await f.view.loadOlder();
  const before = f.calls.find(call => call.route === threadRoute && call.query.has('before'));
  assert.equal(before?.query.get('before'), leaf.position);
  assert.deepEqual(f.view.feedMessages.map(item => item.id), ['older','leaf']);
});

const pageSource = readFileSync(new URL('../entry/src/main/ets/components/InboxWorkspacePage.ets', import.meta.url), 'utf8');
const block = (start, end) => pageSource.slice(pageSource.indexOf(start), pageSource.indexOf(end, pageSource.indexOf(start)));
const action = stripTypeScriptTypes('class Page {\n' + block('  private handleInboxBatchAction(', '  private inboxSectionKey(')
  + block('  private inboxListControlShown(', '  private foldersAvailable(') + '}');
const Page = Function('Haptics','tr','formatCrossPaneComposerSnippet', action + '\nreturn Page;')(
  { success() {} }, key => key, formatCrossPaneComposerSnippet);

async function listFixture(t) {
  const rows = [inboxItem('A'), { ...inboxItem('B'), source: 'mail', account: 'box', kind: 'mail' }];
  const host = await inboxResultHost(t, rows, () => undefined);
  const workspace = host.inbox(), forwarded = [], singles = [];
  const { page } = createInboxListPage(host.client, workspace);
  page.aboutToAppear();
  await new Promise(resolve => setImmediate(resolve));
  Object.assign(page, {
    rowSource: row => row.readData().source, rowPreview: row => row.detail,
    openHandoffForRow: row => singles.push(row.id),
    onBatchHandoffPrompt: (snippet, count) => forwarded.push({ snippet, count }),
    handleInboxBatchAction: Page.prototype.handleInboxBatchAction
  });
  page.selectAllVisibleInbox();
  assert.deepEqual(workspace.selectedIds, ['A','B']);
  return { page, rows, workspace, forwarded, singles };
}

test('R30 folding a source does not turn a two-item handoff into an unrelated single-row action', async t => {
  const f = await listFixture(t);
  f.page.toggleSection(f.page.sections.find(section => section.sourceGroup === 'lark'));
  assert.deepEqual(f.workspace.selectedIds, ['A','B']);
  assert.deepEqual(f.page.visibleInboxIds(), ['B']);
  f.page.handleInboxBatchAction('handoff');
  assert.deepEqual(f.singles, []);
  assert.equal(f.forwarded[0].count, 2);
  assert.ok(f.forwarded[0].snippet.includes('Topic A'));
  assert.ok(f.forwarded[0].snippet.includes('Topic B'));
});

test('R30 handoff uses the selected revision even after a push replaces the visible preview', async t => {
  const f = await listFixture(t);
  f.rows[0] = { ...f.rows[0], title: 'New unreviewed version', version: 'v2' };
  await f.workspace.refresh(true);
  f.page.syncItemRows();
  f.page.handleInboxBatchAction('handoff');
  assert.ok(f.forwarded[0].snippet.includes('Topic A'));
  assert.equal(f.forwarded[0].snippet.includes('New unreviewed version'), false);
});

test('R30 compact shell toolbar cannot suppress locally placed source, rules and folder controls', () => {
  // Evaluate the actual render branch against the production placement resolver.
  const row = block('  @Builder inboxList()', '  @Builder inboxDetail()');
  const line = row.split('\n').find(line => line.includes('this.inboxActions()'));
  const guard = line.slice(line.indexOf('('), line.lastIndexOf('this.inboxActions()')).trim();
  const shown = Function('return ' + guard);
  const page = Object.assign(new Page(), { toolbarActions: true, revealedListControls: [],
    inboxListPlacement: { visibility: new Map([['core/inbox.filters','pinned']]) } });
  assert.equal(shown.call(page), true);
  page.inboxListPlacement.visibility.set('core/inbox.filters', 'more');
  assert.equal(shown.call(page), false);
  page.revealedListControls.push('core/inbox.filters');
  assert.equal(shown.call(page), true);
  page.inboxListPlacement.visibility.set('core/inbox.filters', 'hidden');
  assert.equal(shown.call(page), false);
});

test('R30 a hidden pick cannot make the selection bar treat an unselected visible row as selected', async t => {
  const f = await listFixture(t);
  f.page.toggleInboxSelectionWithShift('B');
  f.page.toggleSection(f.page.sections.find(section => section.sourceGroup === 'lark'));
  assert.deepEqual(f.workspace.selectedIds, ['A']);
  assert.deepEqual(f.page.visibleInboxIds(), ['B']);
  const bar = block('        BatchSelectionBar({', '          busy: this.workspace.actionBusy');
  const count = field => {
    const line = bar.split('\n').find(line => line.includes(field + ':'));
    return Function('return ' + line.slice(line.indexOf(':') + 1, line.lastIndexOf(','))).call(f.page);
  };
  // Same predicate as BatchSelectionBar.allSelected, with the actual bound counts.
  assert.equal(count('selectedCount') >= count('totalCount'), false);
});

test('R30 a recycled visibility callback cannot mark an old channel message read inside a thread', async t => {
  const f = await fixture(t, () => undefined, ['accounts','threads','read']);
  const old = f.view.feedMessages[0];
  await f.openThread();
  await f.view.markMessageVisible(old);
  clearTimeout(f.view.readTimer);
  await f.view.flushVisibleRead(f.view.visibleReadTarget);
  assert.deepEqual(f.posts(), []);
});

test('R30 incomplete extension capabilities disable messaging read reports until read is explicitly granted', async t => {
  const f = await fixture(t, () => undefined, []);
  await f.view.markMessageVisible(f.view.feedMessages[0]);
  clearTimeout(f.view.readTimer);
  await f.view.flushVisibleRead(f.view.visibleReadTarget);
  assert.equal(f.posts().length, 0);
});
