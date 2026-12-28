import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';
import { testFixture } from './support/test-resources.mjs';

globalThis.__inboxTestUUID = randomUUID;

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'persona-inbox:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport' || specifier.endsWith('/platform/HubTransport'))
      return { url: 'persona-inbox:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore' || specifier.endsWith('/platform/LocalStore'))
      return { url: 'persona-inbox:local', shortCircuit: true };
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/InboxWorkspace.ets'))
      return { url: 'persona-inbox:client', shortCircuit: true };
    if (context.parentURL?.endsWith('/MutationStore.ets') && specifier === '../core/StorageOwnership')
      return { url: new URL('../core/StorageOwnership.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '../core/ConnectorThread')
      return { url: new URL('../core/ConnectorThread.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '../core/InboxActions')
      return { url: new URL('../core/InboxActions.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '../core/InboxBulkRetry')
      return { url: new URL('../core/InboxBulkRetry.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '../core/InboxFolders')
      return { url: new URL('../core/InboxFolders.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '../core/InboxMessageHelpers')
      return { url: new URL('../core/InboxMessageHelpers.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '../core/OperationSlot' ||
        specifier === '../core/OutboundSenders' || specifier === '../core/DriverDescriptor' || specifier === '../core/EditorRevision' ||
        specifier === '../core/QuickApprovalGuard' || specifier === '../core/ScreenNotice')
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '../core/TasksKernel')
      return { url: new URL('../core/TasksKernel.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.'))
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'persona-inbox:arkts') return { format: 'module', source: `
      export const util = {
        generateRandomUUID: () => globalThis.__inboxTestUUID(),
        TextDecoder: { create(_encoding, options) { return { decodeToString(bytes) { return new TextDecoder('utf-8', options).decode(bytes); } }; } }
      };`, shortCircuit: true };
    if (url === 'persona-inbox:transport') return { format: 'module', source: `
      export class HttpFailure extends Error {
        constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '', requestId = '', todoId = '', todoTitle = '', todoUrl = '', rawBody = '') {
          super(code); this.status = status; this.code = code; this.resultUnknown = resultUnknown; this.resultPending = resultPending;
          this.userMessage = userMessage; this.requestId = requestId; this.todoId = todoId; this.todoTitle = todoTitle; this.todoUrl = todoUrl; this.rawBody = rawBody;
        }
      }
      export class EndpointConfig { constructor(baseUrl = '', hubId = 'test-hub', token = '', pin = '', managerId = '') { Object.assign(this, {baseUrl, hubId, token, pin, managerId}); } }
      export class HubTransport {
        constructor(config) { this.config = config; }
        async request(path, method = 'GET', body = '', op = '', _limit, _timeout, extraHeaders) {
          const result = await globalThis.__inboxRequest({path, method, body: body ? JSON.parse(body) : {}, rawBody: body, op, extraHeaders, manager: this.config.managerId, transport: this});
          return JSON.stringify(result ?? {});
        }
        async requestBytes(path, method = 'GET', data = new ArrayBuffer(0), mime = '', op = '') {
          return globalThis.__inboxRequestBytes({path, method, data, mime, op, manager: this.config.managerId, transport: this});
        }
        close() {}
      }`, shortCircuit: true };
    if (url === 'persona-inbox:local') return { format: 'module', source: 'export class LocalStore {}', shortCircuit: true };
    if (url === 'persona-inbox:client') return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      let source = readFileSync(new URL(url), 'utf8');
      if (url.endsWith('.ets')) source = source.replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { InboxAttachmentDraft, InboxWorkspace, inboxLineKey, inboxRowSourceLabel, inboxTier } = await import('../entry/src/main/ets/models/InboxWorkspace.ets');
const createInboxWorkspace = testFixture(InboxWorkspace, workspace => workspace.close());
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure, EndpointConfig } = await import('persona-inbox:transport');

class MemoryStore {
  values = new Map();
  async get(key) { return this.values.get(key) || ''; }
  async put(key, value) { this.values.set(key, value); }
  async remove(key) { this.values.delete(key); }
}

function item(id, fields = {}) {
  return {
    id, source: 'mail', kind: 'mail', account: 'mail-a', account_name: 'mail-a@example.test',
    title: 'Subject ' + id, sender: 'sender@example.test', preview: 'A preview', summary: 'A summary', manager: 'work',
    ...fields
  };
}

function mailDetail(id = 'mail-1', uid = 31, version = 'target-v1', fields = {}) {
  return {
    ...item(id), source: 'mail', mail: { account_id: 'mail-a', mailbox: 'INBOX', uids: [uid], message_id: '<m@example.test>',
      from: { name: 'Sender', email: 'sender@example.test' }, direct: true, thread: 'subject' },
    reply_target: { uid, version }, ...fields
  };
}

function conversationDetail(id = 'chat-1', options = {}) {
  const account = options.account || 'chat-a';
  return {
    ...item(id, { source: 'chat', account, account_name: 'Chat account', kind: 'message' }),
    source: 'chat', conversation: { source: 'chat', id: 'conversation-1', account, start_position: '10', topic: false },
    ...options.fields
  };
}

function rowFor(data) {
  const row = ResourceRow.from(data, 'inbox');
  row.manager = data.manager || 'work';
  return row;
}

function todoSourceRow({ channel = 'feishu', chatId = 'oc_source', messageId = 'om_source', anchor = '', account = '', title = 'Source request', manager = 'work' } = {}) {
  const row = new ResourceRow(chatId, title, 'todo_source');
  row.manager = manager; row.session = messageId; row.detail = channel;
  const data = { id: chatId, manager, channel, chat_id: chatId, message_id: messageId, anchor, title };
  if (account) data.account = account;
  row.raw = JSON.stringify(data);
  return row;
}

function todoThreadRow({ channel = 'feishu', chatId = 'oc_thread', threadId = 'omt_thread', rootMessageId = '', account = '', title = 'Bound topic', manager = 'work' } = {}) {
  const row = new ResourceRow(chatId, title, 'todo_thread');
  row.manager = manager; row.session = threadId; row.detail = channel;
  const data = { channel, chat_id: chatId, thread_id: threadId, title };
  if (account) data.account = account;
  if (rootMessageId) data.root_message_id = rootMessageId;
  row.raw = JSON.stringify(data);
  return row;
}

function message(id, position, text) {
  return { id, position, sender: { name: 'Alex' }, mine: false, text, parts: [{ kind: 'text', text }] };
}

function testStore() { return new MemoryStore(); }
function pathOnly(path) { return path.split('?')[0]; }
function queryValue(path, key) { return new URLSearchParams(path.split('?')[1] || '').get(key) || ''; }

function messagingReferenceHandler({ source = 'lark', account = 'acct-b', capabilities = ['accounts', 'threads', 'topics', 'reactions', 'attachments', 'attachment_replies'], positions = {}, messageIds = {}, messageAccounts = {} } = {}) {
  return async (call) => {
    const path = pathOnly(call.path);
    const activeAccount = typeof account === 'function' ? account() : account;
    if (path === '/api/v1/messaging') return { sources: [{ id: source, name: 'Lark', capabilities }] };
    if (path === '/api/v1/messaging/' + source + '/accounts') return { account: activeAccount, default: activeAccount, accounts: [{ id: activeAccount, name: 'Work chat' }] };
    if (path === '/api/v1/messaging/' + source + '/status') return { account: activeAccount, configured: true, connected: true, signed_in: true, name: 'Work chat' };
    if (path === '/api/v1/messaging/' + source + '/me') return { account: activeAccount, user_id: 'user-a', name: 'Me' };
    if (path === '/api/v1/messaging/' + source + '/reactions/quick') return { keys: ['👍'] };
    if (/^\/api\/v1\/messaging\/[^/]+\/messages\/[^/]+\/thread$/.test(path)) {
      const id = decodeURIComponent(path.split('/')[6]);
      return { account: activeAccount, root: { ...message(id, '20', 'Topic root'), can_reply: true }, messages: [message('reply-1', '21', 'Topic reply')], has_older: false };
    }
    if (/^\/api\/v1\/messaging\/[^/]+\/messages\/[^/]+$/.test(path)) {
      const id = decodeURIComponent(path.split('/')[6]);
      return { account: messageAccounts[id] || activeAccount, message: { ...message(messageIds[id] || id, positions[id] || '55', 'Source message'), can_reply: true } };
    }
    if (/^\/api\/v1\/messaging\/[^/]+\/conversations\/[^/]+\/messages$/.test(path) && call.method === 'GET')
      return { account: activeAccount, messages: [message('m-source', queryValue(call.path, 'around') || '55', 'Source message')], has_older: false };
    if (/^\/api\/v1\/messaging\/[^/]+\/conversations\/[^/]+\/messages$/.test(path) && call.method === 'POST') return { message_id: 'sent-1' };
    return undefined;
  };
}

function makeHarness({ rows = [], details = {}, handle = async () => undefined, bytes = async () => ({ data: new ArrayBuffer(0), contentType: 'application/octet-stream' }), manager = 'work', features = ['messaging'] } = {}) {
  const state = { manager, generation: 4, profileId: 'profile-1', repo: undefined, views: new Map(), calls: [], byteCalls: [] };
  const local = testStore();
  const repo = new HubRepository(new EndpointConfig('https://hub.example.test', 'hub-1', '', '', manager), local);
  state.repo = repo;
  globalThis.__inboxRequest = async (call) => {
    state.calls.push(call);
    const custom = await handle(call, state);
    if (custom !== undefined) return custom;
    if (pathOnly(call.path) === '/api/v1/inbox' && queryValue(call.path, 'sources') === 'all') return { items: rows };
    if (pathOnly(call.path) === '/api/v1/messaging') return { sources: [{ id: 'chat', name: 'Chat', capabilities: ['accounts', 'threads', 'topics', 'reactions', 'attachments', 'attachment_replies'] }] };
    if (call.path.startsWith('/api/v1/inbox/') && call.method === 'GET') {
      const id = decodeURIComponent(call.path.split('/')[4].split('?')[0]);
      return details[id] || rows.find((entry) => entry.id === id) || item(id);
    }
    if (pathOnly(call.path) === '/api/v1/mail/accounts') return { accounts: [{ id: 'mail-a', email: 'mail-a@example.test' }] };
    if (/^\/api\/v1\/mail\/messages\//.test(call.path) && call.method === 'GET') {
      const uid = Number(call.path.split('/')[6].split('?')[0]);
      return { message: { account_id: 'mail-a', mailbox: 'INBOX', uid, message_id: '<m@example.test>', subject: 'Subject',
        from: { name: 'Sender', email: 'sender@example.test' }, to: [{ email: 'me@example.test' }], date: '2026-11-11T10:00:00Z',
        text: 'Original message', seen: false, attachments: [] } };
    }
    if (pathOnly(call.path) === '/api/v1/messaging/chat/accounts') return { account: 'chat-a', default: 'chat-a', accounts: [{ id: 'chat-a', name: 'Work chat' }] };
    if (call.path.startsWith('/api/v1/messaging/chat/status')) return { account: 'chat-a', configured: true, connected: true, signed_in: true, name: 'Work chat' };
    if (call.path.startsWith('/api/v1/messaging/chat/me')) return { account: 'chat-a', user_id: 'user-a', name: 'Me' };
    if (call.path.startsWith('/api/v1/messaging/chat/reactions/quick')) return { keys: ['👍'] };
    if (call.path.includes('/api/v1/messaging/chat/conversations/conversation-1/messages'))
      return { account: 'chat-a', messages: [message('m-1', '10', 'Hello'), message('m-2', '11', 'World')], has_older: false };
    if (pathOnly(call.path) === '/api/v1/mail/send') return { state: 'sent' };
    if (call.path.includes('/reply')) return details[call.path.split('/')[4]] || item('mail-1');
    if (pathOnly(call.path).endsWith('/done')) {
      const id = decodeURIComponent(call.path.split('/')[4]);
      const current = details[id] || rows.find((entry) => entry.id === id) || item(id);
      return { ...current, id, manager: queryValue(call.path, 'manager') || current.manager || manager,
        done_at: call.body.done ? '2026-11-11T10:00:00Z' : null };
    }
    if (pathOnly(call.path).endsWith('/handoff') && call.method === 'POST') {
      const id = decodeURIComponent(call.path.split('/')[4]);
      const current = details[id] || rows.find((entry) => entry.id === id) || item(id);
      const handoffs = Array.isArray(current.handoffs) ? current.handoffs : [];
      return { item: { ...current, handoffs: handoffs.concat([{ machine_id: 'server', session_id: 'main-session', at: '2026-11-11T10:00:00Z' }]) },
        session: { machine_id: 'server', session_id: 'main-session' } };
    }
    if (call.method === 'POST') return { message_id: 'sent-message' };
    return {};
  };
  globalThis.__inboxRequestBytes = async (call) => { state.byteCalls.push(call); return bytes(call, state); };
  const client = {
    connected: true, demo: false, features, profile: { id: state.profileId, manager },
    scope() { return 'hub:' + state.manager; },
    connectionGeneration() { return state.generation; },
    repo() { if (!this.connected) throw new Error('offline'); return state.repo; },
    captureView(key) {
      const scope = this.scope(), storageKey = scope + ':' + key;
      return {
        storageOwner: state.views, storageKey, epoch: 1, valid: () => true,
        read: async () => scope === this.scope() ? this.loadView(key) : state.views.get(storageKey) || '',
        write: async value => scope === this.scope() ? this.saveView(key, value) : state.views.set(storageKey, value),
        compareAndWrite: async (expected, value) => {
          if ((state.views.get(storageKey) || '') !== expected) throw new Error('request_updated');
          if (scope === this.scope()) await this.saveView(key, value);
          else state.views.set(storageKey, value);
        }
      };
    },
    async loadView(key) { return state.views.get(this.scope() + ':' + key) || ''; },
    async saveView(key, value) { state.views.set(this.scope() + ':' + key, value); }
  };
  return { state, client, repo, local, calls: state.calls, byteCalls: state.byteCalls };
}

async function waitFor(predicate, limit = 1000) {
  const until = Date.now() + limit;
  while (!predicate()) {
    if (Date.now() >= until) throw new Error('fixture did not reach the expected request');
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
}

test('todo source references open the native generic conversation at the resolved message and scope drafts by source', async () => {
  const f = makeHarness({ manager: 'personal', handle: messagingReferenceHandler() });
  const row = todoSourceRow({ manager: 'work' }), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  assert.equal(row.data().account, undefined, 'the Todo source contract does not carry an account');
  assert.equal(workspace.selected.kind, 'todo_source');
  assert.equal(workspace.selected.manager, 'work');
  assert.equal(workspace.selected.session, 'om_source');
  assert.equal(workspace.selected.detail, 'feishu');
  assert.equal(workspace.detail.conversation.source, 'lark');
  assert.equal(workspace.detail.conversation.id, 'oc_source');
  assert.equal(workspace.detail.account, 'acct-b');
  assert.equal(workspace.detail.conversation.account, 'acct-b');
  assert.equal(workspace.detail.conversation.start_position, '55');
  const sourceMessage = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om_source');
  assert.ok(sourceMessage);
  assert.equal(queryValue(sourceMessage.path, 'manager'), 'work');
  assert.equal(queryValue(sourceMessage.path, 'account'), 'acct-b');
  assert.equal(sourceMessage.manager, 'personal', 'the selected manager is scoped on the route while transport owner stays captured');
  const page = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/lark/conversations/oc_source/messages' && call.method === 'GET');
  assert.ok(page);
  assert.equal(queryValue(page.path, 'around'), '55');
  assert.equal(queryValue(page.path, 'account'), 'acct-b');
  assert.equal(queryValue(page.path, 'manager'), 'work');
  assert.equal(f.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);

  assert.equal(await workspace.processInbox(), false);
  assert.equal(await workspace.replyInbox('No synthetic reply', 'confirmation'), false);
  assert.equal(await workspace.handoff('No synthetic handoff'), undefined);
  assert.equal(f.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);

  workspace.setReplyDraft('Source scoped draft'); await workspace.draftWrite; await workspace.close();
  const restored = createInboxWorkspace(); await restored.open(f.client, row);
  assert.equal(restored.replyDraft, 'Source scoped draft');
  const otherSource = todoSourceRow({ messageId: 'om_other' });
  await restored.openRow(otherSource);
  assert.equal(restored.replyDraft, '', 'another message in the same chat has a separate draft');
  await restored.close();
});

test('todo source draft keys use the resolved account and only exact source or anchor identities', async () => {
  let activeAccount = 'acct-b';
  const f = makeHarness({ handle: messagingReferenceHandler({ account: () => activeAccount,
    positions: { om_source: '66', om_anchor: '77' }, messageIds: { om_source: 'om_other' } }) });
  const row = todoSourceRow({ anchor: 'om_anchor' }), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  assert.equal(workspace.detail.account, 'acct-b');
  assert.equal(workspace.detail.conversation.account, 'acct-b');
  const originRead = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om_source');
  const anchorRead = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om_anchor');
  assert.ok(originRead);
  assert.ok(anchorRead);
  const page = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/lark/conversations/oc_source/messages' && call.method === 'GET');
  assert.equal(queryValue(page.path, 'around'), '77', 'a mismatched source message id cannot choose the position');
  workspace.setReplyDraft('Account scoped draft'); await workspace.draftWrite; await workspace.close();

  activeAccount = 'acct-c';
  await workspace.open(f.client, row);
  assert.equal(workspace.detail.account, 'acct-c');
  assert.equal(workspace.replyDraft, '', 'a draft for the old default account is not restored');
  await workspace.close();

  activeAccount = 'acct-b';
  await workspace.open(f.client, row);
  assert.equal(workspace.replyDraft, 'Account scoped draft');
  await workspace.close();
});

test('a scoped todo source draft restores the exact native thread and reply target', async () => {
  const f = makeHarness({ handle: messagingReferenceHandler() });
  const row = todoSourceRow(), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  const sourceRoot = workspace.feedMessages.find((message) => message.id === 'm-source');
  assert.ok(sourceRoot);
  await workspace.openThread(sourceRoot);
  workspace.setThreadTarget('reply-1', true);
  workspace.setReplyDraft('Thread reply draft'); await workspace.draftWrite; await workspace.close();

  const restored = createInboxWorkspace(); await restored.open(f.client, row);
  assert.equal(restored.replyDraft, 'Thread reply draft');
  assert.equal(restored.threadRoot, 'm-source');
  assert.equal(restored.threadReplyTo, 'reply-1');
  assert.equal(restored.threadReply, true);
  assert.deepEqual(restored.feedMessages.map((message) => message.id), ['reply-1']);
  await restored.close();
});

test('todo source refuses a source message read when its confirmed account differs', async () => {
  const f = makeHarness({ handle: messagingReferenceHandler({ messageAccounts: { om_source: 'acct-other' } }) });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client, todoSourceRow());
  assert.equal(workspace.error, 'account_changed');
  assert.equal(workspace.hasConversation(), false);
  assert.equal(workspace.canSendGeneric(), false);
  assert.equal(f.calls.some((call) => pathOnly(call.path) === '/api/v1/messaging/lark/conversations/oc_source/messages'), false);
  await workspace.close();
});

test('a detail route mounted offline opens its pending row after the client becomes connected', async () => {
  const f = makeHarness({ handle: messagingReferenceHandler() });
  f.client.connected = false;
  const row = todoSourceRow(), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  assert.equal(workspace.error, 'offline');
  assert.equal(workspace.selectedKey, '');
  assert.equal(f.calls.length, 0);

  workspace.onDisconnected();
  f.state.generation++;
  f.state.repo = new HubRepository(new EndpointConfig('https://hub.example.test', 'hub-1', '', '', f.state.manager), f.local);
  f.client.connected = true;
  await workspace.reconnect(row);
  assert.equal(workspace.selected.kind, 'todo_source');
  assert.equal(workspace.selected.manager, 'work');
  assert.equal(workspace.selected.session, 'om_source');
  assert.equal(workspace.detail.account, 'acct-b');
  assert.ok(f.calls.some((call) => pathOnly(call.path) === '/api/v1/messaging/lark/conversations/oc_source/messages'));
  assert.equal(f.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);
  await workspace.close();
});

test('a replaced connected repository reloads the selected reference without losing its draft or filters', async () => {
  const f = makeHarness({ handle: messagingReferenceHandler() });
  const row = todoSourceRow(), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  const sourceRoot = workspace.feedMessages.find((message) => message.id === 'm-source');
  assert.ok(sourceRoot);
  await workspace.openThread(sourceRoot);
  workspace.setThreadTarget('reply-1', true);
  workspace.setReplyDraft('Reconnect draft'); await workspace.draftWrite;
  workspace.sourceFilter = 'lark'; workspace.accountFilter = 'acct-b'; workspace.statusFilter = 'done'; workspace.search = 'source';
  workspace.writeState = 'unknown';
  const oldRepo = f.state.repo, selectedKey = workspace.selected.key(), before = f.calls.length;
  f.client.connected = false; workspace.onDisconnected();
  f.state.generation++;
  f.state.repo = new HubRepository(new EndpointConfig('https://hub.example.test', 'hub-1', '', '', f.state.manager), f.local);
  f.client.connected = true;

  await workspace.reconnect(row);
  assert.notEqual(f.client.repo(), oldRepo);
  assert.equal(workspace.selected.key(), selectedKey);
  assert.equal(workspace.replyDraft, 'Reconnect draft');
  assert.equal(workspace.threadRoot, 'm-source');
  assert.equal(workspace.threadReplyTo, 'reply-1');
  assert.equal(workspace.threadReply, true);
  assert.deepEqual(workspace.feedMessages.map((message) => message.id), ['reply-1']);
  assert.equal(workspace.sourceFilter, 'lark');
  assert.equal(workspace.accountFilter, 'acct-b');
  assert.equal(workspace.statusFilter, 'done');
  assert.equal(workspace.search, 'source');
  assert.equal(workspace.writeState, 'unknown', 'reconnection does not retry an unresolved send');
  assert.ok(f.calls.slice(before).some((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om_source'));
  assert.equal(f.calls.slice(before).some((call) => call.method === 'POST'), false);
  await workspace.close();
});

test('todo thread references keep the actual thread ID and never guess it is a message ID', async () => {
  const f = makeHarness({ handle: messagingReferenceHandler() });
  const row = todoThreadRow(), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  assert.equal(row.data().account, undefined, 'the Todo thread contract does not carry an account');
  assert.equal(workspace.selected.kind, 'todo_thread');
  assert.equal(workspace.selected.detail, 'feishu');
  assert.equal(workspace.selected.session, 'omt_thread');
  assert.equal(workspace.referenceThreadId, 'omt_thread');
  assert.equal(workspace.detail.account, 'acct-b');
  assert.equal(workspace.detail.conversation.account, 'acct-b');
  assert.equal(workspace.hasConversation(), false);
  assert.equal(workspace.canSendGeneric(), false);
  assert.deepEqual(workspace.feedMessages, []);
  assert.equal(f.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);
  assert.equal(f.calls.some((call) => pathOnly(call.path).includes('/messages/omt_thread')), false);
  assert.equal(f.calls.some((call) => pathOnly(call.path) === '/api/v1/messaging/lark/conversations/oc_thread/messages'), false);
  const before = f.calls.length;
  assert.equal(await workspace.sendConversation('No guessed thread reply', 'omt_thread', true), false);
  assert.equal(await workspace.processInbox(), false);
  assert.equal(await workspace.replyInbox('No synthetic reply', 'confirmation'), false);
  assert.equal(await workspace.handoff('No synthetic handoff'), undefined);
  assert.equal(f.calls.length, before);
  await workspace.close();
});

test('an explicit root message opens and replies to exactly the bound native thread', async () => {
  const f = makeHarness({ manager: 'personal', handle: messagingReferenceHandler({ positions: { 'om-root': '20' } }) });
  const row = todoThreadRow({ rootMessageId: 'om-root', manager: 'work' }), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  assert.equal(workspace.hasConversation(), true);
  assert.equal(workspace.threadRoot, 'om-root');
  assert.equal(workspace.threadReplyTo, 'om-root');
  assert.equal(workspace.threadReply, true);
  assert.equal(workspace.canSendGeneric(), true);
  const threadRead = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om-root/thread');
  assert.ok(threadRead);
  assert.equal(queryValue(threadRead.path, 'manager'), 'work');
  assert.equal(queryValue(threadRead.path, 'account'), 'acct-b');
  assert.equal(await workspace.sendConversation('Reply in bound thread', 'om-root', true), true);
  const sent = f.calls.find((call) => call.method === 'POST' && pathOnly(call.path) === '/api/v1/messaging/lark/conversations/oc_thread/messages');
  assert.ok(sent);
  assert.equal(sent.body.reply_to, 'om-root');
  assert.equal(sent.body.thread, true);
  assert.equal(queryValue(sent.path, 'manager'), 'work');
  assert.equal(queryValue(sent.path, 'account'), 'acct-b');
  assert.equal(f.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);
  await workspace.close();
});

test('todo source fallback is Lark-only and thread capability gates root reads', async () => {
  const legacy = makeHarness({ features: [] });
  const larkRow = todoSourceRow();
  const legacyWorkspace = createInboxWorkspace(); await legacyWorkspace.open(legacy.client, larkRow);
  assert.equal(legacyWorkspace.hasConversation(), true);
  assert.ok(legacy.calls.some((call) => pathOnly(call.path) === '/api/v1/lark/conversations/oc_source/messages'));
  assert.equal(legacy.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);
  await legacyWorkspace.close();

  const nonLark = makeHarness({ features: [] });
  const other = createInboxWorkspace(); await other.open(nonLark.client, todoSourceRow({ channel: 'slack' }));
  assert.equal(other.hasConversation(), false);
  assert.equal(other.error, 'messaging_source_unavailable');
  assert.equal(nonLark.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/lark/')), false);
  assert.equal(nonLark.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);
  await other.close();

  const restricted = makeHarness({ handle: messagingReferenceHandler({ capabilities: ['accounts', 'reactions'] }) });
  const restrictedWorkspace = createInboxWorkspace();
  await restrictedWorkspace.open(restricted.client, todoThreadRow({ rootMessageId: 'om-root' }));
  assert.equal(restrictedWorkspace.hasConversation(), false);
  assert.equal(restrictedWorkspace.canSendGeneric(), false);
  assert.equal(restricted.calls.some((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om-root'), false);
  assert.equal(restricted.calls.some((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om-root/thread'), false);
  await restrictedWorkspace.close();
});

test('source, account, and open/done filters keep generic connector rows out of mail', async () => {
  const rows = [
    item('mail-1'),
    item('chat-row', { source: 'chat', account: 'chat-a', account_name: 'Work chat', conversation: { source: 'chat', id: 'conversation-1', account: 'chat-a' } }),
    item('github-row', { source: 'github', account: 'github', account_name: 'GitHub', connector: { thread: 'pr-1', label: 'Review requested', can_reply: false } }),
    item('mail-done', { done_at: '2026-11-10T10:00:00Z' })
  ];
  const f = makeHarness({ rows });
  const workspace = createInboxWorkspace(); await workspace.open(f.client);
  workspace.statusFilter = 'open';
  assert.deepEqual(workspace.filteredItems.map((entry) => entry.id), ['mail-1', 'chat-row', 'github-row']);
  workspace.sourceFilter = 'mail';
  assert.deepEqual(workspace.filteredItems.map((entry) => entry.id), ['mail-1']);
  workspace.sourceFilter = 'all'; workspace.accountFilter = 'chat-a';
  assert.deepEqual(workspace.filteredItems.map((entry) => entry.id), ['chat-row']);
  workspace.accountFilter = 'all'; workspace.statusFilter = 'done';
  assert.deepEqual(workspace.filteredItems.map((entry) => entry.id), ['mail-done']);
  assert.equal(workspace.isMail(rowFor(rows[2])), false);
  assert.ok(workspace.sourceOptions.includes('github'));
  await workspace.close();
});

test('mail rows and their loaded details show the named IMAP folder without changing the account filter', async () => {
  const message = mailDetail('filed');
  message.mail.mailbox = 'Projects/通知';
  const f = makeHarness({ rows: [message], details: { filed: message } });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client);
  const row = workspace.filteredItems[0];
  const expected = 'Mail · mail-a@example.test · Projects/通知';
  assert.equal(inboxRowSourceLabel(row.data(), 'Mail'), expected);
  assert.deepEqual(workspace.accountOptions, ['all', 'mail-a']);
  await workspace.openRow(row);
  assert.equal(inboxRowSourceLabel(workspace.selected.data(), 'Mail'), expected);
  for (const folder of [undefined, '', 'InBoX']) {
    assert.equal(inboxRowSourceLabel(item('default', {mail: {mailbox: folder}}), 'Mail'), 'Mail · mail-a@example.test');
  }
  assert.equal(inboxRowSourceLabel(item('spaces', {mail: {mailbox: ' INBOX '}}), 'Mail'), 'Mail · mail-a@example.test ·  INBOX ');
  await workspace.close();
});

test('a merged row keeps its manager on detail and conversation reads without changing profile selection', async () => {
  const chat = conversationDetail('cross-manager-chat', { fields: { manager: 'work' } });
  const f = makeHarness({ manager: 'personal', rows: [chat], details: { 'cross-manager-chat': chat } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client);
  const list = f.calls.find((call) => pathOnly(call.path) === '/api/v1/inbox');
  assert.ok(list);
  assert.equal(queryValue(list.path, 'manager'), 'personal');
  assert.equal(workspace.items[0].manager, 'work');
  await workspace.openRow(workspace.items[0]);
  assert.equal(f.client.profile.manager, 'personal');
  assert.equal(workspace.selected.manager, 'work');
  const detail = f.calls.find((call) => pathOnly(call.path) === '/api/v1/inbox/cross-manager-chat');
  assert.ok(detail);
  assert.equal(queryValue(detail.path, 'manager'), 'work');
  assert.equal(detail.manager, 'personal', 'the captured repository remains bound to the selected profile');
  const page = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/chat/conversations/conversation-1/messages');
  assert.ok(page);
  assert.equal(queryValue(page.path, 'manager'), 'work');
  assert.equal(f.client.profile.manager, 'personal');
  await workspace.close();
});

test('done, reopen, and handoff writes keep the selected row owner and route the acknowledged conversation', async () => {
  const detail = mailDetail('cross-manager-mail', 51, 'target-v1', { manager: 'work' });
  const f = makeHarness({ manager: 'personal', details: { 'cross-manager-mail': detail } });
  const workspace = createInboxWorkspace(), scoped = rowFor(detail); scoped.group=f.client.profile.id; await workspace.open(f.client, scoped);
  assert.equal(await workspace.processInbox(), true); assert.equal(workspace.selected.key(),scoped.key());
  assert.equal(await workspace.processInbox(), true);
  const target = await workspace.handoff('Review this with me');
  assert.ok(target);
  assert.equal(target.kind, 'conversation');
  assert.equal(target.id, 'main-session');
  assert.equal(target.session, 'main-session');
  assert.equal(target.machine, 'server');
  assert.equal(target.manager, 'work');
  assert.equal(workspace.selected.manager, 'work');
  assert.equal(workspace.detail.handoffs.length, 1);
  const writes = f.calls.filter((call) => call.method === 'POST');
  assert.deepEqual(writes.map((call) => [pathOnly(call.path), call.body.done]), [
    ['/api/v1/inbox/cross-manager-mail/done', true],
    ['/api/v1/inbox/cross-manager-mail/done', false],
    ['/api/v1/inbox/cross-manager-mail/handoff', undefined]
  ]);
  assert.deepEqual(writes.map((call) => queryValue(call.path, 'manager')), ['work', 'work', 'work']);
  assert.equal(f.client.profile.manager, 'personal');
  await workspace.close();
});

test('handoff recovers an ACK without a session target from the latest detail handoff', async () => {
  const detail = item('cross-manager-mail', { manager: 'work' });
  const f = makeHarness({ manager: 'personal', details: { 'cross-manager-mail': detail }, handle: async (call) => {
    if (call.method === 'POST' && pathOnly(call.path).endsWith('/handoff')) return { item: detail, session: {} };
    if (call.method === 'GET' && pathOnly(call.path) === '/api/v1/inbox/cross-manager-mail') return {
      ...detail, handoffs: [{ machine_id: 'server', session_id: 'recovered-main', at: '2026-11-11T10:00:00Z' }]
    };
    return undefined;
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(detail));
  const target = await workspace.handoff('Review this with me');
  assert.ok(target);
  assert.equal(target.id, 'recovered-main');
  assert.equal(target.manager, 'work');
  assert.equal(f.calls.filter((call) => call.method === 'POST' && pathOnly(call.path).endsWith('/handoff')).length, 1);
  assert.equal(f.calls.filter((call) => call.method === 'GET' && pathOnly(call.path) === '/api/v1/inbox/cross-manager-mail').length, 2);
  await workspace.close();
});

test('pending and unknown handoff receipts preserve the draft and block another send', async () => {
  for (const receipt of [
    { name: 'pending', failure: new HttpFailure(202, 'result_unknown', true, true) },
    { name: 'unknown', failure: new HttpFailure(0, 'result_unknown', true, false) }
  ]) {
    const detail = item('mail-1');
    const f = makeHarness({ details: { 'mail-1': detail }, handle: async (call) => {
      if (call.method === 'POST' && pathOnly(call.path).endsWith('/handoff')) throw receipt.failure;
      return undefined;
    } });
    const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(detail));
    assert.equal(await workspace.handoff('Review this with me'), undefined);
    assert.equal(workspace.writeState, receipt.name);
    assert.equal(workspace.handoffDraft, 'Review this with me');
    assert.equal(await workspace.handoff('Review this with me'), undefined);
    assert.equal(f.calls.filter((call) => call.method === 'POST' && pathOnly(call.path).endsWith('/handoff')).length, 1);
    await workspace.close();
  }
});

test('an acknowledged handoff with a failed target reread stays handed off', async () => {
  const detail = item('mail-1');
  let detailReads = 0;
  const f = makeHarness({ details: { 'mail-1': detail }, handle: async (call) => {
    if (call.method === 'POST' && pathOnly(call.path).endsWith('/handoff')) return { item: detail, session: {} };
    if (call.method === 'GET' && pathOnly(call.path) === '/api/v1/inbox/mail-1') {
      detailReads++;
      if (detailReads > 1) throw new HttpFailure(503, 'temporary');
      return detail;
    }
    return undefined;
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(detail));
  assert.equal(await workspace.handoff('Review this with me'), undefined);
  assert.equal(workspace.writeState, 'handed_off');
  assert.equal(workspace.handoffDraft, '');
  assert.equal(workspace.error, 'inbox_handoff_target_unavailable');
  assert.equal(detailReads, 2);
  assert.equal(f.calls.filter((call) => call.method === 'POST' && pathOnly(call.path).endsWith('/handoff')).length, 1);
  await workspace.close();
});

test('a confirmed mail reply sends the UID and version from the shown detail', async () => {
  const detail = mailDetail();
  const f = makeHarness({ rows: [detail], details: { 'mail-1': detail } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(detail));
  workspace.setReplyDraft('Approved response'); await workspace.draftWrite;
  const fingerprint = workspace.replyConfirmationSnapshot('Approved response');
  assert.equal(await workspace.replyInbox('Approved response', fingerprint), true);
  const sent = f.calls.find((call) => call.path.includes('/inbox/mail-1/reply'));
  assert.ok(sent);
  assert.match(sent.path, /manager=work$/);
  assert.equal(sent.body.expected_uid, 31);
  assert.equal(sent.body.expected_version, 'target-v1');
  assert.equal(sent.body.text, 'Approved response');
  await workspace.close();
});

test('a stale confirmed mail target refreshes detail and rejects the old confirmation', async () => {
  const first = mailDetail('mail-1', 31, 'target-v1');
  const next = mailDetail('mail-1', 32, 'target-v2');
  let detailReads = 0;
  const f = makeHarness({ rows: [first], details: { 'mail-1': first }, handle: async (call) => {
    if (call.path.includes('/api/v1/inbox/mail-1?manager=')) {
      detailReads++;
      return detailReads === 1 ? first : next;
    }
    if (call.path.includes('/inbox/mail-1/reply')) throw new HttpFailure(409, 'mail_reply_target_changed');
    return undefined;
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(first));
  workspace.setReplyDraft('Answer'); await workspace.draftWrite;
  const oldConfirmation = workspace.replyConfirmationSnapshot('Answer');
  assert.equal(await workspace.replyInbox('Answer', oldConfirmation), false);
  assert.equal(workspace.replyTargetChanged, true);
  assert.equal(workspace.replyTargetSnapshot(), JSON.stringify(['work', 'mail', 'mail-a', 'mail-a', 'INBOX', '32', 'target-v2', '', '', '', '', '', '', false, '',
    'inbox', '', '', '', '', '', '', '']));
  const replyCalls = f.calls.filter((call) => call.path.includes('/inbox/mail-1/reply'));
  assert.equal(replyCalls.length, 1);
  assert.equal(await workspace.replyInbox('Answer', oldConfirmation), false);
  assert.equal(f.calls.filter((call) => call.path.includes('/inbox/mail-1/reply')).length, 1);
  await workspace.close();
});

test('delayed detail from a replaced connection cannot update the selected item', async () => {
  const listItem = item('mail-1', { preview: 'List preview' });
  let releaseDetail, entered;
  const requestEntered = new Promise((resolve) => { entered = resolve; });
  const f = makeHarness({ rows: [listItem], handle: async (call) => {
    if (call.path.includes('/api/v1/inbox/mail-1?manager=')) {
      entered(); return new Promise((resolve) => { releaseDetail = resolve; });
    }
    return undefined;
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client);
  const opening = workspace.openRow(rowFor(listItem)); await requestEntered;
  f.state.generation++; f.state.manager = 'personal'; f.client.profile.manager = 'personal';
  workspace.onDisconnected();
    releaseDetail({ ...listItem, preview: 'Stale detail' });
  await opening;
  assert.equal(WirePreview(workspace.detail), 'List preview');
  await workspace.close();
});

function WirePreview(detail) { return typeof detail.preview === 'string' ? detail.preview : ''; }

test('a delayed reply completion from the old scope never uses the replacement repository', async () => {
  const detail = mailDetail();
  let releaseSend, entered;
  const requestEntered = new Promise((resolve) => { entered = resolve; });
  const f = makeHarness({ rows: [detail], details: { 'mail-1': detail }, handle: async (call) => {
    if (call.path.includes('/inbox/mail-1/reply')) {
      entered(); return new Promise((resolve) => { releaseSend = resolve; });
    }
    return undefined;
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(detail));
  const fingerprint = workspace.replyConfirmationSnapshot('A confirmed reply');
  const sending = workspace.replyInbox('A confirmed reply', fingerprint); await requestEntered;
  const oldRepo = f.state.repo;
  f.state.generation++; f.state.manager = 'personal'; f.client.profile.manager = 'personal';
  f.state.repo = new HubRepository(new EndpointConfig('https://other.example.test', 'hub-2', '', '', 'personal'), testStore());
  releaseSend({ ...detail, preview: 'Stale completion' });
  assert.equal(await sending, false);
  assert.equal(f.calls.filter((call) => call.path.includes('/inbox/mail-1/reply')).length, 1);
  assert.equal(f.state.repo === oldRepo, false);
  assert.equal(workspace.detail.preview, detail.preview);
  await workspace.close();
});

test('generic pagination keeps message IDs distinct and restores a target-scoped draft', async () => {
  const chat = conversationDetail();
  const f = makeHarness({ rows: [chat], details: { 'chat-1': chat }, handle: async (call) => {
    if (call.path.includes('/conversations/conversation-1/messages') && call.path.includes('before=opaque-cursor'))
      return { account: 'chat-a', messages: [message('m-0', '9', 'Older'), message('m-1', '10', 'Duplicate page copy')], has_older: false };
    if (call.path.includes('/conversations/conversation-1/messages'))
      return { account: 'chat-a', messages: [message('m-1', '10', 'Hello'), message('m-2', '11', 'World')], has_older: true, older_cursor: 'opaque-cursor' };
    return undefined;
  } });
  const row = rowFor(chat), workspace = createInboxWorkspace(); await workspace.open(f.client, row);
  assert.deepEqual(workspace.feedMessages.map((entry) => [entry.id, entry.position]), [['m-1', '10'], ['m-2', '11']]);
  await workspace.loadOlder();
  assert.deepEqual(workspace.feedMessages.map((entry) => [entry.id, entry.position]), [['m-0', '9'], ['m-1', '10'], ['m-2', '11']]);
  workspace.setThreadTarget('m-1', false); workspace.setReplyDraft('Draft reply'); await workspace.draftWrite;
  await workspace.close();
  const restored = createInboxWorkspace(); await restored.open(f.client, row);
  assert.equal(restored.replyDraft, 'Draft reply');
  assert.equal(restored.threadReplyTo, 'm-1');
  assert.equal(restored.threadReply, false);
  await restored.close();
});

test('generic message actions honor per-message reply and reaction permissions', async () => {
  const chat = conversationDetail();
  const restricted = { ...message('m-restricted', '10', 'Read only'), can_reply: false, can_react: false, reactions: [{ key: '👍', count: 1 }] };
  const f = makeHarness({ rows: [chat], details: { 'chat-1': chat }, handle: async (call) => {
    if (pathOnly(call.path) === '/api/v1/messaging/chat/conversations/conversation-1/messages')
      return { account: 'chat-a', messages: [restricted], has_older: false };
    return undefined;
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(chat));
  const target = workspace.feedMessages[0];
  assert.equal(workspace.canReplyToMessage(target), false);
  assert.equal(workspace.canReact(target), false);
  workspace.setThreadTarget(target.id, false);
  assert.equal(workspace.threadReplyTo, '');
  await workspace.close();
});

test('compose confirmation binds account and all recipients to the current draft', async () => {
  const f = makeHarness();
  const workspace = createInboxWorkspace(); await workspace.open(f.client);
  await workspace.openMailCompose();
  workspace.setMailComposeField('to', 'first@example.test');
  workspace.setMailComposeField('cc', 'copy@example.test');
  workspace.setMailComposeField('subject', 'Status');
  workspace.setMailComposeField('text', 'The approved message');
  await workspace.composeWrite;
  const old = workspace.mailComposeSnapshot(), oldConfirmation = workspace.mailComposeConfirmation(old);
  workspace.setMailComposeField('to', 'changed@example.test'); await workspace.composeWrite;
  assert.equal(await workspace.sendMailCompose(old, oldConfirmation), false);
  assert.equal(f.calls.filter((call) => pathOnly(call.path) === '/api/v1/mail/send').length, 0);
  const current = workspace.mailComposeSnapshot(), confirmation = workspace.mailComposeConfirmation(current);
  assert.equal(await workspace.sendMailCompose(current, confirmation), true);
  const send = f.calls.find((call) => pathOnly(call.path) === '/api/v1/mail/send');
  assert.deepEqual(send.body.to, [{ name: '', email: 'changed@example.test' }]);
  assert.deepEqual(send.body.cc, [{ name: '', email: 'copy@example.test' }]);
  assert.equal(send.body.account_id, 'mail-a');
  await workspace.close();
});

test('pending compose receipts retain the draft and prevent a second send after restore', async () => {
  const f = makeHarness({ handle: async (call) => pathOnly(call.path) === '/api/v1/mail/send' ? { state: 'pending' } : undefined });
  const workspace = createInboxWorkspace(); await workspace.open(f.client); await workspace.openMailCompose();
  workspace.setMailComposeField('to', 'first@example.test');
  workspace.setMailComposeField('subject', 'Status'); workspace.setMailComposeField('text', 'Keep this draft');
  await workspace.composeWrite;
  const first = workspace.mailComposeSnapshot();
  assert.equal(await workspace.sendMailCompose(first, workspace.mailComposeConfirmation(first)), false);
  assert.equal(workspace.mailComposeState, 'pending');
  assert.equal(workspace.mailComposeBlocked, true);
  workspace.closeMailCompose(); await workspace.openMailCompose();
  assert.equal(workspace.mailComposeText, 'Keep this draft');
  assert.equal(workspace.mailComposeBlocked, true);
  assert.equal(f.calls.filter((call) => pathOnly(call.path) === '/api/v1/mail/send').length, 1);
  await workspace.close();
});

test('a pending attachment upload blocks a different client ID for the same conversation', async () => {
  const chat = conversationDetail();
  let byteCount = 0;
  const f = makeHarness({ rows: [chat], details: { 'chat-1': chat },
    bytes: async () => {
      byteCount++;
      return { data: new TextEncoder().encode('{"state":"pending"}').buffer, contentType: 'application/json' };
    } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(chat));
  workspace.setAttachment(new InboxAttachmentDraft('notes.txt', 'text/plain', 'file', new TextEncoder().encode('hello').buffer));
  assert.equal(await workspace.sendAttachment(), false);
  assert.equal(workspace.writeState, 'pending');
  assert.ok(workspace.attachment);
  assert.equal(await workspace.sendAttachment(), false);
  assert.equal(byteCount, 1);
  assert.equal(f.byteCalls.length, 1);
  await workspace.close();
});

test('a superseded list metadata response cannot replace newer data or clear its loading state', async () => {
  let phase = 'initial', oldSources, newItems, enteredOld, enteredNew;
  const oldStarted = new Promise(resolve => { enteredOld = resolve; }), newStarted = new Promise(resolve => { enteredNew = resolve; });
  const f = makeHarness({ rows: [item('first')], handle: async call => {
    if (pathOnly(call.path) === '/api/v1/messaging' && phase === 'old') { enteredOld(); return new Promise(resolve => { oldSources = resolve; }); }
    if (pathOnly(call.path) === '/api/v1/inbox' && phase === 'new') { enteredNew(); return new Promise(resolve => { newItems = resolve; }); }
    if (pathOnly(call.path) === '/api/v1/messaging' && phase === 'new') return { sources: [{ id: 'fresh-source' }] };
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client);
  workspace.search = 'retain search'; workspace.sourceFilter = 'mail'; workspace.replyDraft = 'retain draft';
  phase = 'old'; const older = workspace.refresh(); await oldStarted;
  phase = 'new'; const latest = workspace.refresh(); await newStarted;
  oldSources({ sources: [{ id: 'obsolete-source' }] }); await older;
  assert.equal(workspace.loading, true); assert.notEqual(workspace.sourceDefinitions[0].id, 'obsolete-source');
  newItems({ items: [item('foreign', { manager: 'other-manager' }), item('newest')] }); await latest;
  assert.deepEqual(workspace.items.map(row => row.id), ['foreign', 'newest']);
  assert.equal(workspace.items[0].manager, 'other-manager'); assert.equal(workspace.sourceDefinitions[0].id, 'fresh-source');
  assert.equal(workspace.loading, false); assert.equal(workspace.search, 'retain search'); assert.equal(workspace.sourceFilter, 'mail');
  assert.equal(workspace.replyDraft, 'retain draft'); await workspace.close();
});

test('a late failed inbox read cannot overwrite a newer refresh with an error', async () => {
  let phase = 'initial', rejectOld, resolveNew, enteredOld, enteredNew;
  const oldStarted = new Promise(resolve => { enteredOld = resolve; }), newStarted = new Promise(resolve => { enteredNew = resolve; });
  const f = makeHarness({ rows: [item('first')], handle: async call => {
    if (pathOnly(call.path) !== '/api/v1/inbox') return undefined;
    if (phase === 'old') { enteredOld(); return new Promise((_resolve, reject) => { rejectOld = reject; }); }
    if (phase === 'new') { enteredNew(); return new Promise(resolve => { resolveNew = resolve; }); }
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client);
  phase = 'old'; const older = workspace.refresh(); await oldStarted;
  phase = 'new'; const latest = workspace.refresh(); await newStarted;
  rejectOld(new Error('obsolete_failure')); await older;
  assert.equal(workspace.loading, true); assert.equal(workspace.error, '');
  resolveNew({ items: [item('current')] }); await latest;
  assert.deepEqual(workspace.items.map(row => row.id), ['current']); assert.equal(workspace.error, ''); await workspace.close();
});

test('an inbox list refresh never dispatches through a repository replaced by a scope change', async () => {
  const f = makeHarness({ rows: [item('first')] }), workspace = createInboxWorkspace(); await workspace.open(f.client);
  f.calls.length = 0;
  f.state.repo = {};
  await workspace.refresh();
  assert.equal(f.calls.length, 0); assert.deepEqual(workspace.items.map(row => row.id), ['first']);
  await workspace.close();
});


test('refreshing an inbox detail preserves its captured Hub routing identity',async()=>{
 const data=item('scoped-detail'),{client}=makeHarness({rows:[data],details:{'scoped-detail':data}}),workspace=createInboxWorkspace(),row=rowFor(data);
 row.group=client.profile.id;await workspace.open(client,row);assert.equal(workspace.selected.key(),row.key());await workspace.close();
});


test('successful handoff keeps the captured Hub key for both direct and reread acknowledgments',async()=>{
 for(const direct of [true,false]){
  const data=item('scoped-handoff',{handoffs:[{machine_id:'server',session_id:'main-session'}]}),f=makeHarness({rows:[data],details:{'scoped-handoff':data},handle:async c=>c.method==='POST'&&pathOnly(c.path).endsWith('/handoff')?{item:data,session:direct?{machine_id:'server',session_id:'main-session'}:{}}:undefined}),w=createInboxWorkspace(),row=rowFor(data);
  row.group=f.client.profile.id;await w.open(f.client,row);const target=await w.handoff('Review');assert.equal(w.selected.key(),row.key());assert.equal(target.session,'main-session');assert.equal(f.calls.filter(c=>c.method==='POST'&&pathOnly(c.path).endsWith('/handoff')).length,1);await w.close();
 }
});


test('acknowledged reply retains the captured Hub key and clears its stored draft',async()=>{
 const data=mailDetail('scoped-reply'),f=makeHarness({rows:[data],details:{'scoped-reply':data}}),w=createInboxWorkspace(),row=rowFor(data);row.group=f.client.profile.id;await w.open(f.client,row);w.replyDraft='Reply once';w.setReplyDraft('Reply once');await w.draftWrite;
 assert.equal(await w.replyInbox('Reply once',w.replyConfirmationSnapshot('Reply once')),true);assert.equal(w.selected.key(),row.key());assert.equal(w.replyDraft,'');await w.close();
});

test('account lookup acquires send admission before awaiting and an unknown result cannot be cleared by Process',async()=>{
 const chat=conversationDetail();let hold=false,release;const gate=new Promise(resolve=>release=resolve);
 const f=makeHarness({rows:[chat],details:{'chat-1':chat},handle:async call=>{
  if(hold&&pathOnly(call.path)==='/api/v1/messaging/chat/me')await gate;
  if(call.method==='POST'&&pathOnly(call.path).endsWith('/messages'))throw new HttpFailure(0,'result_unknown',true);
 }});
 const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(chat));workspace.setReplyDraft('Keep this');await workspace.draftWrite;hold=true;
 const first=workspace.sendConversation('Keep this');assert.equal(workspace.writeState,'sending');assert.equal(workspace.canWrite(),false);
 assert.equal(await workspace.sendConversation('Keep this'),false);assert.equal(await workspace.processInbox(),false);assert.equal(await workspace.handoff('Keep this'),undefined);
 release();assert.equal(await first,false);assert.equal(workspace.writeState,'unknown');assert.equal(workspace.replyDraft,'Keep this');
 assert.equal(await workspace.processInbox(),false);assert.equal(await workspace.sendConversation('Keep this'),false);
 assert.equal(f.calls.filter(c=>c.method==='POST'&&pathOnly(c.path).endsWith('/messages')).length,1);await workspace.close();
});

test('attachment account lookup and a hidden handoff share the write gate',async()=>{
 for(const operation of ['attachment','handoff']){
  const chat=conversationDetail();let hold=false,release;const gate=new Promise(resolve=>release=resolve);
  const f=makeHarness({rows:[chat],details:{'chat-1':chat},handle:async call=>{
   if(hold&&operation==='attachment'&&pathOnly(call.path)==='/api/v1/messaging/chat/me')await gate;
   if(hold&&operation==='handoff'&&pathOnly(call.path).endsWith('/handoff')){await gate;throw new HttpFailure(0,'result_unknown',true);}
  },bytes:async()=>({data:new TextEncoder().encode('{"state":"pending"}').buffer,contentType:'application/json'})});
  const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(chat));workspace.setAttachment(new InboxAttachmentDraft('notes.txt','text/plain','file',new TextEncoder().encode('synthetic').buffer));hold=true;
  const first=operation==='attachment'?workspace.sendAttachment():workspace.handoff('Synthetic handoff');
  assert.equal(workspace.canWrite(),false,operation);assert.equal(await workspace.sendConversation('Do not resend'),false);assert.equal(await workspace.sendAttachment(),false);assert.equal(await workspace.processInbox(),false);
  release();await first;assert.equal(workspace.writeState,operation==='attachment'?'pending':'unknown');assert.equal(workspace.canWrite(),false);
  assert.equal(await workspace.processInbox(),false);assert.equal(await workspace.handoff('Do not resend'),undefined);
  assert.equal(f.byteCalls.length,operation==='attachment'?1:0);assert.equal(f.calls.filter(c=>c.method==='POST'&&pathOnly(c.path).endsWith('/handoff')).length,operation==='handoff'?1:0);await workspace.close();
 }
});

test('disconnect distinguishes a known-unsent account lookup from an outbound write',async()=>{
 for(const phase of ['lookup','outbound']){
  const chat=conversationDetail();let hold=false,release;const gate=new Promise(resolve=>release=resolve);
  const f=makeHarness({rows:[chat],details:{'chat-1':chat},handle:async call=>{
   if(hold&&((phase==='lookup'&&pathOnly(call.path).endsWith('/me'))||(phase==='outbound'&&call.method==='POST'&&pathOnly(call.path).endsWith('/messages'))))await gate;
  }});
  const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(chat));workspace.setReplyDraft('Retained');await workspace.draftWrite;hold=true;
  const request=workspace.sendConversation('Retained');
  if(phase==='outbound')await waitFor(()=>f.calls.some(c=>c.method==='POST'&&pathOnly(c.path).endsWith('/messages')));
  workspace.onDisconnected();f.state.generation++;hold=false;release();await request;
  assert.equal(workspace.writeState,phase==='lookup'?'failed':'unknown');await workspace.reconnect();
  assert.equal(workspace.writeState,phase==='lookup'?'failed':'unknown');assert.equal(workspace.canWrite(),phase==='lookup');assert.equal(workspace.replyDraft,'Retained');await workspace.close();
 }
});

test('an attachment freezes its confirmed reply target before the account lookup',async()=>{
 const chat=conversationDetail();let hold=false,release;const gate=new Promise(resolve=>release=resolve);
 const f=makeHarness({rows:[chat],details:{'chat-1':chat},handle:async call=>{if(hold&&pathOnly(call.path).endsWith('/me'))await gate;},bytes:async()=>({data:new TextEncoder().encode('{}').buffer,contentType:'application/json'})});
 const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(chat));workspace.setThreadTarget('m-1',true);
 workspace.setAttachment(new InboxAttachmentDraft('notes.txt','text/plain','file',new TextEncoder().encode('synthetic').buffer));hold=true;
 const request=workspace.sendAttachment();workspace.threadReplyTo='';workspace.threadReply=false;release();await request;
 assert.equal(f.byteCalls.length,1);assert.equal(queryValue(f.byteCalls[0].path,'reply_to'),'m-1');assert.equal(queryValue(f.byteCalls[0].path,'thread'),'1');await workspace.close();
});

test('a non-generic reply keeps its capability visible while an uncertain write blocks submission',async()=>{
 const data=mailDetail();const f=makeHarness({rows:[data],details:{'mail-1':data}});const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));
 workspace.replyDraft='Do not hide';workspace.writeState='unknown';assert.equal(workspace.canReplyToItem(),true);assert.equal(workspace.canWrite(),false);
 assert.equal(await workspace.replyInbox('Do not hide',workspace.replyConfirmationSnapshot('Do not hide')),false);assert.equal(workspace.replyDraft,'Do not hide');assert.equal(workspace.writeState,'unknown');await workspace.close();
});

test('disconnect during journal admission prevents every old item write from reaching transport',async()=>{
 for(const operation of ['conversation','reply','process','handoff']){
  const data=operation==='conversation'?conversationDetail():mailDetail();const f=makeHarness({rows:[data],details:{[data.id]:data}});const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));
  let entered,release;const started=new Promise(resolve=>entered=resolve),gate=new Promise(resolve=>release=resolve),begin=f.repo.mutations.begin.bind(f.repo.mutations);
  f.repo.mutations.begin=async(...args)=>{entered();await gate;return begin(...args);};
  const request=operation==='conversation'?workspace.sendConversation('Synthetic'):operation==='reply'?workspace.replyInbox('Synthetic',workspace.replyConfirmationSnapshot('Synthetic')):operation==='process'?workspace.processInbox():workspace.handoff('Synthetic');
  await started;workspace.onDisconnected();f.state.generation++;release();await request;await workspace.reconnect();
  assert.equal(f.calls.filter(call=>call.method==='POST').length,0,operation);assert.equal(workspace.writeState,'failed',operation);assert.equal(workspace.canWrite(),true,operation);await workspace.close();
 }
});

test('processing and malformed attachment receipts retain uncertain-write protection',async()=>{
 for(const outcome of ['pending','unknown']){
  const data=mailDetail();const f=makeHarness({rows:[data],details:{[data.id]:data},handle:async call=>{
   if(call.method==='POST'&&pathOnly(call.path).endsWith('/done'))throw new HttpFailure(202,'result_unknown',true,outcome==='pending');
  }});const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));assert.equal(await workspace.processInbox(),false);assert.equal(workspace.writeState,outcome);assert.equal(await workspace.processInbox(),false);assert.equal(workspace.canWrite(),false);await workspace.close();
 }
 for(const bytes of [new Uint8Array([255]),new TextEncoder().encode(JSON.stringify({extra:'x'.repeat(4*1024*1024)})),...['not JSON','','null','[]','42','"receipt"','{"message_id":42}','{"message_id":null}',JSON.stringify({message_id:'x'.repeat(201)})].map(value=>new TextEncoder().encode(value))]){
  const data=conversationDetail();const f=makeHarness({rows:[data],details:{[data.id]:data},bytes:async()=>({data:bytes.buffer,contentType:'application/json'})});const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));
  workspace.setAttachment(new InboxAttachmentDraft('notes.txt','text/plain','file',new TextEncoder().encode('synthetic').buffer));assert.equal(await workspace.sendAttachment(),false);assert.equal(workspace.writeState,'unknown');assert.equal(await workspace.sendAttachment(),false);assert.equal(f.byteCalls.length,1);assert.equal(workspace.canWrite(),false);await workspace.close();
 }
});

test('a successful reply stays sent if later local draft cleanup fails',async()=>{
 const data=conversationDetail();const f=makeHarness({rows:[data],details:{[data.id]:data}});const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));workspace.replyDraft='One synthetic message';workspace.persistDraft=async()=>{throw new Error('local storage unavailable');};
 assert.equal(await workspace.sendConversation('One synthetic message'),true);assert.equal(workspace.writeState,'sent');assert.equal(workspace.replyDraft,'');assert.equal(f.calls.filter(call=>call.method==='POST'&&pathOnly(call.path).endsWith('/messages')).length,1);await workspace.close();
});

test('a new write resets outbound admission after a successful write in the same workspace',async()=>{
 for(const operation of ['reply','process','handoff']){
  const data=mailDetail();const f=makeHarness({rows:[data],details:{[data.id]:data}});const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));
  assert.equal(await workspace.replyInbox('First',workspace.replyConfirmationSnapshot('First')),true);
  let entered,release;const started=new Promise(resolve=>entered=resolve),gate=new Promise(resolve=>release=resolve),begin=f.repo.mutations.begin.bind(f.repo.mutations);
  f.repo.mutations.begin=async(...args)=>{entered();await gate;return begin(...args);};
  const request=operation==='reply'?workspace.replyInbox('Second',workspace.replyConfirmationSnapshot('Second')):operation==='process'?workspace.processInbox():workspace.handoff('Second');
  await started;workspace.onDisconnected();f.state.generation++;release();await request;await workspace.reconnect();
  assert.equal(workspace.writeState,'failed',operation);assert.equal(workspace.canWrite(),true,operation);assert.equal(f.calls.filter(call=>call.method==='POST').length,1,operation);await workspace.close();
 }
});

test('a reply receipt for a different item is uncertain and cannot leave an actionable sending state',async()=>{
 const data=mailDetail();const f=makeHarness({rows:[data],details:{[data.id]:data},handle:async call=>call.method==='POST'&&pathOnly(call.path).endsWith('/reply')?{item:mailDetail('another-item')}:undefined});
 const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));workspace.setReplyDraft('Keep this');await workspace.draftWrite;
 assert.equal(await workspace.replyInbox('Keep this',workspace.replyConfirmationSnapshot('Keep this')),false);assert.equal(workspace.writeState,'unknown');assert.equal(workspace.replyDraft,'Keep this');assert.equal(workspace.canWrite(),false);await workspace.close();
 const reopened=createInboxWorkspace();await reopened.open(f.client,rowFor(data));assert.equal(reopened.replyDraft,'Keep this');
 assert.equal(await reopened.replyInbox('Keep this',reopened.replyConfirmationSnapshot('Keep this')),false);assert.equal(reopened.writeState,'unknown');
 assert.equal(f.calls.filter(call=>call.method==='POST'&&pathOnly(call.path).endsWith('/reply')).length,1);await reopened.close();
});


test('attachment receipt accepts an empty object or a bounded Unicode message id without resending',async()=>{
 for(const receipt of [{},{message_id:'m-1'},{message_id:'😀'.repeat(200)}]){
  const data=conversationDetail();const f=makeHarness({rows:[data],details:{[data.id]:data},bytes:async()=>({data:new TextEncoder().encode(JSON.stringify(receipt)).buffer,contentType:'application/json'})});
  const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));workspace.setAttachment(new InboxAttachmentDraft('notes.txt','text/plain','file',new TextEncoder().encode('synthetic').buffer));
  assert.equal(await workspace.sendAttachment(),true);assert.equal(workspace.writeState,'sent');assert.equal(workspace.attachment,undefined);assert.equal(f.byteCalls.length,1);assert.equal(await workspace.sendAttachment(),false);assert.equal(f.byteCalls.length,1);await workspace.close();
 }
});

test('item writes keep malformed receipts unknown across restored storage without clearing drafts or dispatching twice', async () => {
  const session = { machine_id: 'server', session_id: 'untrusted-target' };
  for (const operation of ['reply', 'done', 'handoff']) {
    const receipts = ['', '{}', 'null', '[]', '42', '""', '{"id":""}', '{"id":42}', '{"id":"other-item"}',
      '{"item":{}}', '{"item":null}', '{"id":"mail-1","item":null}', '{"id":"mail-1","item":{}}', '{"item":[]}', '{"item":{"id":42}}', JSON.stringify({ item: { id: 'other-item' }, session })];
    if (operation === 'handoff') receipts.push(JSON.stringify({ id: 'mail-1', session }));
    for (const raw of receipts) {
      const data = mailDetail(), f = makeHarness({ rows: [data], details: { [data.id]: data } });
      const originalRequest = f.repo.transport.request.bind(f.repo.transport);
      f.repo.transport.request = async (path, method = 'GET', body = '', op = '') => {
        if (method === 'POST' && pathOnly(path).endsWith('/' + operation)) {
          f.calls.push({ path, method, body: body ? JSON.parse(body) : {}, op });
          return raw;
        }
        return originalRequest(path, method, body, op);
      };
      const run = (workspace) => operation === 'reply' ? workspace.replyInbox('Retain this draft', workspace.replyConfirmationSnapshot('Retain this draft')) :
        operation === 'done' ? workspace.processInbox() : workspace.handoff('Retain this draft');
      const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(data));
      workspace.setReplyDraft('Retain this draft'); await workspace.draftWrite;
      assert.equal(await run(workspace), operation === 'handoff' ? undefined : false, operation + ':' + raw);
      assert.equal(workspace.writeState, 'unknown'); assert.equal(workspace.replyDraft, 'Retain this draft');
      if (operation === 'handoff') assert.equal(workspace.handoffDraft, 'Retain this draft');
      const blocked = f.repo.mutations.blocked(); assert.equal(blocked.length, 1); assert.equal(blocked[0].state, 'unknown');
      await workspace.close();

      // A new store owner must restore the persisted journal, rather than use its in-memory records.
      const restoredLocal = { get: key => f.local.get(key), put: (key, value) => f.local.put(key, value), remove: key => f.local.remove(key) };
      const restoredRepo = new HubRepository(new EndpointConfig('https://hub.example.test', 'hub-1', '', '', 'work'), restoredLocal);
      f.state.repo = restoredRepo;
      const reopened = createInboxWorkspace(); await reopened.open(f.client, rowFor(data));
      assert.equal(reopened.replyDraft, 'Retain this draft');
      assert.equal(await run(reopened), operation === 'handoff' ? undefined : false);
      assert.equal(reopened.writeState, 'unknown'); assert.equal(restoredRepo.mutations.blocked()[0].state, 'unknown');
      assert.equal(f.calls.filter(call => call.method === 'POST').length, 1, operation + ':' + raw);
      assert.equal(reopened.replyDraft, 'Retain this draft'); await reopened.close();
    }
  }
});

test('reply and process accept a matching direct entry or item envelope before completing their journal', async () => {
  for (const operation of ['reply', 'done']) for (const wrapped of [false, true]) {
    const data = mailDetail(), updated = { ...data, done: operation === 'done' };
    const f = makeHarness({ rows: [data], details: { [data.id]: data }, handle: async call =>
      call.method === 'POST' && pathOnly(call.path).endsWith('/' + operation) ? (wrapped ? { item: updated } : updated) : undefined });
    const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(data));
    workspace.setReplyDraft('One reply'); await workspace.draftWrite;
    assert.equal(operation === 'reply' ? await workspace.replyInbox('One reply', workspace.replyConfirmationSnapshot('One reply')) : await workspace.processInbox(), true);
    assert.equal(workspace.detail.id, data.id); assert.equal(f.repo.mutations.blocked().length, 0);
    if (operation === 'reply') { assert.equal(workspace.writeState, 'sent'); assert.equal(workspace.replyDraft, ''); }
    else assert.equal(workspace.detail.done, true);
    await workspace.close();
  }
});

test('the phone Inbox bar honors Hub status, legacy triage, Done and the stored search choice', () => {
  const workspace=createInboxWorkspace();
  const make=(id,extra={})=>rowFor({id,title:id,source:'lark',account:'a',...extra});
  workspace.items=[make('review',{status:'action',tier:'noise'}),make('processing',{status:'working'}),
    make('report',{tier:'fyi'}),make('bulk',{tier:'noise'}),make('before-triage',{tier:'working'}),
    make('archived',{tier:'action',done_at:'2026-11-17T04:00:00Z'})];
  assert.equal(inboxTier({status:'unrecognized',tier:'noise'}),'noise');
  const view=()=>workspace.listView();
  assert.deepEqual(view().choices.map(x=>[x.key,x.count]),[['action',2],['working',1],['fyi',1],['noise',1],['done',1],['all',0]]);
  assert.deepEqual(workspace.filteredItems.map(x=>x.id),['review','before-triage']);
  workspace.statusFilter='fyi';workspace.setSearch('archived');
  assert.equal(workspace.statusFilter,'all');assert.deepEqual(workspace.filteredItems.map(x=>x.id),['archived']);
  workspace.statusFilter='done';workspace.setSearch('');assert.equal(workspace.statusFilter,'fyi');
  workspace.statusFilter='all';assert.deepEqual(view().sections.map(x=>x.key),['action','working','fyi','noise','done']);
  workspace.sourceFilter='mail';workspace.statusFilter='working';
  assert.deepEqual(view().choices.map(x=>x.key),['action','working','all']);
});

test('Inbox groups each open card under its source, orders Agent requests by their own time and searches their own text',async()=>{
  const rows=[{id:'dm',source:'lark',account:'chat',kind:'dm',title:'A message',tier:'action'},
    {id:'thread',source:'mail',account:'box',kind:'mail',title:'A thread',tier:'action'},
    {id:'topic',source:'lark',account:'chat',kind:'bot',title:'A group discussion',tier:'action'}];
  const q=(id,kind,time,extra={})=>({id,kind,manager:'work',machine_id:'machine',session_id:'session',session_title:'Review',created_at:time,...extra});
  const asks=[q('q','question','2026-01-02T11:00Z',{questions:[{question:'Which format?'}]}),
    q('p','plan','2026-01-02T10:00Z',{plan:'\n ## Support photos\n\n1. Details'}),
    q('cmd','permission','2026-01-02T12:00Z',{tool_name:'Bash',tool_input:{command:'swift test'}}),
    q('muted','plan','2026-01-02T09:00Z',{muted:true})];
  const f=makeHarness({rows,handle:async call=>{
    if (pathOnly(call.path)==='/api/v1/interactions') return {interactions:asks};
    if (pathOnly(call.path)==='/api/v1/mail/accounts') return {accounts:[{id:'box',email:'me@example.com'}]};
  }});
  const session=ResourceRow.from({session_id:'session',machine_id:'machine',manager:'work',title:'Recent chat title',last_text:'Last chat text'},'session');
  session.group=f.client.profile.id; f.client.sessions=[session];
  const workspace=createInboxWorkspace();await workspace.open(f.client);await waitFor(()=>workspace.waitingAgents.length===3 && workspace.filterAddresses.box);
  const section=workspace.listView().sections[0];
  assert.deepEqual(section.groups.map(g=>[g.key,g.rows.length]),[['agents',3],['lark',2],['mail:box',1]]);
  assert.deepEqual(section.groups[0].rows.map(row=>row.detail),['Support photos','Which format?','swift test']);
  assert.deepEqual(section.groups[0].rows.map(row=>row.title),['Review','Review','Review']);
  assert.equal(workspace.filterAccountName('box'),'me@example.com');assert.deepEqual(workspace.sourceAccounts,['box']);
  workspace.setSearch('Which format');assert.deepEqual(workspace.filteredItems.map(row=>row.detail),['Which format?']);
  workspace.setSearch('');workspace.kindFilter='agent';assert.equal(workspace.filteredItems.length,3);
  workspace.kindFilter='group';assert.deepEqual(workspace.filteredItems.map(row=>row.id),['topic']);
  workspace.kindFilter='dm';assert.deepEqual(workspace.filteredItems.map(row=>row.id),['dm']);
  workspace.kindFilter='';workspace.accountFilter='box';assert.deepEqual(workspace.filteredItems.map(row=>row.id),['thread']);
  await workspace.close();
});

test('server done cursors are read in order, overlapping recent rows win, and duplicate history pages stop',async()=>{
  const seen=[];
  const old={id:'old',title:'Earlier',source:'mail',account:'a',done_at:'2026-11-11T06:00:00Z'};
  const current={...old,id:'current',title:'Current',done_at:'2026-11-16T06:00:00Z'};
  const f=makeHarness({rows:[current],handle:async req=>{
    const path=pathOnly(req.path);
    if (path==='/api/v1/inbox/done/days') return {days:[{day:'2026-11-11',count:1}]};
    if (path!=='/api/v1/inbox/done')return undefined;
    seen.push(req.path);return {items:[{...current,title:'Stale copy'},old],next:{before:old.done_at,before_id:'old'}};
  }});
  const workspace=createInboxWorkspace();await workspace.open(f.client);workspace.statusFilter='done';
  await workspace.loadOlderDone();await workspace.loadOlderDone();await workspace.loadOlderDone();
  assert.deepEqual(workspace.filteredItems.map(x=>x.title),['Current','Earlier']);assert.equal(seen.length,2);
  assert.equal(queryValue(seen[1],'before_id'),'old');assert.equal(queryValue(seen[1],'manager'),'work');assert.equal(workspace.historyEnded,true);
  await workspace.close();
});

test('an outstanding history request cannot populate a closed or newly bound Inbox',async()=>{
  let entered,finish;const arrived=new Promise(r=>{entered=r});
  const f=makeHarness({handle:async req=>{
    if(pathOnly(req.path)!=='/api/v1/inbox/done')return undefined;
    entered();return new Promise(r=>{finish=r});
  }});
  const workspace=createInboxWorkspace();await workspace.open(f.client);
  const loading=workspace.loadOlderDone();await arrived;await workspace.close();
  finish({items:[{id:'old',source:'mail',done_at:'2026-11-12T00:00:00Z'}]});await loading;
  assert.deepEqual(workspace.doneItems,[]);
});

test('grouping open Inbox items by local calendar day keeps waiting Agents first and restores source grouping', () => {
  const workspace = createInboxWorkspace();
  const now = new Date(2026, 10, 23, 1, 15);
  function dated(id, days, source = 'lark') {
    const date = new Date(now.getFullYear(), now.getMonth(), now.getDate()-days, 23, 30);
    return rowFor({id, title:id, source, account:'mailbox', tier:'action', updated_at:date.toISOString()});
  }
  const waiting = ResourceRow.from({session_id:'s',machine_id:'m',title:'Agent'},'session');
  workspace.waitingAgents = [waiting];
  workspace.items = [dated('last week',7), dated('two days',2,'mail'), dated('today',0), dated('yesterday',1),
    dated('six days',6), dated('last month',30), dated('today later',-1,'mail'), rowFor({id:'undated',title:'undated',source:'lark'})];
  const timed = workspace.listView('', () => '', true, now).sections[0];
  assert.deepEqual(timed.groups.map(g => g.key), ['agents','time:today','time:yesterday','time:d:2026-11-21','time:d:2026-11-17','time:week','time:month']);
  assert.deepEqual(timed.groups[0].rows, [waiting]);
  assert.deepEqual(timed.groups[1].rows.map(r => r.id), ['today','today later']);
  assert.deepEqual(timed.groups.at(-1).rows.map(r => r.id), ['last month','undated']);
  assert.deepEqual(workspace.listView().sections[0].groups.map(g => g.key), ['agents','lark','mail:mailbox']);
  workspace.kindFilter='agent';
  assert.deepEqual(workspace.listView('', () => '', true, now).sections[0].groups, []);
  assert.equal(workspace.filteredItems[0], waiting);
});

test('Inbox time grouping preserves applied filters, does not add a heading to a single open bucket, and leaves in-progress rows flat', () => {
  const workspace = createInboxWorkspace();
  const now = new Date(2026,10,23,12);
  workspace.items=['action','working'].flatMap(tier => ['lark','mail'].map(source =>
    rowFor({id: tier+source, title: tier+source, tier, status:tier, source, account:'work', updated_at:now.toISOString()})));
  workspace.sourceFilter='lark';
  const only = workspace.listView('', () => '', true, now).sections[0];
  assert.deepEqual(only.groups, []); assert.deepEqual(only.rows.map(r=>r.id),['actionlark']);
  workspace.sourceFilter='all'; workspace.statusFilter='working';
  const working = workspace.listView('', () => '', true, now).sections[0];
  assert.deepEqual(working.groups, []); assert.equal(working.rows.length,2);
});

test('both compact Inbox list routes select the phone presentation and keep source details separate', () => {
  const source=readFileSync(new URL('../entry/src/main/ets/pages/Index.ets',import.meta.url),'utf8');
  const calls=source.split('InboxWorkspacePage({').slice(1);
  assert.equal(calls.length,2);
  for (const call of calls) {
    const argumentsLine=call.split('\n')[0];
    const binding=/\bphoneList:\s*([^,}]+)/.exec(argumentsLine);
    assert.ok(binding, 'each Inbox entry passes its phone presentation');
    const phoneList=new Function('name','return '+binding[1]);
    assert.equal(phoneList.call({wide:()=>false},'resources'),true);
    assert.equal(phoneList.call({wide:()=>true},'resources'),false);
    if (argumentsLine.includes("'resources'")) {
      for (const detail of ['inbox','todo_source','todo_thread']) {
        assert.equal(phoneList.call({wide:()=>false},detail),false);
      }
    }
  }
});

test('InboxWorkspace decodes Stage 1/2/3 linked_tasks, follow targets, now states, and connector thread_state with suggested excluded from list status_line', async () => {
  const detailRecord = {
    ...item('inb-1', {
      now: 'done_superseded',
      connector: { thread: 'gh-42', thread_state: 'merged', label: 'PR #42' },
      follow: {
        target_kind: 'task',
        task_id: 'task-c1',
        check_at: '2026-12-08T09:00:00Z',
        note: 'Verify deploy'
      },
      linked_tasks: [
        {
          id: 'task-s1',
          title: 'Suggested candidate',
          phase: 'working',
          via: 'link',
          link_id: 'lnk-s1',
          link_state: 'suggested',
          source_kind: 'judge',
          confidence: 'medium',
          progress_state: 'working',
          status_line: 'MUST NEVER LEAK TO LIST ROW'
        },
        {
          id: 'task-c1',
          title: 'Ship auth fix',
          phase: 'working',
          via: 'link',
          link_id: 'lnk-c1',
          link_state: 'confirmed',
          source_kind: 'manual',
          confidence: 'high',
          progress_state: 'working',
          progress_summary: 'Running integration tests',
          progress_on: 'CI suite',
          progress_at: '2026-12-07T08:30:00Z',
          leader_name: 'Auth Leader',
          leader_machine_id: 'mac-1',
          leader_session_id: 'sess-9',
          status_line: 'Auth Leader · Running integration tests'
        }
      ]
    })
  };
  const f = makeHarness({
    rows: [detailRecord],
    details: { 'inb-1': detailRecord },
    features: ['messaging', 'tasks_inbox_v1']
  });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client);
  assert.equal(workspace.items.length, 1);
  const row = workspace.items[0];
  const primary = workspace.rowPrimaryConfirmedTask(row);
  assert.ok(primary);
  assert.equal(primary.id, 'task-c1');
  assert.equal(primary.status_line, 'Auth Leader · Running integration tests');
  assert.equal(workspace.rowNowState(row), 'done_superseded');
  assert.equal(workspace.rowConnectorThreadState(row), 'merged');
  const rowTarget = workspace.rowFollowTarget(row);
  assert.deepEqual(rowTarget, {
    kind: 'task',
    taskId: 'task-c1',
    externalRef: '',
    label: 'Ship auth fix',
    checkAt: '2026-12-08T09:00:00Z',
    note: 'Verify deploy'
  });

  await workspace.openRow(row);
  assert.equal(workspace.detailLinkedTasks.length, 2);
  assert.equal(workspace.detailNowState, 'done_superseded');
  assert.equal(workspace.detailConnectorThreadState, 'merged');
  assert.equal(workspace.detailFollow?.target_kind, 'task');
  assert.equal(workspace.detailFollowTarget()?.label, 'Ship auth fix');
});

test('InboxWorkspace TaskInboxRoutes governance covers confirm, dismiss, unlink, rebind, stop-following, header preservation, role gating, concurrency, 401 reportError, and admit guards', async () => {
  const reportedErrors = [];
  let currentTasks = [
    { id: 't-sug', title: 'Candidate', phase: 'idle', via: 'link', link_state: 'suggested', link_id: 'l-1' },
    { id: 't-conf', title: 'Confirmed', phase: 'working', via: 'link', link_state: 'confirmed', link_id: 'l-2', status_line: 'Working' },
    { id: 't-ent', title: 'Followed PR', phase: 'working', via: 'entity', binding_id: 'bind-7', following: true, link_state: 'confirmed' }
  ];
  let failMode = '';
  let holdConfirm;

  const f = makeHarness({
    manager: 'work',
    features: ['messaging', 'tasks_inbox_v1'],
    handle: async (call) => {
      const p = pathOnly(call.path);
      if (p === '/api/v1/inbox/inb-gov' && call.method === 'GET') {
        return { ...item('inb-gov', { manager: 'work', linked_tasks: currentTasks }) };
      }
      if (p === '/api/v1/tasks/t-sug/inbox-items/inb-gov/confirm' && call.method === 'POST') {
        if (failMode === '401') throw new HttpFailure(401, 'unauthorized');
        if (failMode === '500') throw new HttpFailure(500, 'internal_error');
        if (holdConfirm) await holdConfirm;
        currentTasks = currentTasks.map((t) => (t.id === 't-sug' ? { ...t, link_state: 'confirmed' } : t));
        return { link: { id: 'l-1', state: 'confirmed' } };
      }
      if (p === '/api/v1/tasks/t-conf/inbox-items/inb-gov/rebind' && call.method === 'POST') {
        currentTasks = currentTasks.map((t) => (t.id === 't-conf' ? { ...t, id: call.body.to_task_id, title: 'Rebound' } : t));
        return { link: { id: 'l-2', state: 'confirmed' } };
      }
      if (p === '/api/v1/assistant/external-source-bindings/bind-7' && call.method === 'DELETE') {
        return {};
      }
      if (/^\/api\/v1\/tasks\/[^/]+\/inbox-items\/inb-gov$/.test(p) && call.method === 'DELETE') {
        const tid = decodeURIComponent(p.split('/')[4]);
        currentTasks = currentTasks.filter((t) => t.id !== tid);
        return {};
      }
      return undefined;
    }
  });
  f.client.viewerRole = 'full';
  f.client.rosterDefaultId = 'main';
  f.client.managers = [
    ResourceRow.from({ id: 'main', online: true, tasks_inbox_v1: true }, 'manager'),
    ResourceRow.from({ id: 'work', online: true, tasks_inbox_v1: true }, 'manager')
  ];
  f.client.reportError = (err) => { reportedErrors.push(err); };

  const workspace = createInboxWorkspace();
  const row = rowFor(item('inb-gov', { manager: 'work', linked_tasks: currentTasks }));
  await workspace.open(f.client, row);
  assert.equal(workspace.canGovernLinkedTasks(), true);

  // Read-only viewerRole blocks governance
  f.client.viewerRole = 'read_only';
  assert.equal(workspace.canGovernLinkedTasks(), false);
  assert.equal(await workspace.confirmLinkedTask('t-sug'), false);
  f.client.viewerRole = 'answer_only';
  assert.equal(workspace.canGovernLinkedTasks(), false);
  f.client.viewerRole = 'full';
  assert.equal(workspace.canGovernLinkedTasks(), true);

  // Concurrency guard: second call while in-flight is ignored
  let releaseConfirm;
  holdConfirm = new Promise((resolve) => { releaseConfirm = resolve; });
  const firstConfirm = workspace.confirmLinkedTask('t-sug');
  assert.equal(workspace.taskLinkActionBusy, true);
  const secondConfirm = await workspace.confirmLinkedTask('t-sug');
  assert.equal(secondConfirm, false);
  releaseConfirm();
  holdConfirm = undefined;
  assert.equal(await firstConfirm, true);
  assert.equal(workspace.taskLinkActionBusy, false);

  const confirmCalls = f.calls.filter((c) => pathOnly(c.path) === '/api/v1/tasks/t-sug/inbox-items/inb-gov/confirm');
  assert.equal(confirmCalls.length, 1);
  assert.equal(confirmCalls[0].method, 'POST');
  assert.equal(confirmCalls[0].rawBody, '');
  assert.equal(confirmCalls[0].extraHeaders['X-Persona-Manager'], 'work');
  assert.equal(workspace.detailLinkedTasks.find((t) => t.id === 't-sug')?.link_state, 'confirmed');

  // Rebind confirmed link
  assert.equal(await workspace.rebindLinkedTask('t-conf', 't-new'), true);
  const rebindCall = f.calls.find((c) => pathOnly(c.path) === '/api/v1/tasks/t-conf/inbox-items/inb-gov/rebind');
  assert.ok(rebindCall);
  assert.equal(rebindCall.method, 'POST');
  assert.deepEqual(rebindCall.body, { to_task_id: 't-new' });
  assert.equal(rebindCall.extraHeaders['X-Persona-Manager'], 'work');

  // Stop following entity-bound link deletes external binding THEN unlinks inbox item
  const entityTask = workspace.detailLinkedTasks.find((t) => t.id === 't-ent');
  assert.ok(entityTask);
  const beforeIdx = f.calls.length;
  assert.equal(await workspace.unlinkLinkedTask(entityTask), true);
  const entitySeq = f.calls.slice(beforeIdx).map((c) => c.method + ' ' + pathOnly(c.path));
  assert.equal(entitySeq[0], 'DELETE /api/v1/assistant/external-source-bindings/bind-7');
  assert.equal(entitySeq[1], 'DELETE /api/v1/tasks/t-ent/inbox-items/inb-gov');

  // Failure unlocks busy, preserves server error text, and HTTP 401 surfaces to client.reportError
  failMode = '500';
  assert.equal(await workspace.confirmLinkedTask('t-sug'), false);
  assert.equal(workspace.taskLinkActionBusy, false);
  assert.equal(workspace.isTaskLinkBusy('t-sug'), false);
  assert.equal(workspace.taskLinkError, 'failed');

  failMode = '401';
  const callsBefore401 = f.calls.length;
  assert.equal(await workspace.confirmLinkedTask('t-sug'), false);
  assert.equal(workspace.taskLinkActionBusy, false);
  assert.equal(workspace.taskLinkError, 'permission_denied');
  assert.equal(reportedErrors.length, 1);
  assert.equal(reportedErrors[0].status, 401);
  // HTTP 401 must NOT trigger a follow-up projection refresh
  assert.equal(
    f.calls.slice(callsBefore401).filter((c) => c.method === 'GET' && pathOnly(c.path) === '/api/v1/inbox/inb-gov').length,
    0
  );

  // HubRepository.taskInboxHeaders 4-path matrix (P2-2)
  failMode = '';
  const secondaryRepo = new HubRepository(
    new EndpointConfig('https://hub.example.test', 'hub-1', '', '', 'active-profile'),
    f.local,
    () => {},
    'main'
  );
  // 1) Empty manager -> undefined (preserves active HubTransport profile)
  let beforeHdr = f.calls.length;
  await secondaryRepo.unlinkInboxTaskLink('t-sug', 'inb-gov', '');
  assert.equal(f.calls[beforeHdr].method, 'DELETE');
  assert.equal(f.calls[beforeHdr].rawBody, '');
  assert.equal(f.calls[beforeHdr].extraHeaders, undefined);
  // 2) Explicit defaultOwner -> { 'X-Persona-Manager': '' } (suppresses secondary profile header)
  beforeHdr = f.calls.length;
  await secondaryRepo.unlinkInboxTaskLink('t-sug', 'inb-gov', 'main');
  assert.deepEqual(f.calls[beforeHdr].extraHeaders, { 'X-Persona-Manager': '' });
  // 3) Explicit non-default manager -> { 'X-Persona-Manager': 'work' }
  beforeHdr = f.calls.length;
  await secondaryRepo.unlinkInboxTaskLink('t-sug', 'inb-gov', 'work');
  assert.deepEqual(f.calls[beforeHdr].extraHeaders, { 'X-Persona-Manager': 'work' });
  // 4) Explicit manager when defaultOwner is empty -> { 'X-Persona-Manager': 'work' }
  const noDefaultRepo = new HubRepository(
    new EndpointConfig('https://hub.example.test', 'hub-1', '', '', ''),
    f.local,
    () => {},
    ''
  );
  beforeHdr = f.calls.length;
  await noDefaultRepo.unlinkInboxTaskLink('t-sug', 'inb-gov', 'work');
  assert.deepEqual(f.calls[beforeHdr].extraHeaders, { 'X-Persona-Manager': 'work' });

  // Ownership / admit guard: switching rows mid-flight cancels stale mutation writeback
  let releaseSecond;
  holdConfirm = new Promise((resolve) => { releaseSecond = resolve; });
  const staleConfirm = workspace.confirmLinkedTask('t-sug');
  await workspace.openRow(rowFor(item('inb-other', { manager: 'work' })));
  releaseSecond();
  holdConfirm = undefined;
  assert.equal(await staleConfirm, false);
  assert.equal(workspace.selected.id, 'inb-other');
  assert.equal(workspace.taskLinkActionBusy, false);
});

test('InboxWorkspace Pass 1 regressions: P0 deep-link routing, P1 errors/404 idempotency/conflict refresh/per-task A-B-A busy/waiting gating/fail-closed role & online', async () => {
  // ── P0-1: Leader session & task deep-link routing + cross-Manager & cross-group isolation ──
  const detailA = item('inb-a', {
    manager: 'work',
    now: 'needs_you',
    follow: { target_kind: 'task', task_id: 't-1', note: 'stale follow' },
    linked_tasks: [
      { id: 't-1', title: 'Task One', phase: 'working', via: 'link', link_state: 'suggested' },
      { id: 't-2', title: 'Task Two', phase: 'working', via: 'link', link_state: 'suggested' },
      { id: 't-ent-empty', title: 'Entity without binding', phase: 'working', via: 'entity', binding_id: '', link_state: 'confirmed' },
      { id: 't-ent-gone', title: 'Entity 404 binding', phase: 'working', via: 'entity', binding_id: 'bind-404', following: true, link_state: 'confirmed' }
    ]
  });
  const detailB = item('inb-b', {
    manager: 'work',
    now: 'waiting',
    follow: { target_kind: 'task', task_id: 't-b', note: 'active follow' },
    linked_tasks: [{ id: 't-b', title: 'Task B', phase: 'working', via: 'link', link_state: 'confirmed' }]
  });

  let refreshCountA = 0;
  let holdT1;
  let confirmError = null;
  let deleteBindingCalls = 0;
  let unlinkEntGoneCalls = 0;

  const f = makeHarness({
    manager: 'work',
    features: ['messaging', 'tasks_inbox_v1'],
    handle: async (call) => {
      const p = pathOnly(call.path);
      if (p === '/api/v1/inbox/inb-a' && call.method === 'GET') {
        refreshCountA++;
        return { ...detailA };
      }
      if (p === '/api/v1/inbox/inb-b' && call.method === 'GET') {
        return { ...detailB };
      }
      if (p === '/api/v1/tasks/t-1/inbox-items/inb-a/confirm' && call.method === 'POST') {
        if (confirmError) { const e = confirmError; confirmError = null; throw e; }
        if (holdT1) await holdT1;
        return { link: { state: 'confirmed' } };
      }
      if (p === '/api/v1/tasks/t-2/inbox-items/inb-a/confirm' && call.method === 'POST') {
        return { link: { state: 'confirmed' } };
      }
      if (p === '/api/v1/assistant/external-source-bindings/bind-404' && call.method === 'DELETE') {
        deleteBindingCalls++;
        throw new HttpFailure(404, 'binding_not_found');
      }
      if (p === '/api/v1/tasks/t-ent-gone/inbox-items/inb-a' && call.method === 'DELETE') {
        unlinkEntGoneCalls++;
        return {};
      }
      return undefined;
    }
  });
  f.client.rosterDefaultId = 'main';
  f.client.managers = [
    ResourceRow.from({ id: 'main', state: 'online', online: true, tasks_inbox_v1: true }, 'manager'),
    ResourceRow.from({ id: 'work', state: 'online', online: true, tasks_inbox_v1: true }, 'manager')
  ];

  // Fail-closed viewerRole (P1-6): undefined / blank must NOT pass governance
  f.client.viewerRole = '';
  const workspace = createInboxWorkspace();
  const rowA = rowFor(detailA);
  rowA.group = 'hub-1';
  await workspace.open(f.client, rowA);
  assert.equal(workspace.canGovernLinkedTasks(), false);

  // Fail-closed roster online (P1-6): omitted `online` with offline state must NOT pass
  f.client.viewerRole = 'full';
  const offlineMgr = ResourceRow.from({ id: 'work', tasks_inbox_v1: true }, 'manager');
  offlineMgr.state = 'offline';
  f.client.managers = [offlineMgr];
  assert.equal(workspace.canGovernLinkedTasks(), false);
  const onlineMgr = ResourceRow.from({ id: 'work', tasks_inbox_v1: true }, 'manager');
  onlineMgr.state = 'online';
  f.client.managers = [onlineMgr];
  assert.equal(workspace.canGovernLinkedTasks(), true);

  // P1-4: waiting gating & done_superseded without done_at
  assert.equal(workspace.isRowWaiting(rowA), false, 'now=needs_you must not render stale follow');
  assert.equal(workspace.isDetailWaiting(), false);
  const rowB = rowFor(detailB);
  rowB.group = 'hub-1';
  assert.equal(workspace.isRowWaiting(rowB), true);
  const rowSuperseded = rowFor(item('inb-sup', { manager: 'work', now: 'done_superseded', follow: { target_kind: 'task', task_id: 't-1' } }));
  assert.equal(workspace.isHandled(rowSuperseded), true, 'now=done_superseded without done_at must be handled');
  assert.equal(workspace.isRowWaiting(rowSuperseded), false);
  const rowLegacyWaiting = rowFor(item('inb-leg', { manager: 'work', handling: { state: 'waiting' }, follow: { who: 'Bob' } }));
  assert.equal(workspace.isRowWaiting(rowLegacyWaiting), true);
  const rowLegacySug = rowFor(item('inb-legsug', { manager: 'work', handling: { state: 'waiting' }, suggestion: { action: 'reply' } }));
  assert.equal(workspace.isRowWaiting(rowLegacySug), false);

  // P1-1: Server error verbatim preservation + 404 never becomes 'unsupported' + P1-2 conflict refresh
  const refreshBefore404 = refreshCountA;
  confirmError = new HttpFailure(404, 'task_not_found', false, false, '', '', '', '', '', '{"error":"task_not_found"}');
  assert.equal(await workspace.confirmLinkedTask('t-1'), false);
  assert.equal(workspace.taskLinkError, 'inbox_linked_task_error_not_found');
  assert.equal(refreshCountA, refreshBefore404 + 1, '404 refreshes latest projection');

  const refreshBefore409 = refreshCountA;
  confirmError = new HttpFailure(409, 'conflict', false, false, '', '', '', '', '', '{"error":"conflict","message":"Already confirmed by Leader"}');
  assert.equal(await workspace.confirmLinkedTask('t-1'), false);
  assert.equal(workspace.taskLinkError, 'Already confirmed by Leader');
  assert.equal(refreshCountA, refreshBefore409 + 1, '409 conflict refreshes latest projection');

  confirmError = new HttpFailure(400, 'invalid_request', false, false, '', '', '', '', '', '{"user_message":"Cannot link archived task"}');
  assert.equal(await workspace.confirmLinkedTask('t-1'), false);
  assert.equal(workspace.taskLinkError, 'Cannot link archived task');

  confirmError = new HttpFailure(400, 'request_failed', false, false, '', '', '', '', '', 'invalid target task');
  assert.equal(await workspace.confirmLinkedTask('t-1'), false);
  assert.equal(workspace.taskLinkError, 'invalid target task');

  // P1-2: entity without binding_id rejected; entity binding 404 is idempotent and proceeds to unlink
  const emptyEntity = workspace.detailLinkedTasks.find((t) => t.id === 't-ent-empty');
  assert.ok(emptyEntity);
  assert.equal(await workspace.unlinkLinkedTask(emptyEntity), false);
  assert.equal(deleteBindingCalls, 0);

  const goneEntity = workspace.detailLinkedTasks.find((t) => t.id === 't-ent-gone');
  assert.ok(goneEntity);
  assert.equal(await workspace.unlinkLinkedTask(goneEntity), true);
  assert.equal(deleteBindingCalls, 1);
  assert.equal(unlinkEntGoneCalls, 1);

  // P1-3: Per-task lock allows parallel t-2 while t-1 is in flight, AND A -> B -> A preserves busy until finally
  let releaseT1;
  holdT1 = new Promise((resolve) => { releaseT1 = resolve; });
  const pT1 = workspace.confirmLinkedTask('t-1');
  assert.equal(workspace.isTaskLinkBusy('t-1'), true);
  assert.equal(workspace.isTaskLinkBusy('t-2'), false);
  assert.equal(await workspace.confirmLinkedTask('t-2'), true, 'different task on same item is not blocked');

  // Switch A -> B -> A while t-1 on A is still in flight
  await workspace.openRow(rowB);
  assert.equal(workspace.isTaskLinkBusy('t-1'), false, 'item B is not busy');
  await workspace.openRow(rowA);
  assert.equal(workspace.isTaskLinkBusy('t-1'), true, 'returning to A still reflects in-flight t-1');
  assert.equal(workspace.taskLinkActionBusy, true);
  const revBeforeDone = workspace.taskLinkBusyRevision;
  releaseT1();
  holdT1 = undefined;
  await pT1;
  assert.equal(workspace.isTaskLinkBusy('t-1'), false, 'finally unlocks A even after A->B->A revision bump');
  assert.equal(workspace.taskLinkActionBusy, false);
  assert.ok(workspace.taskLinkBusyRevision > revBeforeDone);

  // P0-1: Leader conversation lookup, cross-Manager/group isolation, and viewFor + resolveSessionByIds
  const hubId = f.client.profile.id;
  rowA.group = hubId;
  await workspace.openRow(rowA);
  const leaderConv = ResourceRow.from({ id: 'sess-leader', session_id: 'sess-leader', machine_id: 'mac-1', title: 'Direction Leader', assistant: true }, 'conversation');
  leaderConv.group = hubId;
  leaderConv.manager = 'work';
  const wrongMgrSess = ResourceRow.from({ id: 'sess-leader', session_id: 'sess-leader', machine_id: 'mac-1', title: 'Wrong Mgr' }, 'session');
  wrongMgrSess.group = hubId;
  wrongMgrSess.manager = 'other';
  const wrongGroupConv = ResourceRow.from({ id: 'sess-other-hub', session_id: 'sess-other-hub', machine_id: 'mac-1', title: 'Other Hub' }, 'conversation');
  wrongGroupConv.group = 'hub-2';
  wrongGroupConv.manager = 'work';

  f.client.conversations = [leaderConv, wrongGroupConv];
  f.client.sessions = [wrongMgrSess];
  f.client.directorySessions = [];
  f.client.todos = [
    Object.assign(new ResourceRow('t-1', 'Wrong Mgr Todo', 'todo'), { group: hubId, manager: 'other' }),
    Object.assign(new ResourceRow('t-1', 'Work Todo', 'todo'), { group: hubId, manager: 'work' })
  ];

  // Exact todo scope match skips other-manager todo
  const resolvedTodo = workspace.resolveLinkedTask('t-1', 'Fallback', rowA);
  assert.equal(resolvedTodo?.title, 'Work Todo');
  assert.equal(resolvedTodo?.manager, 'work');

  // Local conversation hit wins with kind='conversation'
  const taskObj = workspace.detailLinkedTasks[0];
  const resolvedLocal = await workspace.resolveLinkedLeaderSession(taskObj, {
    machineId: 'mac-1',
    sessionId: 'sess-leader',
    leaderName: 'Direction Leader'
  }, rowA);
  assert.equal(resolvedLocal?.kind, 'conversation');
  assert.equal(resolvedLocal?.title, 'Direction Leader');

  // Cross-manager item must NOT falsely match active client's empty-manager session; uses viewFor + resolveSessionByIds
  const secInboxRow = rowFor(item('inb-sec', { manager: 'secondary' }));
  secInboxRow.group = hubId;
  await workspace.openRow(secInboxRow);
  const blankMgrSession = ResourceRow.from({ id: 'sess-sec', session_id: 'sess-sec', machine_id: 'mac-2', title: 'Work Active Session' }, 'session');
  blankMgrSession.group = hubId;
  blankMgrSession.manager = '';
  f.client.sessions = [blankMgrSession];

  let viewForCalled = false;
  let resolveByIdsCalled = false;
  const secondaryResolved = ResourceRow.from({ id: 'sess-sec', session_id: 'sess-sec', machine_id: 'mac-2', title: 'Secondary Leader', assistant: true }, 'conversation');
  secondaryResolved.group = hubId;
  secondaryResolved.manager = 'secondary';
  f.client.viewFor = async (probe) => {
    viewForCalled = true;
    assert.equal(probe.manager, 'secondary');
    return {
      profile: { id: hubId, manager: 'secondary' },
      connected: true,
      conversations: [],
      sessions: [],
      resolveSessionByIds: async (mid, sid) => {
        resolveByIdsCalled = true;
        assert.equal(mid, 'mac-2');
        assert.equal(sid, 'sess-sec');
        return secondaryResolved;
      }
    };
  };
  const resolvedSecondary = await workspace.resolveLinkedLeaderSession(taskObj, {
    machineId: 'mac-2',
    sessionId: 'sess-sec',
    leaderName: 'Secondary Leader'
  });
  assert.equal(viewForCalled, true);
  assert.equal(resolveByIdsCalled, true);
  assert.equal(resolvedSecondary?.kind, 'conversation');
  assert.equal(resolvedSecondary?.manager, 'secondary');
  assert.equal(resolvedSecondary?.title, 'Secondary Leader');

  // Mid-flight row switch during viewFor cancels stale deep-link navigation
  let releaseViewFor;
  f.client.viewFor = async () => {
    await new Promise((resolve) => { releaseViewFor = resolve; });
    return {
      profile: { id: hubId, manager: 'secondary' },
      connected: true,
      conversations: [secondaryResolved],
      sessions: []
    };
  };
  const staleNav = workspace.resolveLinkedLeaderSession(taskObj, {
    machineId: 'mac-2',
    sessionId: 'sess-sec',
    leaderName: 'Secondary Leader'
  });
  await workspace.openRow(rowA);
  releaseViewFor();
  assert.equal(await staleNav, undefined, 'switching rows mid-flight cancels stale leader navigation');

  // Cross-group conversation must NOT match hubId inbox item
  f.client.resolveSessionByIds = async () => undefined;
  const resolvedCrossGroup = await workspace.resolveLinkedLeaderSession(taskObj, {
    machineId: 'mac-1',
    sessionId: 'sess-other-hub',
    leaderName: 'Hub1 Leader'
  });
  assert.equal(resolvedCrossGroup?.group, hubId);
  assert.equal(resolvedCrossGroup?.kind, 'conversation');
  assert.equal(resolvedCrossGroup?.title, 'Hub1 Leader');
});

test('bulk actions over a thousand named items go in batches one after another; a failed batch keeps its items (#31188)', async () => {
  const many = Array.from({ length: 2500 }, (_, i) => ({ id: 'bulk-' + i, version: 'v' + i }));
  const sent = [];
  let inFlight = 0;
  const f = makeHarness({ handle: async (call) => {
    if (pathOnly(call.path) !== '/api/v1/inbox/bulk') return undefined;
    const named = (call.body.items || call.body.ids || []).map((x) => typeof x === 'string' ? x : x.id);
    sent.push([call.body.action, call.body.filter ? 'filter' : named.length]);
    if (named.length > 1000) throw new HttpFailure(413, 'too_large'); // a hub from before #31188
    if (inFlight++) throw new Error('batches overlapped');
    await Promise.resolve();
    inFlight--;
    if (call.body.action === 'done' && named[0] === 'bulk-1000') throw new HttpFailure(503, 'assistant_offline');
    const chosen = call.body.filter ? many.map((x) => x.id) : named;
    return { action: call.body.action, changed: chosen.map((id) => item(id)), ids: chosen, unchanged: [], skipped: [],
      ...(call.body.action === 'reopen' ? {} : { undo: { action: 'reopen', ids: chosen } }) };
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client);

  const reply = await workspace.bulkAction('done', many);
  assert.deepEqual(sent, [['done', 1000], ['done', 1000], ['done', 500]]);
  assert.equal(reply.ids.length, 1500);
  assert.deepEqual(reply.failed, many.slice(1000, 2000).map((x) => x.id), 'the failed batch keeps its items');
  assert.deepEqual(reply.undoIds, many.slice(0, 1000).concat(many.slice(2000)).map((x) => x.id));
  assert.ok(workspace.error, 'and says so');

  sent.length = 0;
  const back = await workspace.bulkAction('reopen', undefined, reply.undoIds);
  assert.deepEqual(sent, [['reopen', 1000], ['reopen', 500]], 'Undo goes in batches too');
  assert.equal(back.ids.length, 1500);
  assert.equal(workspace.error, '');

  // A filter is one request (the hub picks any number); the undo it hands back goes in batches.
  sent.length = 0;
  const all = await workspace.bulkAction('done', undefined, undefined, { tier: 'fyi' }, '2026-12-13T00:00:00Z');
  assert.equal(all.undoIds.length, 2500);
  await workspace.bulkAction('reopen', undefined, all.undoIds);
  assert.deepEqual(sent, [['done', 'filter'], ['reopen', 1000], ['reopen', 1000], ['reopen', 500]]);
});

test('retrying loadOlderDone clears the failed error and populates done history', async () => {
  let failDone = true;
  const archived = { id: 'done-1', title: 'Archived message', source: 'mail', account: 'a', done_at: '2026-11-11T06:00:00Z' };
  const f = makeHarness({ rows: [], handle: async (req) => {
    const path = pathOnly(req.path);
    if (path === '/api/v1/inbox/done/days') return { days: [{ day: '2026-11-11', count: 1 }] };
    if (path !== '/api/v1/inbox/done') return undefined;
    if (failDone) throw new HttpFailure(500, 'internal_error');
    return { items: [archived], next: {} };
  } });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client);
  workspace.statusFilter = 'done';

  await workspace.loadOlderDone();
  assert.equal(workspace.error, 'internal_error');
  assert.equal(workspace.errorSource, 'done');
  assert.equal(workspace.doneItems.length, 0);

  failDone = false;
  await workspace.loadOlderDone();
  assert.equal(workspace.error, '');
  assert.equal(workspace.errorSource, '');
  assert.deepEqual(workspace.doneItems.map((r) => r.id), ['done-1']);
  await workspace.close();
});

test('failed done-history page with a hidden cached done row tracks errorSource=done so retry targets loadOlderDone', async () => {
  let pageCalls = 0;
  let failSecondPage = true;
  const page1 = { id: 'done-a', title: 'Account A done', source: 'mail', account: 'acct-a', done_at: '2026-11-11T08:00:00Z' };
  const page2 = { id: 'done-b', title: 'Account B done', source: 'mail', account: 'acct-b', done_at: '2026-11-11T06:00:00Z' };
  const f = makeHarness({ rows: [], handle: async (req) => {
    const path = pathOnly(req.path);
    if (path === '/api/v1/inbox/done/days') return { days: [{ day: '2026-11-11', count: 2 }] };
    if (path !== '/api/v1/inbox/done') return undefined;
    pageCalls++;
    if (!queryValue(req.path, 'before_id')) {
      return { items: [page1], next: { before: page1.done_at, before_id: page1.id } };
    }
    if (failSecondPage) throw new HttpFailure(500, 'internal_error');
    return { items: [page2], next: {} };
  } });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client);
  workspace.statusFilter = 'done';

  // Page 1 loads acct-a row; filtering to acct-b leaves zero visible rows while doneItems.length > 0.
  await workspace.loadOlderDone();
  assert.equal(workspace.doneItems.length, 1);
  workspace.accountFilter = 'acct-b';
  assert.equal(workspace.filteredItems.length, 0);

  // Page 2 fails: errorSource must explicitly mark 'done' even though doneItems.length > 0.
  await workspace.loadOlderDone();
  assert.equal(workspace.error, 'internal_error');
  assert.equal(workspace.errorSource, 'done');
  assert.equal(workspace.doneItems.length, 1);
  assert.equal(workspace.filteredItems.length, 0);

  // Retry via loadOlderDone (dispatched by refreshList when statusFilter==='done' && errorSource==='done') recovers page 2.
  failSecondPage = false;
  await workspace.loadOlderDone();
  assert.equal(workspace.error, '');
  assert.equal(workspace.errorSource, '');
  assert.equal(pageCalls, 3);
  assert.deepEqual(workspace.filteredItems.map((r) => r.id), ['done-b']);
  await workspace.close();
});

test('InboxWorkspace preserves lazy short-circuit evaluation for accountName, inboxLineKey, and replyRecipient', () => {
  const validRow = new ResourceRow('row-valid', 'Valid Item', 'inbox');
  validRow.manager = 'work';
  validRow.raw = JSON.stringify({ account: 'acc-1', account_name: 'Work Mail' });

  const malformedRow = new ResourceRow('row-bad', 'Malformed Item', 'inbox');
  malformedRow.manager = 'work';
  malformedRow.raw = '{malformed-json';

  const workspace = createInboxWorkspace();
  workspace.items = [validRow, malformedRow];

  // accountName('all') short-circuits before reading any row.
  assert.equal(workspace.accountName('all'), 'all');
  // accountName stops on the first matching row without parsing later rows.
  assert.equal(workspace.accountName('acc-1'), 'Work Mail');

  // Non-session inboxLineKey short-circuits without parsing row.raw.
  assert.equal(inboxLineKey(malformedRow), malformedRow.key());

  // Thread-reference replyRecipient short-circuits without parsing selected.raw.
  const threadRefRow = new ResourceRow('thr-1', 'Fallback Title', 'todo_thread');
  threadRefRow.raw = '{malformed-json';
  workspace.selected = threadRefRow;
  workspace.referenceMode = true;
  workspace.referenceThreadTitle = 'Design Review Thread';
  workspace.referenceThreadId = 'thr-1';
  assert.equal(workspace.replyRecipient(), 'Design Review Thread');

  workspace.referenceThreadTitle = '';
  assert.equal(workspace.replyRecipient(), 'thr-1');
});

test('B01 AI generation returns a preview without touching reply text, mentions or the durable draft', async () => {
  const mail = mailDetail();
  const mentions = [{ ref: 'mention-1', name: 'Sky' }];
  const f = makeHarness({ rows: [mail], handle: async (call) => {
    if (pathOnly(call.path).endsWith('/draft')) return { text: 'A suggestion', suggestion_version: 1, mentions };
  } });
  const workspace = createInboxWorkspace(), row = rowFor(mail);
  await workspace.open(f.client, row);
  const preview = await workspace.fetchDraftReply(mail.id);
  await workspace.draftWrite;
  assert.equal(preview.draft, 'A suggestion');
  assert.equal(workspace.replyDraft, '', 'generating a suggestion is not the user accepting it');
  assert.deepEqual(workspace.replyMentions, []);
  assert.equal([...f.state.views.keys()].some(key => key.includes('inbox:reply:')), false);
  await workspace.applyGeneratedDraft(row, mail.id, preview.draft, preview.changes, undefined, preview);
  await workspace.draftWrite;
  assert.equal(workspace.replyDraft, 'A suggestion');
  assert.deepEqual(workspace.replyMentions, mentions);
  await workspace.close();
  await workspace.open(f.client, row);
  assert.equal(workspace.replyDraft, 'A suggestion');
  assert.deepEqual(workspace.replyMentions, mentions);
});

test('B01 a late suggestion for X must never seed Y or settle the newer generation request', async () => {
  const x = mailDetail('x'), y = mailDetail('y');
  const first = Promise.withResolvers(), second = Promise.withResolvers();
  const f = makeHarness({ rows: [x, y], handle: async (call) => {
    if (pathOnly(call.path) === '/api/v1/inbox/x/draft') return first.promise;
    if (pathOnly(call.path) === '/api/v1/inbox/y/draft') return second.promise;
  } });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client, rowFor(x));
  const pendingX = workspace.fetchDraftReply(x.id);
  await waitFor(() => f.calls.some(call => pathOnly(call.path).endsWith('/x/draft')));
  await workspace.openRow(rowFor(y));
  const pendingY = workspace.fetchDraftReply(y.id);
  await waitFor(() => f.calls.some(call => pathOnly(call.path).endsWith('/y/draft')));
  first.resolve({ text: 'only X', suggestion_version: 7 });
  const left = await pendingX;
  await workspace.draftWrite;
  const during = workspace.replyDraft;
  second.resolve({ text: 'only Y', suggestion_version: 11 });
  const right = await pendingY;
  await workspace.draftWrite;
  await workspace.close();
  await workspace.open(f.client, rowFor(y));
  assert.deepEqual([during, workspace.replyDraft], ['', ''], 'unaccepted generated text must not appear in Y');
  assert.equal(left, null);
  assert.equal(right.draft, 'only Y');
});

test('B01 manual changes after preview creation invalidate the entire proposal, including document changes', async () => {
  const mail = mailDetail();
  const f = makeHarness({ rows: [mail], handle: async (call) => {
    if (pathOnly(call.path).endsWith('/draft')) return { text: 'Suggestion', agent: {
      changes: [{ ref: 'd-1', field: 'title', value: 'Generated' }]
    } };
  } });
  const workspace = createInboxWorkspace(), row = rowFor(mail);
  await workspace.open(f.client, row);
  workspace.setReplyDraft('First');
  const preview = await workspace.fetchDraftReply(mail.id);
  assert.equal(preview.changes.length, 1);
  workspace.setReplyDraft('Later');
  await workspace.applyGeneratedDraft(row, mail.id, preview.draft, preview.changes, undefined, preview);
  await workspace.draftWrite;
  assert.equal(workspace.replyDraft, 'Later');
  assert.deepEqual(workspace.pendingReplyChanges, []);
});

test('B01 same item ID cannot reuse a preview across reply-target revision changes', async () => {
  const mail = mailDetail(), details = { [mail.id]: mail };
  const f = makeHarness({ rows: [mail], details, handle: async (call) => {
    if (pathOnly(call.path).endsWith('/draft')) return { text: 'Old target' };
  } });
  const workspace = createInboxWorkspace(), row = rowFor(mail);
  await workspace.open(f.client, row);
  const preview = await workspace.fetchDraftReply(mail.id);
  details[mail.id] = mailDetail(mail.id, 55, 'target-v2');
  await workspace.refreshDetail();
  await workspace.applyGeneratedDraft(row, mail.id, preview.draft, preview.changes, undefined, preview);
  assert.equal(workspace.replyDraft, '');
});

function composeHarness() {
  const delivery = Promise.withResolvers();
  const f = makeHarness({ handle: async (call) => {
    if (pathOnly(call.path) === '/api/v1/mail/accounts') return { accounts: [{ id: 'mail-a' }, { id: 'mail-b' }] };
    if (pathOnly(call.path) === '/api/v1/mail/send') return delivery.promise;
  } });
  const workspace = createInboxWorkspace();
  const start = async () => {
    await workspace.open(f.client);
    await workspace.openMailCompose();
    workspace.setMailComposeField('to', 'first@example.test');
    workspace.setMailComposeField('subject', 'First subject');
    workspace.setMailComposeField('text', 'Confirmed text');
    await workspace.composeWrite;
  };
  const sends = () => f.calls.filter(call => pathOnly(call.path) === '/api/v1/mail/send');
  const send = () => {
    const snapshot = workspace.mailComposeSnapshot();
    return workspace.sendMailCompose(snapshot, workspace.mailComposeConfirmation(snapshot));
  };
  const stored = () => JSON.parse(f.state.views.get('hub:work:inbox:mail-compose:["profile-1","work","mail-a"]'));
  return { workspace, delivery, sends, stored, start, send, client: f.client, state: f.state };
}

test('B04 a successful send consumes only its confirmed revision, including after restoring the sheet', async () => {
  const { workspace, delivery, sends, stored, start, send } = composeHarness();
  await start();
  const pending = send();
  await waitFor(() => sends().length === 1);
  workspace.setMailComposeField('text', 'Unsent follow-up');
  workspace.setMailComposeField('bcc', 'new@example.test');
  await workspace.composeWrite;
  assert.equal(stored().text, 'Unsent follow-up');
  delivery.resolve({ ok: true });
  assert.equal(await pending, true);
  assert.equal(sends()[0].body.text, 'Confirmed text');
  assert.equal(sends()[0].body.bcc, undefined);
  assert.equal(workspace.mailComposeText, 'Unsent follow-up');
  assert.equal(workspace.mailComposeOpen, true);
  assert.equal(workspace.mailComposeBusy, false);
  assert.equal(workspace.mailComposeBlocked, false);
  assert.equal(stored().text, 'Unsent follow-up');
  workspace.closeMailCompose();
  await workspace.openMailCompose();
  assert.equal(workspace.mailComposeText, 'Unsent follow-up');
  assert.equal(workspace.mailComposeBcc, 'new@example.test');
});

for (const outcome of ['pending', 'unknown', 'rejected']) {
  test('B04 ' + outcome + ' receipt retains later text without replaying the confirmed message', async () => {
    const { workspace, delivery, sends, stored, start, send } = composeHarness();
    await start();
    const pending = send();
    await waitFor(() => sends().length === 1);
    workspace.setMailComposeField('text', 'Unsent revision 2');
    await workspace.composeWrite;
    if (outcome === 'rejected') delivery.reject(new HttpFailure(400, 'bad_request'));
    else delivery.resolve({ state: outcome });
    assert.equal(await pending, false);
    workspace.closeMailCompose();
    await workspace.openMailCompose();
    assert.equal(workspace.mailComposeText, 'Unsent revision 2');
    assert.equal(workspace.mailComposeBlocked, outcome !== 'rejected');
    if (outcome !== 'rejected') {
      assert.equal(stored().operation_id, sends()[0].op);
      assert.equal(stored().submitted.text, 'Confirmed text');
      assert.equal(await send(), false);
    }
    assert.equal(sends().length, 1);
  });
}

for (const leave of ['switch account', 'close sheet']) {
  test('B04 queued draft writes survive ' + leave + ' before their turn', async () => {
    const { workspace, client, start } = composeHarness();
    await start();
    const gate = Promise.withResolvers(), save = client.saveView.bind(client);
    let entered = false;
    client.saveView = async (key, value) => {
      if (JSON.parse(value).text === 'Before') { entered = true; await gate.promise; }
      return save(key, value);
    };
    workspace.setMailComposeField('text', 'Before');
    await waitFor(() => entered);
    workspace.setMailComposeField('text', 'Last captured input');
    if (leave === 'close sheet') workspace.closeMailCompose();
    const switched = leave === 'switch account' ? workspace.selectMailComposeAccount('mail-b') : undefined;
    gate.resolve();
    await switched;
    await workspace.composeWrite;
    if (leave === 'close sheet') await workspace.openMailCompose();
    else {
      assert.equal(workspace.mailComposeText, '');
      await workspace.selectMailComposeAccount('mail-a');
    }
    assert.equal(workspace.mailComposeText, 'Last captured input');
  });
}

test('B04 an acknowledgement arriving on account B settles A without closing or changing B', async () => {
  const { workspace, delivery, sends, stored, start, send } = composeHarness();
  await start();
  const pending = send();
  await waitFor(() => sends().length === 1);
  await workspace.selectMailComposeAccount('mail-b');
  workspace.setMailComposeField('text', 'Independent B');
  delivery.resolve({ ok: true });
  await pending;
  await workspace.composeWrite;
  assert.equal(workspace.mailComposeText, 'Independent B');
  assert.equal(workspace.mailComposeOpen, true);
  assert.equal(stored().state, 'sent');
  await workspace.selectMailComposeAccount('mail-a');
  assert.equal(workspace.mailComposeText, '');
  assert.equal(workspace.mailComposeBlocked, false);
});

test('B04 changing text and reverting it cannot revive an old send confirmation', async () => {
  const { workspace, sends, delivery, start } = composeHarness();
  await start();
  const old = workspace.mailComposeSnapshot(), confirmation = workspace.mailComposeConfirmation(old);
  workspace.setMailComposeField('text', 'Edited after confirm');
  workspace.setMailComposeField('text', old.text);
  delivery.resolve({ ok: true });
  assert.equal(await workspace.sendMailCompose(old, confirmation), false);
  assert.equal(sends().length, 0);
});

test('B01 a mention-only edit invalidates a generated preview even when the text is unchanged', async () => {
  const mail = mailDetail(), row = rowFor(mail);
  const f = makeHarness({ rows: [mail], handle: async (call) => {
    if (pathOnly(call.path).endsWith('/draft')) return { text: 'Suggestion', mentions: [{ ref: 'guest', name: 'Guest' }] };
  } });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  workspace.setReplyDraft('Unchanged text');
  const preview = await workspace.fetchDraftReply(mail.id);
  workspace.setReplyMentions([{ ref: 'observed', name: 'Observed' }]);
  await workspace.applyGeneratedDraft(row, mail.id, preview.draft, preview.changes, undefined, preview);
  assert.equal(workspace.replyDraft, 'Unchanged text');
  assert.deepEqual(workspace.replyMentions, [{ ref: 'observed', name: 'Observed' }]);
});

test('B04 a failing restore never turns an unread draft into a writable blank editor', async () => {
  const { workspace, client, stored, start } = composeHarness();
  await start();
  workspace.closeMailCompose();
  client.loadView = async () => { throw new Error('read failed'); };
  await workspace.openMailCompose();
  assert.equal(workspace.mailComposeError, 'draft_restore_failed');
  workspace.setMailComposeField('text', 'Do not overwrite');
  await workspace.composeWrite;
  assert.equal(stored().text, 'Confirmed text');
  assert.equal(workspace.mailComposeReady, false);
});

test('B04 delayed sending marker still checks the original edit before dispatch', async () => {
  const { workspace, client, stored, start, send, sends, delivery } = composeHarness();
  await start();
  const gate = Promise.withResolvers(), save = client.saveView.bind(client);
  let entered = false;
  client.saveView = async (key, value) => {
    if (!entered && JSON.parse(value).state === 'sending') { entered = true; await gate.promise; }
    return save(key, value);
  };
  const pending = send();
  await waitFor(() => entered);
  workspace.setMailComposeField('text', 'Changed before dispatch');
  delivery.resolve({ ok: true });
  gate.resolve();
  assert.equal(await pending, false);
  await workspace.composeWrite;
  assert.equal(sends().length, 0);
  assert.equal(stored().state, 'draft');
  assert.equal(stored().text, 'Changed before dispatch');
  assert.equal(workspace.mailComposeBusy, false);
});

test('B04 an old acknowledgement cannot erase edits from a reopened editor on the same account', async () => {
  const { workspace, delivery, sends, stored, start, send } = composeHarness();
  await start();
  const pending = send();
  await waitFor(() => sends().length === 1);
  workspace.closeMailCompose();
  await workspace.openMailCompose();
  workspace.setMailComposeField('subject', 'Next subject');
  await workspace.composeWrite;
  delivery.resolve({ ok: true });
  await pending;
  assert.equal(workspace.mailComposeOpen, true);
  assert.equal(workspace.mailComposeSubject, 'Next subject');
  assert.equal(stored().subject, 'Next subject');
});

test('B04 reconnect requires a fresh confirmation but preserves the editor and accepts the new one', async () => {
  const { workspace, client, state, delivery, sends, start, send } = composeHarness();
  await start();
  const stale = workspace.mailComposeSnapshot(), confirmation = workspace.mailComposeConfirmation(stale);
  client.connected = false;
  workspace.onDisconnected();
  state.generation++;
  client.connected = true;
  await workspace.reconnect();
  delivery.resolve({ ok: true });
  assert.equal(await workspace.sendMailCompose(stale, confirmation), false);
  assert.equal(sends().length, 0);
  assert.equal(workspace.mailComposeText, 'Confirmed text');
  assert.equal(await send(), true);
  assert.equal(sends().length, 1);
});

test('B04 a failed account refresh cannot carry old send eligibility onto a new connection', async () => {
  const { workspace, client, state, delivery, start, send, sends } = composeHarness();
  await start();
  const request = globalThis.__inboxRequest;
  globalThis.__inboxRequest = async call => {
    if (pathOnly(call.path) === '/api/v1/mail/accounts') throw new HttpFailure(503, 'offline');
    return request(call);
  };
  try {
    client.connected = false;
    workspace.onDisconnected();
    state.generation++;
    client.connected = true;
    await workspace.reconnect();
    await waitFor(() => !workspace.mailComposeBusy);
    delivery.resolve({ ok: true });
    assert.equal(await send(), false);
    assert.equal(sends().length, 0);
    assert.equal(workspace.mailComposeText, 'Confirmed text');
  } finally {
    globalThis.__inboxRequest = request;
  }
});

test('B04 an unrecognized response is not a delivery receipt and must retain the confirmed content', async () => {
  const { workspace, delivery, sends, start, send } = composeHarness();
  await start();
  delivery.resolve({ ok: false });
  assert.equal(await send(), false);
  workspace.closeMailCompose();
  await workspace.openMailCompose();
  assert.equal(workspace.mailComposeText, 'Confirmed text');
  assert.equal(workspace.mailComposeBlocked, true);
  assert.equal(sends().length, 1);
});

test('B01 two workspaces cannot use a late reply acknowledgement to consume another editor’s successor', async () => {
  const data = mailDetail(), row = rowFor(data), gate = Promise.withResolvers();
  const f = makeHarness({ rows: [data], handle: async call => {
    if (pathOnly(call.path).endsWith('/reply')) return gate.promise;
  } });
  const a = createInboxWorkspace(), b = createInboxWorkspace();
  await a.open(f.client, row);
  a.setReplyDraft('Submitted');
  await a.draftWrite;
  await b.open(f.client, row);
  const sending = a.replyInbox(a.replyDraft, a.replyConfirmationSnapshot(a.replyDraft));
  await waitFor(() => f.calls.some(call => pathOnly(call.path).endsWith('/reply')));
  b.setReplyDraft('From second pane');
  await b.draftWrite;
  gate.resolve({ item: { ...data, replied: true } });
  assert.equal(await sending, true);
  await Promise.all([a.close(), b.close()]);
  await a.open(f.client, row);
  assert.equal(a.replyDraft, 'From second pane');
});

test('B01 a completed preview cannot overwrite a second workspace edit across wrappers of one store', async () => {
  const data = mailDetail(), row = rowFor(data);
  const f = makeHarness({ rows: [data], handle: async call => {
    if (pathOnly(call.path).endsWith('/draft')) return { text: 'Not current' };
  } });
  const a = createInboxWorkspace(), b = createInboxWorkspace();
  await a.open(f.client, row);
  a.setReplyDraft('Original');
  await a.draftWrite;
  const preview = await a.fetchDraftReply(data.id);
  await b.open({ ...f.client }, row);
  b.setReplyDraft('Newer in other pane');
  await b.draftWrite;
  await a.applyGeneratedDraft(row, data.id, preview.draft, preview.changes, undefined, preview);
  await a.draftWrite;
  await Promise.all([a.close(), b.close()]);
  await a.open(f.client, row);
  assert.equal(a.replyDraft, 'Newer in other pane');
});

test('B01 storage compare prevents a reply acknowledgement from erasing a newer external record', async () => {
  const data = mailDetail(), row = rowFor(data), gate = Promise.withResolvers();
  const f = makeHarness({ rows: [data], handle: async call => {
    if (pathOnly(call.path).endsWith('/reply')) return gate.promise;
  } });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  workspace.setReplyDraft('Submitted');
  await workspace.draftWrite;
  const sending = workspace.replyInbox('Submitted', workspace.replyConfirmationSnapshot('Submitted'));
  await waitFor(() => f.calls.some(call => pathOnly(call.path).endsWith('/reply')));
  const key = [...f.state.views.keys()].find(key => key.includes('inbox:reply:'));
  const newer = JSON.stringify({ ...JSON.parse(f.state.views.get(key)), text: 'External revision' });
  f.state.views.set(key, newer);
  gate.resolve({ item: { ...data, replied: true } });
  assert.equal(await sending, true);
  assert.equal(f.state.views.get(key), newer);
  assert.equal(workspace.replyDraft, 'External revision');
});

test('B04 a failed local save survives sheet close, retains a visible error and retries on a later edit', async () => {
  const { workspace, client, start, stored } = composeHarness();
  await start();
  const save = client.saveView.bind(client);
  client.saveView = async () => { throw new Error('storage_unavailable'); };
  workspace.setMailComposeField('text', 'Not saved yet');
  workspace.closeMailCompose();
  await workspace.composeWrite;
  await workspace.openMailCompose();
  assert.equal(workspace.mailComposeText, 'Not saved yet');
  assert.equal(workspace.mailComposeError, 'draft_save_failed');
  client.saveView = save;
  workspace.setMailComposeField('text', 'Retry after recovery');
  await workspace.composeWrite;
  assert.equal(stored().text, 'Retry after recovery');
  assert.equal(workspace.mailComposeError, '');
});

test('B04 a second client wrapper sharing the captured lease cannot lose newer edits on delivery', async () => {
  const { workspace, client, delivery, sends, start, send, stored } = composeHarness();
  await start();
  const other = createInboxWorkspace();
  await other.open({ ...client });
  await other.openMailCompose();
  const pending = send();
  await waitFor(() => sends().length === 1);
  other.setMailComposeField('text', 'Other window');
  await other.composeWrite;
  delivery.resolve({ ok: true });
  assert.equal(await pending, true);
  assert.equal(stored().text, 'Other window');
  assert.equal(other.mailComposeText, 'Other window');
});

test('B04 a delivery cannot overwrite an external draft in the same storage slot', async () => {
  const { delivery, sends, stored, start, send, state } = composeHarness();
  await start();
  const pending = send();
  await waitFor(() => sends().length === 1);
  const key = [...state.views.keys()].find(key => key.includes('inbox:mail-compose:'));
  state.views.set(key, JSON.stringify({ ...stored(), text: 'New external draft', state: 'draft', operation_id: '' }));
  delivery.resolve({ ok: true });
  assert.equal(await pending, true);
  assert.equal(stored().text, 'New external draft');
});

test('B01 an older pane reconnecting cannot persist its cached text over a later pane edit', async () => {
  const data = mailDetail(), row = rowFor(data), f = makeHarness({ rows: [data] });
  const first = createInboxWorkspace(), second = createInboxWorkspace();
  await first.open(f.client, row);
  first.setReplyDraft('Before disconnect');
  await first.draftWrite;
  await second.open(f.client, row);
  second.setReplyDraft('Most recent');
  await second.draftWrite;
  first.onDisconnected();
  f.state.generation++;
  await first.reconnect();
  await Promise.all([first.close(), second.close()]);
  await first.open(f.client, row);
  assert.equal(first.replyDraft, 'Most recent');
});

test('B01 an old preview stays invalid after another pane edits and restores the same text', async () => {
  const data = mailDetail(), row = rowFor(data);
  const f = makeHarness({ rows: [data], handle: async call => {
    if (pathOnly(call.path).endsWith('/draft')) return { text: 'Stale proposal' };
  } });
  const first = createInboxWorkspace(), second = createInboxWorkspace();
  await first.open(f.client, row);
  first.setReplyDraft('Deliberately retained');
  await first.draftWrite;
  const preview = await first.fetchDraftReply(data.id);
  await second.open(f.client, row);
  second.setReplyDraft('Intermediate');
  second.setReplyDraft('Deliberately retained');
  await second.draftWrite;
  await first.applyGeneratedDraft(row, data.id, preview.draft, preview.changes, undefined, preview);
  assert.equal(first.replyDraft, 'Deliberately retained');
});

test('B01 an unreadable reply draft cannot be overwritten by a blank editor', async () => {
  const data = mailDetail(), row = rowFor(data), f = makeHarness({ rows: [data] });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  workspace.setReplyDraft('Do not lose');
  await workspace.draftWrite;
  await workspace.close();
  const load = f.client.loadView.bind(f.client);
  f.client.loadView = async () => { throw new Error('storage_unavailable'); };
  await workspace.open(f.client, row);
  workspace.setReplyDraft('Blank editor overwrite');
  await workspace.draftWrite;
  await workspace.close();
  f.client.loadView = load;
  await workspace.open(f.client, row);
  assert.equal(workspace.replyDraft, 'Do not lose');
});

for (const pane of ['this pane', 'another pane']) {
  test('B01 a confirmed reply becomes stale after an edit in ' + pane + ' even when text is restored', async () => {
    const data = mailDetail(), row = rowFor(data);
    const f = makeHarness({ rows: [data], handle: async call => {
      if (pathOnly(call.path).endsWith('/reply')) return { item: { ...data, replied: true } };
    } });
    const first = createInboxWorkspace(), other = createInboxWorkspace();
    await first.open(f.client, row);
    first.setReplyDraft('Original');
    await first.draftWrite;
    const confirmation = first.replyConfirmationSnapshot('Original');
    await other.open(f.client, row);
    const editor = pane === 'this pane' ? first : other;
    editor.setReplyDraft('Changed');
    editor.setReplyDraft('Original');
    await editor.draftWrite;
    assert.equal(await first.replyInbox('Original', confirmation), false);
    assert.equal(f.calls.some(call => pathOnly(call.path).endsWith('/reply')), false);
    assert.equal(editor.replyDraft, 'Original');
  });
}

test('B01 a confirmed reply cannot be replayed after reopening the same item', async () => {
  const data = mailDetail(), row = rowFor(data);
  const f = makeHarness({ rows: [data], handle: async call => {
    if (pathOnly(call.path).endsWith('/reply')) return { item: { ...data, replied: true } };
  } });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  workspace.setReplyDraft('Persisted');
  await workspace.draftWrite;
  const stale = workspace.replyConfirmationSnapshot('Persisted');
  await workspace.close();
  await workspace.open(f.client, row);
  assert.equal(await workspace.replyInbox('Persisted', stale), false);
  assert.equal(workspace.replyDraft, 'Persisted');
  assert.equal(await workspace.replyInbox('Persisted', workspace.replyConfirmationSnapshot('Persisted')), true);
  assert.equal(f.calls.filter(call => pathOnly(call.path).endsWith('/reply')).length, 1);
});

test('B01 a failed reply save remains visible and recoverable after leaving the item', async () => {
  const data = mailDetail(), row = rowFor(data), f = makeHarness({ rows: [data] });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  workspace.setReplyDraft('Persisted original');
  await workspace.draftWrite;
  const save = f.client.saveView.bind(f.client);
  f.client.saveView = async () => { throw new Error('storage_unavailable'); };
  workspace.setReplyDraft('Unwritten edit');
  await workspace.close();
  await workspace.open(f.client, row);
  assert.equal(workspace.replyDraft, 'Unwritten edit');
  assert.equal(workspace.error, 'draft_save_failed');
  f.client.saveView = save;
  workspace.setReplyDraft('Recovered edit');
  await workspace.draftWrite;
  assert.equal(workspace.error, '');
  await workspace.close();
  await workspace.open(f.client, row);
  assert.equal(workspace.replyDraft, 'Recovered edit');
});

const drainInboxTasks = () => new Promise(resolve => setImmediate(resolve));

async function inboxListFixture(rows, handle, beforeOpen) {
  const { createInboxListPage } = await import('./support/inbox-list-page.mjs');
  const fixture = makeHarness({ rows, handle });
  const workspace = createInboxWorkspace();
  await beforeOpen?.(fixture.client);
  const host = createInboxListPage(fixture.client, workspace);
  host.page.aboutToAppear();
  await drainInboxTasks();
  assert.equal(host.page.initialOpenDone, true);
  return { ...fixture, ...host, workspace };
}

test('B36 collapsing a source removes its hidden rows from Select All and keyboard focus', async () => {
  const { page, workspace } = await inboxListFixture([
    item('hidden', { source: 'lark', kind: 'dm', account: 'chat' }), item('visible')
  ]);
  assert.deepEqual(page.visibleInboxIds(), ['hidden', 'visible']);
  page.focusedRowIndex = 0;
  assert.equal(page.focusedInboxId(), 'hidden');
  page.toggleSection(page.sections.find(section => section.sourceGroup === 'lark'));
  assert.ok(page.collapsedSources.includes('action/lark'));
  page.selectAllVisibleInbox();
  assert.deepEqual(workspace.selectedIds, ['visible']);
  assert.equal(page.focusedInboxId(), 'visible');
  assert.deepEqual(page.visibleInboxRows().map(row => row.id), ['visible']);
});

test('B36 expanding a folded tier immediately exposes its rows to keyboard selection', async () => {
  const { page, workspace } = await inboxListFixture([item('normal'), item('quiet', { tier: 'noise' })]);
  workspace.statusFilter = 'all';
  page.syncItemRows();
  assert.deepEqual(page.visibleInboxIds(), ['normal']);
  page.toggleSection(page.sections.find(section => section.tier === 'noise'));
  assert.equal(page.groupOpen('noise'), true);
  page.selectAllVisibleInbox();
  assert.deepEqual(workspace.selectedIds, ['normal', 'quiet']);
  page.toggleSection(page.sections.find(section => section.tier === 'noise'));
  page.selectAllVisibleInbox();
  assert.deepEqual(workspace.selectedIds, ['normal']);
});

test('B36 restoring saved source folds after the initial row projection cannot retain hidden targets', async () => {
  const { page, workspace } = await inboxListFixture([
    item('hidden', { source: 'lark', kind: 'dm', account: 'chat' }), item('visible')
  ]);
  await page.model.saveView('inbox.group-folds', JSON.stringify({ collapsed: ['action/lark'] }));
  page.restoreFolds();
  await drainInboxTasks();
  assert.deepEqual(page.collapsedSources, ['action/lark']);
  page.selectAllVisibleInbox();
  assert.deepEqual(workspace.selectedIds, ['visible']);
});

function capturedInboxBulkCalls(fixture) {
  return fixture.calls.filter(call => call.method === 'POST' && pathOnly(call.path) === '/api/v1/inbox/bulk');
}

for (const filter of ['search', 'dm', 'folder']) {
  test('B37 Clear Tier submits exactly the IDs and displayed versions in the ' + filter + ' view', async () => {
    const tier = filter === 'search' ? 'noise' : 'action';
    const f = await inboxListFixture([
      item('keep', { version: 'seen-7', tier, title: 'Only match', kind: 'dm', source: 'lark', folder: 'Review/Today' }),
      item('excluded', { version: 'seen-8', tier, title: 'Unrelated', kind: 'mail', source: 'mail', folder: 'Elsewhere' })
    ]);
    if (filter === 'search') f.workspace.setSearch('Only match');
    if (filter === 'dm') f.workspace.kindFilter = 'dm';
    if (filter === 'folder') f.workspace.folderFilter = 'Review';
    f.page.syncItemRows();
    assert.deepEqual(f.page.visibleInboxIds(), ['keep']);
    await f.page.clearTierInView();
    const posted = capturedInboxBulkCalls(f);
    assert.equal(posted.length, 1);
    assert.deepEqual(posted[0].body, { action: 'done', items: [{ id: 'keep', version: 'seen-7' }] });
  });
}

test('B37 an empty filtered tier never falls back to a manager-wide bulk write', async () => {
  const f = await inboxListFixture([item('excluded', { version: 'v1', tier: 'noise' })]);
  f.workspace.setSearch('no visible results');
  f.page.syncItemRows();
  assert.deepEqual(f.page.visibleInboxIds(), []);
  await f.page.clearTierInView();
  assert.equal(capturedInboxBulkCalls(f).length, 0);
});

const inboxBatchRows = count => Array.from({ length: count }, (_, i) => item('row-' + i, { version: 'version-' + i }));
for (const count of [9, 10, 11]) {
  test('B37 Clear Tier asks before writing from ten targets inclusive, count ' + count, async () => {
    const rows = inboxBatchRows(count), f = await inboxListFixture(rows);
    await f.page.clearTierInView();
    if (count >= 10) {
      assert.equal(capturedInboxBulkCalls(f).length, 0, 'no receipt may be requested before explicit confirmation');
      assert.equal(f.dialogs.length, 1);
      const dialog = f.dialogs[0];
      assert.ok([dialog.title, dialog.message, dialog.secondaryButton.value].join(' ').includes(String(count)));
      await dialog.secondaryButton.action();
      await drainInboxTasks();
    } else {
      assert.equal(f.dialogs.length, 0);
    }
    const posted = capturedInboxBulkCalls(f);
    assert.equal(posted.length, 1);
    assert.deepEqual(posted[0].body, { action: 'done', items: rows.map(({ id, version }) => ({ id, version })) });
  });
}

test('B37 cancel and a stale confirmation after changing account cannot clear either account', async () => {
  const f = await inboxListFixture(inboxBatchRows(10));
  await f.page.clearTierInView();
  assert.equal(capturedInboxBulkCalls(f).length, 0);
  await f.dialogs[0].primaryButton.action();
  assert.equal(capturedInboxBulkCalls(f).length, 0);
  await f.page.clearTierInView();
  f.workspace.accountFilter = 'other';
  f.page.syncItemRows();
  await f.dialogs[1].secondaryButton.action();
  await drainInboxTasks();
  assert.equal(capturedInboxBulkCalls(f).length, 0);
});

test('B36 shift selection between two open groups cannot cross-select a collapsed middle group', async () => {
  const { page, workspace } = await inboxListFixture([
    item('left', { source: 'lark', kind: 'dm', account: 'chat' }),
    item('middle', { account: 'box-a' }), item('right', { account: 'box-b' })
  ]);
  const groups = page.sections.filter(section => section.sourceGroup);
  assert.equal(groups.length, 3);
  const [first, , last] = page.visibleInboxIds();
  page.toggleSection(groups[1]);
  page.toggleInboxSelectionWithShift(first);
  page.shiftHeld = true;
  page.toggleInboxSelectionWithShift(last);
  assert.deepEqual(workspace.selectedIds, [first, last]);
});

async function inboxMetadataFixture() {
  const rows = [mailDetail('list-draft')];
  const state = { revision: 1, rows, hold: null };
  const f = await inboxListFixture(rows, async call => {
    const rev = state.revision;
    const path = pathOnly(call.path);
    if (path === '/api/v1/inbox') {
      if (state.listHold) await state.listHold.promise;
      return { items: state.rows };
    }
    if (path === '/api/v1/interactions') {
      if (state.hold) await state.hold.promise;
      return { interactions: [{ id: 'question-' + rev, kind: 'question', manager: 'work',
        machine_id: 'machine', session_id: 'session', questions: [{ question: 'Question ' + rev }] }] };
    }
    if (path === '/api/v1/mail/accounts') {
      if (state.hold) await state.hold.promise;
      return { accounts: [{ id: 'mail-a', email: 'account-' + rev + '@example.test' }] };
    }
  }, client => {
    const session = ResourceRow.from({ machine_id: 'machine', session_id: 'session', manager: 'work' }, 'session');
    session.group = client.profile.id;
    client.sessions = [session];
  });
  const projection = () => [
    f.workspace.waitingAgents.map(row => row.readData().inbox_interaction),
    f.workspace.filterAccountName('mail-a')
  ];
  assert.deepEqual(projection(), [['question-1'], 'account-1@example.test']);
  return { ...f, projection, metadata: state };
}

async function visitListDraft(f) {
  f.page.openDraftReplyFor(f.workspace.items[0]);
  await drainInboxTasks();
  assert.equal(f.page.draftReplyOpen, true);
  f.closeDraft();
  assert.equal(f.page.draftReplyOpen, false);
}

test('B38 a list refresh after dismissing a draft sheet still updates waiting requests and account metadata', async () => {
  const f = await inboxMetadataFixture();
  await visitListDraft(f);
  f.metadata.revision++;
  await f.workspace.refresh(true);
  await drainInboxTasks();
  assert.deepEqual(f.projection(), [['question-2'], 'account-2@example.test']);
});

test('B38 reconnecting a list after dismissing a draft sheet refreshes list membership, not the previous detail', async () => {
  const f = await inboxMetadataFixture();
  await visitListDraft(f);
  f.workspace.onDisconnected();
  f.state.generation++;
  f.metadata.rows = [item('new-list-item')];
  await f.workspace.reconnect();
  await drainInboxTasks();
  assert.deepEqual(f.workspace.items.map(row => row.id), ['new-list-item']);
});

test('B38 a pushed Inbox event invalidates recent metadata without waiting for a second push', async () => {
  const f = await inboxMetadataFixture();
  f.metadata.revision++;
  f.metadata.rows = [item('pushed-item')];
  f.push();
  await drainInboxTasks();
  assert.deepEqual(f.workspace.items.map(row => row.id), ['pushed-item']);
  assert.deepEqual(f.projection(), [['question-2'], 'account-2@example.test']);
});

test('B38 a passive list refresh cannot discard a pending explicit metadata refresh and throttle its replacement', async () => {
  const f = await inboxMetadataFixture();
  f.metadata.revision++;
  const gate = Promise.withResolvers();
  f.metadata.hold = gate;
  const forced = f.workspace.refresh(true);
  await drainInboxTasks();
  assert.equal(f.calls.filter(call => pathOnly(call.path) === '/api/v1/interactions').length, 2);
  const passive = f.workspace.refresh(false);
  await drainInboxTasks();
  gate.resolve();
  await Promise.all([forced, passive]);
  await drainInboxTasks();
  assert.deepEqual(f.projection(), [['question-2'], 'account-2@example.test']);
});

test('B36 applying a bulk receipt scans loaded records linearly and preserves untouched bindings', async t => {
  const fresh = inboxBatchRows(360), history = inboxBatchRows(180).map(row => ({
    ...row, id: 'old-' + row.id, done_at: '2026-11-13T00:00:00Z'
  }));
  const changed = fresh.concat(history).filter((_, i) => i % 2).map(row => ({ ...row, title: 'New ' + row.id }));
  const gate = Promise.withResolvers();
  let blockRefresh = false;
  const f = makeHarness({ rows: fresh, handle: async call => {
    if (pathOnly(call.path) === '/api/v1/inbox/bulk') return { action: 'done', changed };
    if (blockRefresh && pathOnly(call.path) === '/api/v1/inbox') return gate.promise;
  } });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client);
  workspace.doneItems = history.map(rowFor);
  const original = workspace.items[0], old = workspace.doneItems[0];
  const loaded = workspace.items.concat(workspace.doneItems);
  let reads = 0;
  for (const row of loaded) {
    const key = row.key.bind(row);
    row.key = () => { reads++; return key(); };
  }
  blockRefresh = true;
  try {
    const reply = await workspace.bulkAction('done', changed.map(({ id, version }) => ({ id, version })));
    assert.equal(reply.changed.length, changed.length);
    assert.equal(workspace.items[0], original);
    assert.equal(workspace.doneItems[0], old);
    assert.equal(workspace.items[359].title, 'New row-359');
    assert.equal(workspace.doneItems[179].title, 'New old-row-179');
    t.diagnostic('Inbox bulk identity lookups: ' + reads + ' for ' + loaded.length + ' records and ' + changed.length + ' updates');
    assert.ok(reads <= loaded.length * 3, 'a receipt must not restart a list scan for each changed record');
  } finally {
    gate.resolve({ items: fresh });
    await drainInboxTasks();
  }
});

test('B37 a filtered tier includes folded matches but never a different tier or folder', async () => {
  const f = await inboxListFixture([
    item('shown', { source: 'lark', kind: 'dm', folder: 'Work', version: 'visible-v1' }),
    item('folded', { source: 'mail', folder: 'Work/Board', version: 'hidden-v2' }),
    item('wrong-tier', { tier: 'fyi', folder: 'Work', version: 'outside-v3' }),
    item('wrong-folder', { folder: 'Private', version: 'outside-v4' })
  ]);
  f.workspace.folderFilter = 'Work';
  f.page.syncItemRows();
  f.page.toggleSection(f.page.sections.find(section => section.sourceGroup.startsWith('mail:')));
  f.page.syncItemRows();
  assert.deepEqual(f.page.visibleInboxIds(), ['shown']);
  await f.page.clearTierInView();
  assert.deepEqual(capturedInboxBulkCalls(f).map(call => call.body), [{
    action: 'done', items: [{ id: 'shown', version: 'visible-v1' }, { id: 'folded', version: 'hidden-v2' }]
  }]);
});

test('B37 a missing item version must not become an unconditional bulk write', async () => {
  const f = await inboxListFixture([item('missing-version'), item('valid', { version: 'v2' })]);
  await f.page.clearTierInView();
  assert.equal(capturedInboxBulkCalls(f).length, 0);
  assert.equal(f.workspace.error, 'request_updated');
});

test('B37 confirmation distinguishes the full filtered tier, visible matches and existing selection', async () => {
  const rows = inboxBatchRows(12);
  rows[0].source = 'lark';
  rows[0].kind = 'dm';
  const f = await inboxListFixture(rows);
  f.page.toggleSection(f.page.sections.find(section => section.sourceGroup === 'lark'));
  f.page.syncItemRows();
  f.workspace.selectedIds = ['row-1', 'row-2'];
  f.workspace.selecting = true;
  await f.page.clearTierInView();
  assert.equal(capturedInboxBulkCalls(f).length, 0);
  assert.equal(f.dialogs.length, 1);
  for (const count of [12, 11, 2]) {
    assert.match(f.dialogs[0].message, new RegExp('\\b' + count + '\\b'));
  }
  await f.dialogs[0].secondaryButton.action();
  await drainInboxTasks();
  assert.deepEqual(capturedInboxBulkCalls(f)[0].body.items, rows.map(({ id, version }) => ({ id, version })));
});

test('B38 the list keeps its refresh owner while the draft editor is open, and applied text survives closing', async () => {
  const f = await inboxMetadataFixture();
  f.page.openDraftReplyFor(f.workspace.items[0]);
  await drainInboxTasks();
  assert.equal(f.page.draftReplyOpen, true);
  const binding = f.draftBinding(), editor = binding.inbox || binding.workspace;
  f.metadata.revision++;
  await f.workspace.refresh(true);
  await drainInboxTasks();
  assert.deepEqual(f.projection(), [['question-2'], 'account-2@example.test']);
  const proposal = { current: () => true, mentions: [] };
  assert.equal(binding.onApplyDraft('Applied to this item', [], proposal), true);
  binding.onClose();
  await editor.draftWrite;
  const detail = createInboxWorkspace();
  await detail.open(f.client, rowFor(f.metadata.rows[0]));
  assert.equal(detail.replyDraft, 'Applied to this item');
});

test('B38 a passive list request that supersedes a forced read inherits the required metadata refresh', async () => {
  const f = await inboxMetadataFixture();
  f.metadata.revision++;
  const gate = Promise.withResolvers();
  f.metadata.listHold = gate;
  const forced = f.workspace.refresh(true);
  await drainInboxTasks();
  assert.equal(f.workspace.loading, true);
  f.metadata.listHold = null;
  const passive = f.workspace.refresh(false);
  await drainInboxTasks();
  gate.resolve();
  await Promise.all([forced, passive]);
  await drainInboxTasks();
  assert.deepEqual(f.projection(), [['question-2'], 'account-2@example.test']);
});

test('B36 an unchanged receipt retains the precise list and row references', async () => {
  const f = await inboxListFixture([item('kept', { version: 'v1' })], async call => {
    if (pathOnly(call.path) === '/api/v1/inbox/bulk') return { action: 'done', unchanged: ['kept'], changed: [] };
  });
  const before = f.workspace.items;
  const result = await f.workspace.bulkAction('done', [{ id: 'kept', version: 'v1' }]);
  assert.deepEqual(result.unchanged, ['kept']);
  assert.equal(f.workspace.items, before);
  assert.equal(f.workspace.items[0], before[0]);
});

test('B37 only versions belonging to the active manager can enter a tier request', async () => {
  const f = await inboxListFixture([
    item('same', { manager: 'other', version: 'unrelated' }),
    item('same', { manager: 'work', version: 'ours' }),
    item('another', { manager: 'other', version: 'foreign' })
  ]);
  await f.page.clearTierInView();
  const requests = capturedInboxBulkCalls(f);
  assert.equal(requests.length, 1);
  assert.deepEqual(requests[0].body.items, [{ id: 'same', version: 'ours' }]);
});

test('B37 a confirmation keeps the original versioned target set across a list push', async () => {
  const rows = inboxBatchRows(10), expected = rows.map(({ id, version }) => ({ id, version }));
  const f = await inboxListFixture(rows);
  await f.page.clearTierInView();
  assert.equal(capturedInboxBulkCalls(f).length, 0);
  rows[0] = item('row-0', { version: 'updated-after-tap' });
  rows.push(item('new-arrival', { version: 'not-confirmed' }));
  await f.workspace.refresh(true);
  f.page.syncItemRows();
  await f.dialogs[0].secondaryButton.action();
  await drainInboxTasks();
  const requests = capturedInboxBulkCalls(f);
  assert.equal(requests.length, 1);
  assert.deepEqual(requests[0].body.items, expected);
});

test('B38 a delayed sheet dismissal cannot close the next list draft editor', async () => {
  const f = await inboxListFixture([mailDetail('first'), mailDetail('second')]);
  f.page.openDraftReplyFor(f.workspace.items[0]);
  await drainInboxTasks();
  const previous = f.draftBinding();
  previous.onClose();
  f.page.openDraftReplyFor(f.workspace.items[1]);
  await drainInboxTasks();
  assert.equal(f.page.draftReplyOpen, true);
  previous.onClose();
  assert.equal(f.page.draftReplyOpen, true);
  const active = f.draftBinding();
  assert.equal(active.itemId, 'second');
  active.onClose();
});

async function inboxEditorPair() {
  const data = mailDetail(), row = rowFor(data);
  const f = makeHarness({ rows: [data], handle: async call => {
    if (pathOnly(call.path).endsWith('/reply')) return { item: data };
  } });
  const older = createInboxWorkspace(), current = createInboxWorkspace();
  await older.open(f.client, row);
  older.setReplyDraft('Initial text');
  await older.draftWrite;
  await current.open({ ...f.client }, row);
  current.setReplyDraft('Newer reply');
  await current.draftWrite;
  const reopened = async () => {
    const reader = createInboxWorkspace();
    await reader.open(f.client, row);
    return reader;
  };
  return { ...f, older, current, reopened };
}

test('B01 editor2 a stale edit preserves the newer draft and the complete local alternative after close', async () => {
  const { older, current, reopened } = await inboxEditorPair();
  older.setReplyDraft('Initial text!');
  older.setReplyDraft('Initial text!!');
  await older.draftWrite;
  assert.equal(older.replyDraft, 'Initial text!!');
  await Promise.all([older.close(), current.close()]);
  const reader = await reopened();
  assert.equal(reader.replyDraft, 'Newer reply');
  assert.deepEqual(reader.replyDraftChoices.map(choice => choice.text), ['Newer reply', 'Initial text!!']);
  assert.equal(await reader.chooseReplyDraft(reader.replyDraftChoices[1]), true);
  assert.equal(reader.replyDraft, 'Initial text!!');
  assert.equal(reader.replyDraftChoices.length, 0);
  await reader.close();
  assert.equal((await reopened()).replyDraft, 'Initial text!!');
});

test('B01 editor2 an unresolved conflict refuses dispatch on both windows until an explicit choice', async () => {
  const { older, current, calls } = await inboxEditorPair();
  older.setReplyDraft('Initial text!');
  await older.draftWrite;
  for (const editor of [older, current]) {
    const value = editor.replyDraft;
    assert.equal(await editor.replyInbox(value, editor.replyConfirmationSnapshot(value)), false);
  }
  assert.equal(calls.some(call => pathOnly(call.path).endsWith('/reply')), false);
  assert.equal(await current.chooseReplyDraft(current.replyDraftChoices[0]), true);
  assert.equal(await current.replyInbox('Newer reply', current.replyConfirmationSnapshot('Newer reply')), true);
  assert.equal(calls.filter(call => pathOnly(call.path).endsWith('/reply')).length, 1);
});

test('B01 editor2 a third edit invalidates an open conflict choice, even after the text returns to an old value', async () => {
  const { older, current, reopened } = await inboxEditorPair();
  older.setReplyDraft('Initial text!');
  await older.draftWrite;
  const reader = await reopened();
  assert.equal(reader.replyDraft, 'Newer reply');
  const stale = reader.replyDraftChoices[1];
  older.setReplyDraft('Initial text!!');
  older.setReplyDraft('Initial text!');
  await older.draftWrite;
  assert.equal(await reader.chooseReplyDraft(stale), false);
  assert.equal(reader.replyDraftChoices.length, 2);
  assert.equal(await reader.chooseReplyDraft(reader.replyDraftChoices[0]), true);
  await Promise.all([older.close(), current.close(), reader.close()]);
  assert.equal((await reopened()).replyDraft, 'Newer reply');
});

test('B01 editor2 failed choice persistence keeps both candidates, and retry never auto-sends', async () => {
  const { older, current, client, calls, reopened } = await inboxEditorPair();
  older.setReplyDraft('Draft after conflict');
  await older.draftWrite;
  await Promise.all([older.close(), current.close()]);
  const reader = await reopened();
  assert.equal(reader.replyDraft, 'Newer reply');
  const save = client.saveView.bind(client);
  client.saveView = async () => { throw new Error('storage_unavailable'); };
  assert.equal(await reader.chooseReplyDraft(reader.replyDraftChoices[1]), false);
  assert.equal(reader.replyDraftChoices.length, 2);
  assert.equal(reader.error, 'draft_save_failed');
  client.saveView = save;
  assert.equal(await reader.chooseReplyDraft(reader.replyDraftChoices[1]), true);
  await reader.close();
  assert.equal((await reopened()).replyDraft, 'Draft after conflict');
  assert.equal(calls.some(call => pathOnly(call.path).endsWith('/reply')), false);
});

test('B01 editor2 a stale window cannot present a fresh confirmation for a reply replaced in another window', async () => {
  const { older, calls } = await inboxEditorPair();
  assert.equal(await older.replyInbox(older.replyDraft, older.replyConfirmationSnapshot(older.replyDraft)), false);
  assert.equal(calls.some(call => pathOnly(call.path).endsWith('/reply')), false);
});

test('B01 editor2 external CAS conflicts keep both versions even when no in-process clock has advanced', async () => {
  const data = mailDetail(), row = rowFor(data), f = makeHarness({ rows: [data] });
  const reader = createInboxWorkspace();
  await reader.open(f.client, row);
  reader.setReplyDraft('Original');
  await reader.draftWrite;
  const key = [...f.state.views.keys()].find(key => key.includes('inbox:reply:'));
  f.state.views.set(key, JSON.stringify({ ...JSON.parse(f.state.views.get(key)), text: 'External' }));
  reader.setReplyDraft('Local after external');
  await reader.draftWrite;
  await reader.close();
  await reader.open(f.client, row);
  assert.equal(reader.replyDraft, 'External');
  assert.ok(JSON.stringify([...f.state.views.values()]).includes('Local after external'));
  assert.deepEqual(reader.replyDraftChoices.map(choice => choice.text), ['External', 'Local after external']);
});

function selectionRows() {
  return [item('X', { source: 'lark', kind: 'dm', account: 'chat', version: 'v1' }), item('Y', { version: 'v1' })];
}

test('B36 editor2 hidden selections retain the version seen before a push until explicitly reselected', async () => {
  const rows = selectionRows(), f = await inboxListFixture(rows);
  f.page.selectAllVisibleInbox();
  assert.deepEqual(f.workspace.selectedIds, ['X', 'Y']);
  f.page.toggleSection(f.page.sections.find(section => section.sourceGroup === 'lark'));
  rows[0] = { ...rows[0], version: 'v2', title: 'New unseen activity' };
  f.push();
  await drainInboxTasks();
  f.page.syncItemRows();
  assert.deepEqual(f.page.visibleInboxIds(), ['Y']);
  await f.page.bulkSelected('done');
  assert.deepEqual(capturedInboxBulkCalls(f)[0].body.items, [{ id: 'X', version: 'v1' }, { id: 'Y', version: 'v1' }]);
});

test('B36 editor2 shift extension preserves earlier picked versions, explicit deselect and reselect updates the version', async () => {
  const rows = selectionRows(), f = await inboxListFixture(rows);
  f.page.toggleInboxSelectionWithShift('X');
  rows[0] = { ...rows[0], version: 'v2' };
  f.push();
  await drainInboxTasks();
  f.page.syncItemRows();
  f.page.shiftHeld = true;
  f.page.toggleInboxSelectionWithShift('Y');
  assert.deepEqual(f.workspace.selectedItemTargets().map(target => target.version), ['v1', 'v1']);
  f.page.shiftHeld = false;
  f.page.toggleInboxSelectionWithShift('X');
  f.page.toggleInboxSelectionWithShift('X');
  assert.equal(f.workspace.selectedItemTargets().find(target => target.id === 'X').version, 'v2');
});

test('B36 editor2 selection reads from the presented row, even if newer model rows arrived before the render pass', async () => {
  const rows = selectionRows(), f = await inboxListFixture(rows);
  rows[0] = { ...rows[0], version: 'v2' };
  await f.workspace.refresh(true);
  assert.equal(f.page.visibleInboxRows()[0].readData().version, 'v1');
  f.page.selectAllVisibleInbox();
  await f.page.bulkSelected('dismiss');
  assert.equal(capturedInboxBulkCalls(f)[0].body.items[0].version, 'v1');
});

test('B36 editor2 old picks cannot be retargeted to another manager after a reconnect', async () => {
  const f = await inboxListFixture(selectionRows());
  f.page.selectAllVisibleInbox();
  f.workspace.onDisconnected();
  f.state.generation++;
  f.client.profile.manager = f.state.manager = 'other';
  await f.workspace.reconnect();
  await f.page.bulkSelected('done');
  assert.equal(capturedInboxBulkCalls(f).length, 0);
});

test('B36 editor2 a missing version cannot become an unconditional selected write', async () => {
  const f = await inboxListFixture([item('unversioned')]);
  f.page.selectAllVisibleInbox();
  await f.page.bulkSelected('done');
  assert.equal(capturedInboxBulkCalls(f).length, 0);
  assert.equal(f.workspace.error, 'request_updated');
});

test('B37 editor2 failed and skipped-only receipts preserve picks without success feedback', async () => {
  const f = await inboxListFixture(selectionRows(), async call => {
    if (pathOnly(call.path) === '/api/v1/inbox/bulk') {
      return { action: 'done', failed: ['X'], skipped: [{ id: 'Y', reason: 'changed' }] };
    }
  });
  f.page.selectAllVisibleInbox();
  await f.page.bulkSelected('done');
  await drainInboxTasks();
  assert.deepEqual(f.workspace.selectedIds, ['X', 'Y']);
  assert.ok(f.workspace.error);
  assert.deepEqual(f.signals, []);
});

test('B37 editor2 a partial receipt retires only settled picks, retries the original failed version and limits Undo', async () => {
  const rows = selectionRows();
  let attempt = 0;
  const f = await inboxListFixture(rows, async call => {
    if (pathOnly(call.path) === '/api/v1/inbox/bulk') {
      if (++attempt === 1) return { action: 'done', ids: ['X'], failed: ['Y'], undo: { action: 'reopen', ids: ['X'] } };
      return { action: 'done', ids: ['Y'] };
    }
  });
  f.page.selectAllVisibleInbox();
  rows[1] = { ...rows[1], version: 'v2' };
  await f.page.bulkSelected('done');
  await drainInboxTasks();
  assert.deepEqual(f.workspace.selectedIds, ['Y']);
  assert.equal(f.workspace.selecting, true);
  assert.ok(f.workspace.error);
  assert.ok(f.signals.find(signal => signal.text)?.text.endsWith('1'));
  await f.page.bulkSelected('done');
  assert.deepEqual(capturedInboxBulkCalls(f)[1].body.items, [{ id: 'Y', version: 'v1' }]);
  assert.equal(f.workspace.selecting, false);
});

test('B37 editor2 a late receipt cannot clear a newer manual selection of the same item', async () => {
  const gate = Promise.withResolvers();
  const f = await inboxListFixture(selectionRows(), async call => {
    if (pathOnly(call.path) === '/api/v1/inbox/bulk') return gate.promise;
  });
  f.page.toggleInboxSelectionWithShift('X');
  const sending = f.page.bulkSelected('done');
  await drainInboxTasks();
  f.page.toggleInboxSelectionWithShift('X');
  f.page.toggleInboxSelectionWithShift('X');
  gate.resolve({ action: 'done', ids: ['X'] });
  await sending;
  assert.deepEqual(f.workspace.selectedIds, ['X']);
});

function docInboxItem() {
  return item('doc-item', { source: 'lark', account: 'docs', version: 'doc-v1', kind: 'doc',
    lark: { reply_to: 'om_doc' },
    doc: { notice: 'mention', rows: [{ ref: 'r1', status: [{ field: 'Status', options: [{ name: 'Done' }] }] }] },
    agent: { draft: 'Updated', changes: [{ ref: 'r1', field: 'Status', value: 'Done' }] }
  });
}

for (const text of ['Updated', '']) {
  test('B38 editor2 adopted document changes survive list sheet dismissal and explicit confirmation with ' + (text ? 'text' : 'changes only'), async () => {
    const data = docInboxItem();
    const f = await inboxListFixture([data], async call => {
      if (pathOnly(call.path).endsWith('/reply')) return { item: data };
    });
    f.page.openDraftReplyFor(f.workspace.items[0]);
    await drainInboxTasks();
    const binding = f.draftBinding(), editor = binding.inbox || binding.workspace;
    const proposal = editor.savedReplyPreview(data.id);
    assert.equal(proposal.changes.length, 1);
    assert.equal(binding.onApplyDraft(text, proposal.changes, proposal), true);
    binding.onClose();
    await editor.draftWrite;
    const detail = createInboxWorkspace();
    await detail.open(f.client, rowFor(data));
    assert.equal(detail.replyDraft, text);
    assert.equal(detail.pendingReplyChanges.length, 1);
    assert.equal(f.calls.some(call => pathOnly(call.path).endsWith('/reply')), false);
    assert.equal(await detail.replyInbox(text, detail.replyConfirmationSnapshot(text)), true);
    const call = f.calls.find(call => pathOnly(call.path).endsWith('/reply'));
    assert.deepEqual(call.body.changes, data.agent.changes);
    await detail.close();
    await detail.open(f.client, rowFor(data));
    assert.equal(detail.pendingReplyChanges.length, 0);
  });
}

test('B38 editor2 document changes cannot automatically follow a new target revision into a reply', async () => {
  const data = docInboxItem(), row = rowFor(data), rows = [data], f = makeHarness({ rows });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  const preview = workspace.savedReplyPreview(data.id);
  await workspace.applyGeneratedDraft(row, data.id, preview.draft, preview.changes, undefined, preview);
  await workspace.close();
  const changed = { ...data, version: 'doc-v2' };
  rows[0] = changed;
  f.state.generation++;
  await workspace.open(f.client, rowFor(changed));
  assert.equal(workspace.pendingReplyChanges.length, 1);
  assert.equal(await workspace.replyInbox('Updated', workspace.replyConfirmationSnapshot('Updated')), false);
  const { createInboxListPage } = await import('./support/inbox-list-page.mjs');
  const host = createInboxListPage(f.client, workspace);
  host.page.list = false;
  host.page.confirmReply();
  assert.equal(host.dialogs.length, 1);
  host.dialogs[0].secondaryButton.action();
  await workspace.draftWrite;
  assert.equal(workspace.pendingReplyChanges.length, 0);
  assert.equal(workspace.replyDraft, 'Updated');
  assert.equal(f.calls.some(call => pathOnly(call.path).endsWith('/reply')), false);
});

test('B01 editor2 an edit while the recovery transaction waits defeats the old choice, preserving the new branch', async () => {
  const { older, client, reopened } = await inboxEditorPair();
  older.setReplyDraft('Pending edit');
  await older.draftWrite;
  const reader = await reopened();
  assert.equal(reader.replyDraft, 'Newer reply');
  const entered = Promise.withResolvers(), release = Promise.withResolvers(), save = client.saveView.bind(client);
  client.saveView = async (key, value) => {
    entered.resolve();
    await release.promise;
    await save(key, value);
  };
  const choice = reader.chooseReplyDraft(reader.replyDraftChoices[1]);
  await entered.promise;
  older.setReplyDraft('Still typing');
  release.resolve();
  assert.equal(await choice, false);
  await older.draftWrite;
  const latest = await reopened();
  assert.equal(latest.replyDraft, 'Newer reply');
  assert.deepEqual(latest.replyDraftChoices.map(entry => entry.text), ['Newer reply', 'Still typing']);
});

test('B01 editor2 recovery requires a fresh confirmation after reconnect and never sends a reply automatically', async () => {
  const { older, current, client, state, calls, reopened } = await inboxEditorPair();
  older.setReplyDraft('Keep this alternate');
  await older.draftWrite;
  const reader = await reopened();
  assert.equal(reader.replyDraft, 'Newer reply');
  const { createInboxListPage } = await import('./support/inbox-list-page.mjs');
  const host = createInboxListPage(client, reader);
  host.page.list = false;
  host.page.confirmReplyChoice(reader.replyDraftChoices[1]);
  assert.equal(host.dialogs.length, 1);
  host.dialogs[0].primaryButton.action();
  host.dialogs[0].secondaryButton.action();
  await drainInboxTasks();
  assert.equal(reader.replyDraft, 'Newer reply');
  host.page.confirmReplyChoice(reader.replyDraftChoices[1]);
  reader.onDisconnected();
  state.generation++;
  await reader.reconnect();
  host.dialogs[1].secondaryButton.action();
  await drainInboxTasks();
  assert.equal(reader.replyDraftChoices.length, 2);
  host.page.confirmReply();
  assert.ok(host.dialogs[2].message.includes('Newer reply'));
  host.dialogs[2].buttons[1].action();
  assert.ok(host.dialogs[3].message.includes('Keep this alternate'));
  host.dialogs[3].buttons[2].action();
  host.dialogs[4].secondaryButton.action();
  await drainInboxTasks();
  assert.equal(reader.replyDraft, 'Keep this alternate');
  assert.equal(reader.replyDraftChoices.length, 0);
  assert.equal(calls.some(call => pathOnly(call.path).endsWith('/reply')), false);
  await Promise.all([reader.close(), older.close(), current.close()]);
});

test('B37 editor2 an old Undo receipt cannot reopen an identically named item in another manager', async () => {
  const f = await inboxListFixture(selectionRows(), async call => {
    if (pathOnly(call.path) === '/api/v1/inbox/bulk') return { action: 'done', ids: ['X'], undo: { ids: ['X'] } };
  });
  f.page.toggleInboxSelectionWithShift('X');
  await f.page.bulkSelected('done');
  const undo = f.signals.find(signal => signal.undo)?.undo;
  assert.equal(typeof undo, 'function');
  f.state.manager = f.client.profile.manager = 'other';
  f.state.generation++;
  undo();
  await drainInboxTasks();
  assert.equal(capturedInboxBulkCalls(f).length, 1);
});

test('B37 editor2 a failed whole-tier result reports the refusal without success feedback', async () => {
  const f = await inboxListFixture(selectionRows(), async call => {
    if (pathOnly(call.path) === '/api/v1/inbox/bulk') return { action: 'done', failed: ['X'], skipped: [{ id: 'Y', reason: 'changed' }] };
  });
  await f.page.clearTierInView();
  assert.deepEqual(f.signals, []);
  assert.ok(f.workspace.error);
});

test('B01 editor2 a competing storage write during recovery refreshes the choice and requires review again', async () => {
  const { older, state, reopened } = await inboxEditorPair();
  older.setReplyDraft('Conflict to keep');
  await older.draftWrite;
  const reader = await reopened();
  assert.equal(reader.replyDraft, 'Newer reply');
  const stale = reader.replyDraftChoices[1];
  const key = [...state.views.keys()].find(name => name.includes('inbox:reply:'));
  state.views.set(key, JSON.stringify({ ...JSON.parse(state.views.get(key)), text: 'Third writer' }));
  assert.equal(await reader.chooseReplyDraft(stale), false);
  assert.equal(JSON.parse(state.views.get(key)).text, 'Third writer');
  assert.deepEqual(reader.replyDraftChoices.map(entry => entry.text), ['Third writer', 'Conflict to keep']);
  assert.equal(await reader.chooseReplyDraft(stale), false);
  assert.equal(await reader.chooseReplyDraft(reader.replyDraftChoices[1]), true);
  assert.equal(reader.replyDraft, 'Conflict to keep');
});

test('B01 editor2 invisible mention changes are independently recoverable even with identical reply text', async () => {
  const { older, current, reopened } = await inboxEditorPair();
  current.setReplyMentions([{ ref: 'current-person', name: 'Current Recipient' }]);
  current.setReplyDraft('Identical');
  await current.draftWrite;
  older.setReplyMentions([{ ref: 'local-person', name: 'Local Recipient' }]);
  older.setReplyDraft('Identical');
  await older.draftWrite;
  const reader = await reopened();
  assert.equal(reader.replyMentions[0].ref, 'current-person');
  assert.ok(reader.replyDraftChoices[0].summary.includes('Current Recipient'));
  assert.ok(reader.replyDraftChoices[1].summary.includes('Local Recipient'));
  assert.equal(await reader.chooseReplyDraft(reader.replyDraftChoices[1]), true);
  assert.equal(reader.replyDraft, 'Identical');
  assert.equal(reader.replyMentions[0].ref, 'local-person');
});
test('Queued reply delivery cannot erase a competing durable version while an earlier draft save waits', async () => {
  const data = mailDetail(), row = rowFor(data);
  const f = makeHarness({ rows: [data], handle: async call => {
    if (pathOnly(call.path).endsWith('/reply')) return { item: data };
  } });
  const gate = Promise.withResolvers(), started = Promise.withResolvers();
  const capture = f.client.captureView.bind(f.client);
  f.client.captureView = key => {
    const lease = capture(key);
    return { ...lease, compareAndWrite: async (expected, next) => {
      if (JSON.parse(next).text === 'Submitted') {
        started.resolve([lease.storageKey, next]);
        await gate.promise;
      }
      await lease.compareAndWrite(expected, next);
    } };
  };
  const workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  workspace.setReplyDraft('Submitted');
  const [key, next] = await started.promise;
  const sent = workspace.replyInbox('Submitted', workspace.replyConfirmationSnapshot('Submitted'));
  await new Promise(resolve => setImmediate(resolve));
  f.state.views.set(key, JSON.stringify({ ...JSON.parse(next), text: 'Other process' }));
  gate.resolve();
  await sent;
  await workspace.draftWrite;
  assert.equal(JSON.parse(f.state.views.get(key)).text, 'Other process');
  assert.equal(workspace.replyDraft, 'Other process');
});

test('P1 non-edit reconnect conflict reloads baseline and never wedges edits across close and reopen', async () => {
  const data = mailDetail(), row = rowFor(data);
  const f = makeHarness({ rows: [data] });
  let failRead = false;
  let capturedKey = '';
  const capture = f.client.captureView.bind(f.client);
  f.client.captureView = key => {
    const lease = capture(key);
    capturedKey = lease.storageKey;
    return {
      ...lease,
      read: async () => {
        if (failRead) throw new Error('io_read_failed');
        return lease.read();
      }
    };
  };

  // Case A: readable external conflict during finishReconnectDraft -> next edit branches cleanly, close+reopen recovers.
  const ws = createInboxWorkspace();
  await ws.open(f.client, row);
  ws.setReplyDraft('Local before reconnect');
  await ws.draftWrite;
  ws.onDisconnected();
  f.state.generation++;
  f.state.views.set(capturedKey, JSON.stringify({ text: 'External peer draft' }));
  await ws.reconnect();
  await ws.draftWrite;
  assert.equal(ws.error, 'request_updated');
  ws.setReplyDraft('Local edit after conflict');
  await ws.draftWrite;
  assert.equal(ws.replyDraftChoices.length, 2, 'next edit branches against reloaded external baseline instead of wedging');
  await ws.close();

  const reopenedA = createInboxWorkspace();
  await reopenedA.open(f.client, row);
  assert.equal(reopenedA.draftReady, true);
  assert.equal(reopenedA.replyDraftChoices.length, 2);
  assert.equal(await reopenedA.chooseReplyDraft(reopenedA.replyDraftChoices[0]), true);
  assert.equal(reopenedA.replyDraft, 'External peer draft');

  // Case B: external conflict when reload read ALSO transiently fails (saved stays undefined) -> edit must not poison latest/unsaved, close+reopen recovers cleanly.
  reopenedA.onDisconnected();
  f.state.generation++;
  f.state.views.set(capturedKey, JSON.stringify({ text: 'Fresh after read failure' }));
  failRead = true;
  await reopenedA.reconnect();
  await reopenedA.draftWrite;
  assert.equal(reopenedA.error, 'request_updated');
  reopenedA.setReplyDraft('Attempt while baseline missing');
  await reopenedA.draftWrite;
  assert.equal(reopenedA.error, 'request_updated');
  await reopenedA.close();

  failRead = false;
  const reopenedB = createInboxWorkspace();
  await reopenedB.open(f.client, row);
  assert.equal(reopenedB.draftReady, true);
  assert.equal(reopenedB.error, '');
  assert.equal(reopenedB.replyDraft, 'Fresh after read failure');
  reopenedB.setReplyDraft('Recovered edit');
  await reopenedB.draftWrite;
  assert.equal(reopenedB.error, '');
  assert.equal(JSON.parse(f.state.views.get(capturedKey)).text, 'Recovered edit');
});

test('P2 list draft apply surfaces draft_save_failed after sheet dismissal unless scope or generation changed', async () => {
  const data = docInboxItem();
  const f = await inboxListFixture([data]);
  const writeGate = Promise.withResolvers();
  let failSave = true;
  const capture = f.client.captureView.bind(f.client);
  f.client.captureView = key => {
    const lease = capture(key);
    return {
      ...lease,
      compareAndWrite: async (expected, value) => {
        await writeGate.promise;
        if (failSave) throw new Error('disk_full');
        await lease.compareAndWrite(expected, value);
      }
    };
  };
  f.page.openDraftReplyFor(f.workspace.items[0]);
  await drainInboxTasks();
  const binding = f.draftBinding(), editor = binding.inbox || binding.workspace;
  const proposal = editor.savedReplyPreview(data.id);
  assert.equal(binding.onApplyDraft('Generated draft', proposal.changes, proposal), true);
  binding.onClose();
  writeGate.resolve();
  await editor.draftWrite;
  await drainInboxTasks();
  assert.equal(f.workspace.error, 'draft_save_failed');

  // Scope/generation change fences stale error propagation.
  f.workspace.error = '';
  const staleGate = Promise.withResolvers();
  f.client.captureView = key => {
    const lease = capture(key);
    return {
      ...lease,
      compareAndWrite: async () => {
        await staleGate.promise;
        throw new Error('disk_full');
      }
    };
  };
  f.page.openDraftReplyFor(f.workspace.items[0]);
  await drainInboxTasks();
  const binding2 = f.draftBinding(), editor2 = binding2.inbox || binding2.workspace;
  const proposal2 = editor2.savedReplyPreview(data.id);
  assert.equal(binding2.onApplyDraft('Second draft', proposal2.changes, proposal2), true);
  binding2.onClose();
  f.state.generation++;
  staleGate.resolve();
  await editor2.draftWrite;
  await drainInboxTasks();
  assert.equal(f.workspace.error, '');
});

test('P2 superseded loadDetail fences stale restoreDraft using owner detailRequest and detailEntry', async () => {
  const data = mailDetail('fence-1'), row = rowFor(data);
  const f = makeHarness({ rows: [data] });
  const firstRead = Promise.withResolvers();
  let reads = 0;
  const capture = f.client.captureView.bind(f.client);
  f.client.captureView = key => {
    const lease = capture(key);
    return {
      ...lease,
      read: async () => {
        reads++;
        if (reads === 1) {
          await firstRead.promise;
          throw new Error('stale_read_error');
        }
        return JSON.stringify({ text: 'Newer detail draft' });
      }
    };
  };
  const ws = createInboxWorkspace();
  const initial = ws.open(f.client, row);
  await waitFor(() => reads === 1);
  const refreshed = ws.refreshDetail();
  await refreshed;
  assert.equal(ws.draftReady, true);
  assert.equal(ws.replyDraft, 'Newer detail draft');
  assert.equal(ws.error, '');
  firstRead.resolve();
  await initial;
  assert.equal(ws.draftReady, true, 'superseded loadDetail must not clear newer draftReady');
  assert.equal(ws.replyDraft, 'Newer detail draft');
  assert.equal(ws.error, '', 'superseded loadDetail must not overwrite error with draft_restore_failed');
});

test('P1 non-edit request_updated during reconnect preserves queued user edits across close and reopen', async () => {
  const data = mailDetail('queued-edit-1'), row = rowFor(data);
  const f = makeHarness({ rows: [data] });
  const nonEditGate = Promise.withResolvers(), nonEditStarted = Promise.withResolvers();
  let capturedKey = '';
  let holdNextWrite = false;
  const capture = f.client.captureView.bind(f.client);
  f.client.captureView = key => {
    const lease = capture(key);
    capturedKey = lease.storageKey;
    return {
      ...lease,
      compareAndWrite: async (expected, value) => {
        if (holdNextWrite) {
          holdNextWrite = false;
          nonEditStarted.resolve();
          await nonEditGate.promise;
        }
        await lease.compareAndWrite(expected, value);
      }
    };
  };

  const ws = createInboxWorkspace();
  await ws.open(f.client, row);
  ws.setReplyDraft('Draft before disconnect');
  await ws.draftWrite;

  // Trigger reconnect non-edit persistDraft, suspend it, then queue a user edit while it waits.
  ws.onDisconnected();
  f.state.generation++;
  holdNextWrite = true;
  const reconnecting = ws.reconnect();
  await nonEditStarted.promise;

  // External peer writes while reconnect's non-edit write is suspended, AND user types a queued edit.
  f.state.views.set(capturedKey, JSON.stringify({ text: 'External peer draft' }));
  ws.setReplyDraft('User queued edit');

  // Release the non-edit write (which hits request_updated); the queued user edit must survive and branch.
  nonEditGate.resolve();
  await reconnecting;
  await ws.draftWrite;

  // Close and reopen: both the external draft and the user's queued edit must be preserved!
  await ws.close();
  const reopened = createInboxWorkspace();
  await reopened.open(f.client, row);
  assert.equal(reopened.draftReady, true);
  assert.equal(reopened.replyDraftChoices.length, 2, 'queued user edit must be preserved alongside external draft across close/reopen');
  const texts = reopened.replyDraftChoices.map(c => c.text).sort();
  assert.deepEqual(texts, ['External peer draft', 'User queued edit']);
});

test('P1 reconnect preserves resolved mailbox draft key instead of regressing to provisional ID-only key', async () => {
  const full = mailDetail('prov-1');
  const provisional = new ResourceRow('prov-1', 'Linked item', 'inbox');
  provisional.manager = 'work';
  provisional.raw = JSON.stringify({ id: 'prov-1' });
  let failFirstDetail = true;
  const f = makeHarness({ rows: [], details: { 'prov-1': full }, handle: async call => {
    if (pathOnly(call.path) === '/api/v1/inbox/prov-1' && failFirstDetail) {
      failFirstDetail = false;
      throw new HttpFailure(503, 'offline');
    }
  } });

  const ws = createInboxWorkspace();
  await ws.open(f.client, provisional);
  assert.equal(ws.draftReady, false, 'provisional ID-only row must not open editor before detail resolves');

  // Reconnect resolves the full mailbox item and restores the resolved mailbox draft key.
  ws.onDisconnected();
  f.state.generation++;
  await ws.reconnect();
  assert.equal(ws.draftReady, true);

  // Subsequent edits must persist under the resolved mailbox key, never silently skipped.
  ws.setReplyDraft('Persisted after reconnect');
  await ws.draftWrite;
  await ws.close();

  const reopened = createInboxWorkspace();
  await reopened.open(f.client, rowFor(full));
  assert.equal(reopened.replyDraft, 'Persisted after reconnect');
});

test('P1 selecting a foreign-manager row by ID never captures a local-manager row with the same ID', async () => {
  const foreign = item('dup-1', { manager: 'other', version: 'v-foreign', title: 'Foreign item' });
  const local = item('dup-1', { manager: 'work', version: 'v-local', title: 'Local item' });
  const f = await inboxListFixture([foreign, local]);
  const [foreignRow, localRow] = f.page.visibleInboxRows();
  assert.equal(foreignRow.manager, 'other');
  assert.equal(localRow.manager, 'work');

  // Clicking the foreign-manager row in selection mode must NOT capture the local-manager row.
  f.workspace.selecting = true;
  f.page.toggleInboxSelectionWithShift(foreignRow);
  assert.deepEqual(f.workspace.selectedIds, []);
  assert.equal(f.workspace.hasRowPick(foreignRow), false);
  assert.equal(f.workspace.hasRowPick(localRow), false);

  // Clicking the local-manager row captures ONLY the local row, and foreign row still reports unselected.
  f.page.toggleInboxSelectionWithShift(localRow);
  assert.deepEqual(f.workspace.selectedIds, ['dup-1']);
  assert.deepEqual(f.workspace.selectedItemTargets().map(t => [t.id, t.version]), [['dup-1', 'v-local']]);
  assert.equal(f.workspace.hasRowPick(localRow), true);
  assert.equal(f.workspace.hasRowPick(foreignRow), false);

  // Clicking the foreign-manager row again must not deselect the local row either.
  f.page.toggleInboxSelectionWithShift(foreignRow);
  assert.equal(f.workspace.hasRowPick(localRow), true);
  assert.deepEqual(f.workspace.selectedIds, ['dup-1']);
});

test('P2 superseded detail read neither seeds shared draft baseline nor leaves spurious draft_restore_failed', async () => {
  const data = mailDetail('superseded-seed'), row = rowFor(data);
  const f = makeHarness({ rows: [data] });
  const read1 = Promise.withResolvers(), read2 = Promise.withResolvers();
  let reads = 0;
  const capture = f.client.captureView.bind(f.client);
  f.client.captureView = key => {
    const lease = capture(key);
    return {
      ...lease,
      read: async () => {
        reads++;
        if (reads === 1) return read1.promise;
        return read2.promise;
      }
    };
  };

  const ws = createInboxWorkspace();
  const firstOpen = ws.open(f.client, row);
  await waitFor(() => reads === 1);
  const secondRefresh = ws.refreshDetail();
  await waitFor(() => reads === 2);

  // Superseded read 1 resolves FIRST with stale text while read 2 is still in flight.
  read1.resolve(JSON.stringify({ text: 'Stale baseline from read 1' }));
  await firstOpen;
  assert.equal(ws.error, '', 'superseded openRow must not stamp draft_restore_failed while newer loadDetail is running');

  // Newer read 2 resolves with fresh text; shared baseline must take read 2, not stale read 1.
  read2.resolve(JSON.stringify({ text: 'Fresh baseline from read 2' }));
  await secondRefresh;
  assert.equal(ws.draftReady, true);
  assert.equal(ws.replyDraft, 'Fresh baseline from read 2');
  assert.equal(ws.error, '');
});

test('P2 accountless messaging source without accounts capability still restores draft and enables editor', async () => {
  const convItem = {
    id: 'sig-1', source: 'signal', kind: 'dm', title: 'Signal DM', manager: 'work',
    conversation: { source: 'signal', id: 'conv-sig-1' }
  };
  const f = makeHarness({
    rows: [convItem],
    features: ['messaging'],
    handle: async call => {
      const path = pathOnly(call.path);
      if (path === '/api/v1/messaging') {
        return { sources: [{ id: 'signal', name: 'Signal', capabilities: ['messages', 'reply'] }] };
      }
      if (path === '/api/v1/messaging/signal/status') return { connected: true, name: 'Signal' };
      if (path === '/api/v1/messaging/signal/me') return { id: 'me-1', name: 'Tony' };
      if (path === '/api/v1/messaging/signal/conversations/conv-sig-1/messages') return { messages: [] };
    }
  });

  const ws = createInboxWorkspace();
  await ws.open(f.client, rowFor(convItem));
  assert.equal(ws.error, '');
  assert.equal(ws.draftReady, true, 'accountless messaging source must restore draft and enable editor');
  ws.setReplyDraft('Draft on accountless source');
  await ws.draftWrite;
  await ws.close();

  const reopened = createInboxWorkspace();
  await reopened.open(f.client, rowFor(convItem));
  assert.equal(reopened.draftReady, true);
  assert.equal(reopened.replyDraft, 'Draft on accountless source');
});

test('P2 Clear Tier submits only the rendered tier snapshot and excludes unseen pushed items or revisions', async () => {
  const initialRows = [item('seen-1', { version: 'v1' })];
  const f = await inboxListFixture(initialRows);

  // Simulate a Hub push updating live workspace.items BEFORE the render pass (syncItemRows) runs.
  f.workspace.items = [
    rowFor(item('seen-1', { version: 'v2-unseen' })),
    rowFor(item('unseen-2', { version: 'v1-unseen' }))
  ];

  // Clear Tier invoked before syncItemRows must submit strictly the rendered snapshot (seen-1@v1).
  await f.page.clearTierInView();
  const posted = capturedInboxBulkCalls(f);
  assert.equal(posted.length, 1);
  assert.deepEqual(posted[0].body, {
    action: 'done',
    items: [{ id: 'seen-1', version: 'v1' }]
  });
});

test('P1 failed rebase of a queued edit never lets the next edit overwrite the external draft, even across close/reopen', async () => {
  const data = mailDetail('rebase-fail-1'), row = rowFor(data);
  const f = makeHarness({ rows: [data] });
  const nonEditGate = Promise.withResolvers(), nonEditStarted = Promise.withResolvers();
  let capturedKey = '';
  let holdNonEdit = false;
  let failNextRebaseWrite = false;
  const capture = f.client.captureView.bind(f.client);
  f.client.captureView = key => {
    const lease = capture(key);
    capturedKey = lease.storageKey;
    return {
      ...lease,
      compareAndWrite: async (expected, value) => {
        if (holdNonEdit) {
          holdNonEdit = false;
          nonEditStarted.resolve();
          await nonEditGate.promise;
        }
        if (failNextRebaseWrite && value.includes('"reply_variants"')) {
          failNextRebaseWrite = false;
          throw new Error('disk_full');
        }
        await lease.compareAndWrite(expected, value);
      }
    };
  };

  const ws = createInboxWorkspace();
  await ws.open(f.client, row);
  ws.setReplyDraft('Before reconnect');
  await ws.draftWrite;

  // Trigger reconnect non-edit write, suspend it, write external draft, queue edit 1 whose rebase write fails once.
  ws.onDisconnected();
  f.state.generation++;
  holdNonEdit = true;
  failNextRebaseWrite = true;
  const reconnecting = ws.reconnect();
  await nonEditStarted.promise;
  f.state.views.set(capturedKey, JSON.stringify({ text: 'External peer draft' }));
  ws.setReplyDraft('Queued edit 1');
  nonEditGate.resolve();
  await reconnecting;
  await ws.draftWrite;
  assert.equal(ws.error, 'draft_save_failed');
  assert.equal(ws.replyDraftChoices.length, 2, 'failed rebase must surface conflict choices rather than leaving unbranched latest');

  // Close and reopen after failed rebase: external draft MUST still be visible as a choice, and next edit must NOT overwrite it.
  await ws.close();
  const reopened = createInboxWorkspace();
  await reopened.open(f.client, row);
  assert.equal(reopened.replyDraftChoices.length, 2);
  assert.equal(reopened.replyDraftChoices[0].text, 'External peer draft');

  // Next edit in the reopened window must branch alongside External peer draft, NEVER overwrite it.
  reopened.setReplyDraft('Next edit after reopen');
  await reopened.draftWrite;
  const stored = JSON.parse(f.state.views.get(capturedKey));
  assert.equal(stored.text, 'External peer draft', 'external draft must remain preserved on disk');
  assert.ok(reopened.replyDraftChoices.some(c => c.text === 'External peer draft'));
  assert.ok(reopened.replyDraftChoices.some(c => c.text === 'Next edit after reopen'));
  assert.equal(reopened.replyDraftChoices.length, 3);
});

test('P1 ACK arriving before pending edit finishes clears both storage and in-memory draft to prevent duplicate send', async () => {
  const data = mailDetail('ack-race-1'), row = rowFor(data);
  const f = makeHarness({ rows: [data], handle: async call => {
    if (pathOnly(call.path).endsWith('/reply')) return { item: data };
  } });
  const editGate = Promise.withResolvers(), editStarted = Promise.withResolvers();
  let capturedKey = '';
  const capture = f.client.captureView.bind(f.client);
  f.client.captureView = key => {
    const lease = capture(key);
    capturedKey = lease.storageKey;
    return {
      ...lease,
      compareAndWrite: async (expected, value) => {
        if (JSON.parse(value).text === 'Submit once') {
          editStarted.resolve();
          await editGate.promise;
        }
        await lease.compareAndWrite(expected, value);
      }
    };
  };

  const ws = createInboxWorkspace();
  await ws.open(f.client, row);
  ws.setReplyDraft('Submit once');
  await editStarted.promise;

  // Send completes (200 OK) while the initial edit write is still suspended.
  const sending = ws.replyInbox('Submit once', ws.replyConfirmationSnapshot('Submit once'));
  await waitFor(() => f.calls.some(call => pathOnly(call.path).endsWith('/reply')));
  editGate.resolve();
  assert.equal(await sending, true);
  await ws.draftWrite;

  // Both durable storage and live in-memory editor must be cleared (never retaining 'Submit once').
  assert.equal(JSON.parse(f.state.views.get(capturedKey)).text, '');
  assert.equal(ws.replyDraft, '', 'in-memory draft must be cleared after ACK so duplicate submission cannot occur');
});

test('P1 reconnecting after a default-account change preserves account B restored draft instead of overwriting with account A text', async () => {
  let defaultAccount = 'acct-a';
  const convItem = {
    id: 'chat-default-switch', source: 'lark', kind: 'dm', title: 'Account-deferred chat', manager: 'work',
    conversation: { source: 'lark', id: 'oc_default_switch' }
  };
  const f = makeHarness({
    rows: [convItem],
    features: ['messaging'],
    handle: async call => {
      const path = pathOnly(call.path);
      if (path === '/api/v1/messaging') {
        return { sources: [{ id: 'lark', name: 'Feishu', capabilities: ['accounts', 'messages', 'reply'] }] };
      }
      if (path === '/api/v1/messaging/lark/accounts') {
        return {
          default: defaultAccount,
          accounts: [
            { id: 'acct-a', name: 'Account A' },
            { id: 'acct-b', name: 'Account B' }
          ]
        };
      }
      if (path === '/api/v1/messaging/lark/status') return { connected: true, name: defaultAccount };
      if (path === '/api/v1/messaging/lark/me') return { id: 'me', account: queryValue(call.path, 'account') || defaultAccount };
      if (path.endsWith('/messages')) return { messages: [], account: queryValue(call.path, 'account') || defaultAccount };
    }
  });

  // Pre-seed Account B's saved draft before connecting.
  const row = rowFor(convItem);
  const wsSeed = createInboxWorkspace();
  defaultAccount = 'acct-b';
  await wsSeed.open(f.client, row);
  assert.equal(wsSeed.currentAccount, 'acct-b');
  wsSeed.setReplyDraft('Account B saved draft');
  await wsSeed.draftWrite;
  await wsSeed.close();

  // Open on Account A and edit Account A's draft.
  defaultAccount = 'acct-a';
  const ws = createInboxWorkspace();
  await ws.open(f.client, row);
  assert.equal(ws.currentAccount, 'acct-a');
  ws.setReplyDraft('Account A draft');
  await ws.draftWrite;

  // Disconnect, Hub changes default account A -> B, then reconnect.
  ws.onDisconnected();
  f.state.generation++;
  defaultAccount = 'acct-b';
  await ws.reconnect();
  await ws.draftWrite;

  assert.equal(ws.currentAccount, 'acct-b');
  assert.equal(ws.replyDraft, 'Account B saved draft', 'account B restored draft must not be overwritten with account A text');

  // Verify both Account B and Account A drafts remain intact on disk.
  await ws.close();
  const checkB = createInboxWorkspace();
  await checkB.open(f.client, row);
  assert.equal(checkB.replyDraft, 'Account B saved draft');
  await checkB.close();

  defaultAccount = 'acct-a';
  const checkA = createInboxWorkspace();
  await checkA.open(f.client, row);
  assert.equal(checkA.replyDraft, 'Account A draft');
});

test('P2 superseded initial restore cannot seed a stale baseline before the newer detail network response arrives', async () => {
  const data = mailDetail('early-fence-1'), row = rowFor(data);
  const detailGate = Promise.withResolvers(), detailStarted = Promise.withResolvers();
  let detailCalls = 0;
  const f = makeHarness({ rows: [data], handle: async call => {
    if (pathOnly(call.path) === '/api/v1/inbox/early-fence-1') {
      detailCalls++;
      if (detailCalls === 1) {
        detailStarted.resolve();
        await detailGate.promise;
      }
      return { item: data };
    }
  } });

  const read1 = Promise.withResolvers(), read2 = Promise.withResolvers();
  let reads = 0;
  const capture = f.client.captureView.bind(f.client);
  f.client.captureView = key => {
    const lease = capture(key);
    return {
      ...lease,
      read: async () => {
        reads++;
        if (reads === 1) return read1.promise;
        return read2.promise;
      }
    };
  };

  const ws = createInboxWorkspace();
  const firstOpen = ws.open(f.client, row);
  await waitFor(() => reads === 1);

  // Start a newer detail load while read 1 is STILL in flight; hold the newer detail GET on detailGate.
  const secondRefresh = ws.refreshDetail();
  await detailStarted.promise;

  // Read 1 resolves BEFORE the newer detail response arrives: it must already be fenced out!
  read1.resolve(JSON.stringify({ text: 'Stale baseline before detail response' }));
  await firstOpen;
  assert.equal(ws.error, '');

  // Now let the newer detail response arrive and complete read 2.
  detailGate.resolve();
  await waitFor(() => reads === 2);
  read2.resolve(JSON.stringify({ text: 'Fresh baseline after detail response' }));
  await secondRefresh;

  assert.equal(ws.draftReady, true);
  assert.equal(ws.replyDraft, 'Fresh baseline after detail response');
  assert.equal(ws.error, '');
});

test('P1 second editor opened while ACK waits behind a pending edit clears submitted text and cannot duplicate-send', async () => {
  const data = mailDetail('ack-second-editor-1'), row = rowFor(data);
  let replyCalls = 0;
  const f = makeHarness({ rows: [data], handle: async call => {
    if (pathOnly(call.path).endsWith('/reply')) {
      replyCalls++;
      return { item: data };
    }
  } });
  const editGate = Promise.withResolvers(), editStarted = Promise.withResolvers();
  let capturedKey = '';
  const capture = f.client.captureView.bind(f.client);
  f.client.captureView = key => {
    const lease = capture(key);
    capturedKey = lease.storageKey;
    return {
      ...lease,
      compareAndWrite: async (expected, value) => {
        if (JSON.parse(value).text === 'Submit once') {
          editStarted.resolve();
          await editGate.promise;
        }
        await lease.compareAndWrite(expected, value);
      }
    };
  };

  // Editor 1 types 'Submit once' (W1 suspended) and sends; POST returns 200 OK while W1 is still suspended.
  const ws1 = createInboxWorkspace();
  await ws1.open(f.client, row);
  ws1.setReplyDraft('Submit once');
  await editStarted.promise;
  const sending = ws1.replyInbox('Submit once', ws1.replyConfirmationSnapshot('Submit once'));
  await waitFor(() => replyCalls === 1);
  // Let finishReplyDelivery enqueue ACK clear W2 behind W1.
  await new Promise(resolve => setImmediate(resolve));

  // Editor 2 opens on the SAME shared InboxDraftStore while ACK clear W2 is waiting behind W1!
  const ws2 = createInboxWorkspace();
  await ws2.open(f.client, row);
  const staleConfirmation = ws2.replyConfirmationSnapshot(ws2.replyDraft);

  // Release W1 so both W1 and ACK clear W2 settle.
  editGate.resolve();
  assert.equal(await sending, true);
  await ws1.draftWrite;
  await ws2.draftWrite;
  await drainInboxTasks();

  assert.equal(JSON.parse(f.state.views.get(capturedKey)).text, '');
  assert.equal(ws1.replyDraft, '');
  assert.equal(ws2.replyDraft, '', 'second editor opened while ACK waited must clear submitted text');
  assert.equal(await ws2.replyInbox('Submit once', staleConfirmation), false);
  assert.equal(replyCalls, 1, 'second editor must never duplicate-submit an already acknowledged reply');
});

test('P1 foreign-manager Same Matter, Draft Reply, Policy, and Folder actions never target the local manager', async () => {
  const foreign = item('same-id', { manager: 'other', version: 'v1', title: 'Foreign colliding item' });
  const local = item('same-id', { manager: 'work', version: 'v1', title: 'Local colliding item' });
  const parentItem = item('parent-1', { manager: 'work', version: 'v1', title: 'Local parent' });
  const parentUpdatedLocal = { ...local, title: 'Local updated via parent' };
  const folderUpdatedLocal = { ...local, title: 'Local updated via folder', folder: 'Work' };
  const f = await inboxListFixture([foreign, local, parentItem], async call => {
    const path = pathOnly(call.path);
    if (path.startsWith('/api/v1/inbox/tree/')) return { node: { kind: 'inbox', id: 'same-id', title: 'Local colliding item' }, ancestors: [], children: [] };
    if (path.endsWith('/parent')) return { item: parentUpdatedLocal };
    if (path.endsWith('/folder')) return { item: folderUpdatedLocal };
    if (path.endsWith('/folders')) return { enabled: true, rules: '', folders: [] };
  });
  const [foreignRow, localRow] = f.page.visibleInboxRows();
  assert.equal(foreignRow.manager, 'other');
  assert.equal(localRow.manager, 'work');
  const callsBefore = f.calls.length;

  // Same Matter on foreign row (with row AND with raw item data alone) must fail closed with zero network calls.
  f.page.openSameMatterFor(foreignRow.data(), foreignRow);
  assert.equal(Boolean(f.page.sameMatterOpen), false);
  assert.equal(f.workspace.error, 'request_updated');
  f.workspace.error = '';
  f.page.openSameMatterFor(foreignRow.data());
  assert.equal(Boolean(f.page.sameMatterOpen), false);
  assert.equal(f.workspace.error, 'request_updated');

  assert.equal(await f.workspace.loadTree('inbox', 'same-id', foreignRow), null);
  assert.equal((await f.workspace.setParent('same-id', { kind: 'inbox', id: 'parent-1' }, foreignRow)).ok, false);
  assert.equal((await f.workspace.setParent('same-id', { kind: 'inbox', id: 'parent-1' }, undefined, foreignRow.data())).ok, false);

  // Draft reply, policy creation, mute, and folder move on foreign row also make zero network calls.
  f.page.openDraftReplyFor(foreignRow);
  assert.equal(Boolean(f.page.draftReplyOpen), false);
  assert.equal(await f.workspace.createPolicy('same-id', 'sender', 'fyi', 'never', foreignRow.data()), null);
  assert.equal(await f.workspace.muteItem('same-id', 'sender', foreignRow.data()), null);
  assert.equal(await f.workspace.moveItemToFolder('same-id', 'move', 'Work', foreignRow), false);
  // Even if detail omits manager while selected row is foreign, setParent/createPolicy/muteItem fail closed.
  f.workspace.selected = foreignRow;
  f.workspace.detail = { id: 'same-id', title: 'Detail without manager' };
  assert.equal((await f.workspace.setParent('same-id', { kind: 'inbox', id: 'parent-1' }, undefined, f.workspace.detail)).ok, false);
  assert.equal(await f.workspace.createPolicy('same-id', 'sender', 'fyi', 'never', f.workspace.detail), null);
  assert.equal(await f.workspace.muteItem('same-id', 'sender', f.workspace.detail), null);
  assert.equal(f.calls.length, callsBefore, 'foreign-manager row actions must never dispatch network requests to local manager');

  // Local row with the same ID still succeeds cleanly AND targets manager=work (NEVER ?manager=other),
  // even while the foreign row remains selected — and local receipts MUST NOT overwrite foreign selected/detail/item!
  f.workspace.error = '';
  const localCallsStart = f.calls.length;
  const tree = await f.workspace.loadTree('inbox', 'same-id', localRow);
  assert.equal(tree?.node.id, 'same-id');
  const linked = await f.workspace.setParent('same-id', { kind: 'inbox', id: 'parent-1' }, localRow);
  assert.equal(linked.ok, true);
  assert.equal(f.workspace.selected.manager, 'other');
  assert.equal(f.workspace.selected.title, 'Foreign colliding item', 'local setParent receipt must not overwrite foreign selected row');
  assert.equal(f.workspace.detail.title, 'Detail without manager', 'local setParent receipt must not overwrite foreign detail');
  assert.equal(await f.workspace.moveItemToFolder('same-id', 'move', 'Work', localRow), true);
  assert.equal(f.workspace.selected.manager, 'other');
  assert.equal(f.workspace.selected.title, 'Foreign colliding item', 'local folder receipt must not overwrite foreign selected row');
  assert.equal(f.workspace.detail.title, 'Detail without manager', 'local folder receipt must not overwrite foreign detail');
  const updatedForeignItem = f.workspace.items.find(r => r.id === 'same-id' && r.manager === 'other');
  const updatedLocalItem = f.workspace.items.find(r => r.id === 'same-id' && r.manager === 'work');
  assert.equal(updatedForeignItem?.title, 'Foreign colliding item', 'foreign item in list must stay untouched');
  assert.equal(updatedLocalItem?.title, 'Local updated via folder', 'local item in list must receive local receipt update');
  const localCalls = f.calls.slice(localCallsStart);
  assert.ok(localCalls.some(c => c.path.includes('/api/v1/inbox/tree/inbox/same-id') && c.path.includes('manager=work')));
  assert.ok(localCalls.some(c => c.method === 'PUT' && c.path.includes('/api/v1/inbox/same-id/parent') && c.path.includes('manager=work')));
  assert.ok(localCalls.some(c => c.method === 'PUT' && c.path.includes('/api/v1/inbox/same-id/folder') && c.path.includes('manager=work')));
  assert.equal(localCalls.some(c => c.path.includes('manager=other')), false, 'local row actions must never inherit foreign selected manager');
});

test('P1 moveFolder sheet closes on profile/manager switch and fences stale submission against colliding IDs', async () => {
  const localA = item('same-id', { manager: 'work', version: 'v1', title: 'Work item', folder: 'Inbox' });
  const f = await inboxListFixture([localA], async call => {
    const path = pathOnly(call.path);
    if (path.endsWith('/folder')) return { item: localA };
    if (path.endsWith('/folders')) return { enabled: true, rules: '', folders: [] };
  });
  const [rowA] = f.page.visibleInboxRows();
  assert.equal(rowA.manager, 'work');

  // Case 1: manager switches BEFORE profileChanged() runs — stale submit/unfile/auto must fail closed with zero mutations.
  f.page.openMoveFolderFor(rowA.id, rowA.data(), rowA);
  assert.equal(f.page.moveFolderOpen, true);
  f.page.moveFolderDraft = 'Finance';
  const callsBeforeSwitch = f.calls.length;
  f.state.manager = 'personal';
  f.client.profile = { ...f.client.profile, manager: 'personal' };
  await f.page.submitMoveFolder();
  assert.equal(f.page.moveFolderOpen, false, 'stale submitMoveFolder must close sheet on manager change');
  assert.equal(f.workspace.error, 'request_updated');
  assert.equal(f.calls.length, callsBeforeSwitch, 'stale submitMoveFolder must not mutate colliding ID under new manager');

  // Reopen under personal, then switch manager again and test submitUnfileFolder + submitAutoClassifyFolder.
  const rowB = item('same-id', { manager: 'personal', version: 'v1', title: 'Personal item' });
  rowA.manager = 'personal';
  f.page.openMoveFolderFor(rowB.id, rowB, rowA);
  assert.equal(f.page.moveFolderOpen, true);
  f.state.manager = 'third';
  f.client.profile = { ...f.client.profile, manager: 'third' };
  await f.page.submitUnfileFolder();
  assert.equal(f.page.moveFolderOpen, false);
  assert.equal(f.calls.length, callsBeforeSwitch, 'stale submitUnfileFolder must not dispatch after manager switch');

  rowA.manager = 'third';
  f.page.openMoveFolderFor(rowB.id, { ...rowB, manager: 'third' }, rowA);
  assert.equal(f.page.moveFolderOpen, true);
  f.state.manager = 'fourth';
  f.client.profile = { ...f.client.profile, manager: 'fourth' };
  await f.page.submitAutoClassifyFolder();
  assert.equal(f.page.moveFolderOpen, false);
  assert.equal(f.calls.length, callsBeforeSwitch, 'stale submitAutoClassifyFolder must not dispatch after manager switch');

  // Case 2: profileChanged() itself immediately closes moveFolderOpen and clears captured row/fence.
  rowA.manager = 'fourth';
  f.page.openMoveFolderFor(rowB.id, { ...rowB, manager: 'fourth' }, rowA);
  assert.equal(f.page.moveFolderOpen, true);
  f.state.manager = 'fifth';
  f.client.profile = { ...f.client.profile, manager: 'fifth' };
  f.page.profileChanged();
  assert.equal(f.page.moveFolderOpen, false, 'profileChanged must immediately close moveFolder sheet');
  await drainInboxTasks();
  assert.equal(f.calls.some(c => c.method === 'PUT' && c.path.includes('/folder')), false, 'zero folder mutations may hit new manager');

  // Positive control: opening and submitting under the active manager succeeds and targets manager=fifth.
  rowA.manager = 'fifth';
  f.page.openMoveFolderFor(rowB.id, { ...rowB, manager: 'fifth' }, rowA);
  f.page.moveFolderDraft = 'Finance';
  await f.page.submitMoveFolder();
  assert.equal(f.page.moveFolderOpen, false);
  assert.ok(f.calls.some(c => c.method === 'PUT' && c.path.includes('/api/v1/inbox/same-id/folder') && c.path.includes('manager=fifth')));
});
