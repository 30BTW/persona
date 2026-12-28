import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { randomUUID } from 'node:crypto';
import {
  INBOX_BULK_RETRY_BATCH_SIZE,
  INBOX_BULK_RETRY_CONFIRM_THRESHOLD,
  buildInboxRetryBatches,
  formatInboxRetryToast,
  inboxRetryRequestManagerHeaders,
  isInboxItemRetryable,
  needsInboxRetryConfirm,
  selectInboxRetryTargets,
  summarizeInboxBulkRetry
} from '../entry/src/main/ets/core/InboxBulkRetry.ts';

globalThis.__bulkRetryUUID = randomUUID;
registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'bulk-retry:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport' || specifier.endsWith('/platform/HubTransport'))
      return { url: 'bulk-retry:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore' || specifier.endsWith('/platform/LocalStore'))
      return { url: 'bulk-retry:local', shortCircuit: true };
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/InboxWorkspace.ets'))
      return { url: 'bulk-retry:client', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('../core/'))
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.'))
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'bulk-retry:arkts')
      return { format: 'module', source: 'export const util = { generateRandomUUID: globalThis.__bulkRetryUUID };', shortCircuit: true };
    if (url === 'bulk-retry:client')
      return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url === 'bulk-retry:local')
      return { format: 'module', source: 'export class LocalStore {}', shortCircuit: true };
    if (url === 'bulk-retry:transport') {
      return {
        format: 'module',
        source: `
          export class EndpointConfig {}
          export class HttpFailure extends Error {
            constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '',
              requestId = '', todoId = '', todoTitle = '', todoUrl = '', rawBody = '') {
              super(code);
              this.status = status; this.code = code; this.resultUnknown = resultUnknown;
              this.resultPending = resultPending; this.userMessage = userMessage;
              this.requestId = requestId; this.todoId = todoId; this.todoTitle = todoTitle;
              this.todoUrl = todoUrl; this.rawBody = rawBody;
            }
          }
          export class HubTransport {
            async request(...args) { return globalThis.__bulkRetryRequest(...args); }
            async requestBytes(...args) { return globalThis.__bulkRetryRequestBytes(...args); }
          }
        `,
        shortCircuit: true
      };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { InboxWorkspace } = await import('../entry/src/main/ets/models/InboxWorkspace.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure } = await import('bulk-retry:transport');
const { createInboxListPage } = await import('./support/inbox-list-page.mjs');

const drainTasks = () => new Promise(resolve => setImmediate(resolve));

function makeInboxItem(id, extra = {}) {
  return {
    id,
    title: 'Item ' + id,
    source: 'mail',
    tier: 'action',
    version: 'v-' + id,
    updated_at: '2026-12-28T10:00:00Z',
    ...extra
  };
}

function makeFailedItem(id, extra = {}) {
  return makeInboxItem(id, {
    now: 'failed',
    handling: { state: 'failed', reason: 'timeout' },
    ...extra
  });
}

function makeWorkspaceHarness({ rows = [], manager = 'work', demo = false, handle = async () => undefined } = {}) {
  const calls = [];
  const state = {
    rows: rows.slice(),
    manager,
    profileId: 'hub-1',
    generation: 1,
    views: new Map(),
    connected: true,
    demo
  };
  const repo = {
    async call(path, method = 'GET', body = {}, op = '', admit, _ack, _check, _empty, _bytes, extraHeaders) {
      if (admit && !admit()) throw new HttpFailure(0, 'request_updated', false);
      const entry = { path, method, body, op, extraHeaders };
      calls.push(entry);
      const custom = await handle(entry, state);
      if (custom !== undefined) return custom;
      if (path.startsWith('/api/v1/inbox') && method === 'GET') {
        return { items: state.rows, as_of: '2026-12-28T12:00:00Z' };
      }
      if (path.startsWith('/api/v1/inbox/bulk') && method === 'POST') {
        const ids = Array.isArray(body.ids) ? body.ids : [];
        return {
          action: body.action || 'retry',
          changed: ids.map(id => makeInboxItem(id, { manager: extractManager(path) || state.manager, handling: { state: 'looking' } })),
          ids,
          unchanged: [],
          skipped: [],
          failed: []
        };
      }
      return {};
    }
  };
  const client = {
    get connected() { return state.connected; },
    set connected(v) { state.connected = v; },
    get demo() { return state.demo; },
    set demo(v) { state.demo = v; },
    features: ['inbox_folders'],
    profile: { id: state.profileId, manager },
    scope() { return 'hub:' + this.profile.id + ':' + this.profile.manager; },
    connectionGeneration() { return state.generation; },
    repo() {
      if (!this.connected) throw new Error('offline');
      return repo;
    },
    captureView(key) {
      const scope = this.scope(), storageKey = scope + ':' + key;
      return {
        storageOwner: state.views,
        storageKey,
        epoch: 1,
        valid: () => scope === this.scope(),
        read: async () => state.views.get(storageKey) || '',
        write: async v => { state.views.set(storageKey, v); },
        compareAndWrite: async (expected, value) => {
          if ((state.views.get(storageKey) || '') !== expected) throw new Error('request_updated');
          state.views.set(storageKey, value);
        }
      };
    },
    async loadView(key) { return state.views.get(this.scope() + ':' + key) || ''; },
    async saveView(key, value) { state.views.set(this.scope() + ':' + key, value); }
  };
  return { state, repo, client, calls };
}

function extractManager(path) {
  const q = path.indexOf('?');
  if (q < 0) return '';
  const params = new URLSearchParams(path.slice(q + 1));
  return params.get('manager') || '';
}

// ---------------------------------------------------------------------------
// 1. Pure InboxBulkRetry domain tests
// ---------------------------------------------------------------------------

test('isInboxItemRetryable matches Go bulkretry.eligible and Apple InboxBulk.isRetryable', () => {
  assert.equal(isInboxItemRetryable(null), false);
  assert.equal(isInboxItemRetryable({}), false);
  assert.equal(isInboxItemRetryable({ handling: { state: 'failed' } }), true);
  assert.equal(isInboxItemRetryable({ now: 'failed' }), true);
  assert.equal(isInboxItemRetryable({ agent: { state: 'failed' } }), true);

  // Present handling object takes precedence over legacy top-level now/agent fields.
  assert.equal(isInboxItemRetryable({ handling: { state: 'done' }, now: 'failed', agent: { state: 'failed' } }), false);
  assert.equal(isInboxItemRetryable({ handling: { state: 'looking' }, now: 'failed' }), false);
  assert.equal(isInboxItemRetryable({ handling: { state: 'agent' }, now: 'failed' }), false);

  // Exclusions: done, suggestion, externally_routed, working/running/queued/wake.
  assert.equal(isInboxItemRetryable({ handling: { state: 'failed' }, done_at: '2026-12-28T00:00:00Z' }), false);
  assert.equal(isInboxItemRetryable({ handling: { state: 'failed' }, done: true }), false);
  assert.equal(isInboxItemRetryable({ handling: { state: 'failed' }, suggestion: { text: 'Draft' } }), false);
  assert.equal(isInboxItemRetryable({ handling: { state: 'failed' }, externally_routed: true }), false);
  assert.equal(isInboxItemRetryable({ handling: { state: 'failed' }, agent: { wake: true } }), false);
  assert.equal(isInboxItemRetryable({ handling: { state: 'failed' }, agent: { state: 'running' } }), false);
  assert.equal(isInboxItemRetryable({ handling: { state: 'failed' }, agent: { state: 'queued' } }), false);
});

test('selectInboxRetryTargets scopes strictly to selection when non-empty, else visible, with composite dedupe', () => {
  const vis = [
    { key: 'work:a', id: 'a', manager: 'work', data: makeFailedItem('a') },
    { key: 'other:a', id: 'a', manager: 'other', data: makeFailedItem('a') },
    { key: 'work:b', id: 'b', manager: 'work', data: makeInboxItem('b') },
    { key: 'work:a', id: 'a', manager: 'work', data: makeFailedItem('a') }
  ];
  const sel = [
    { key: 'work:b', id: 'b', manager: 'work', data: makeInboxItem('b') }
  ];

  // No selection -> eligible visible rows, keeping colliding ID across distinct managers.
  assert.deepEqual(
    selectInboxRetryTargets(vis, [], false).map(r => r.key),
    ['work:a', 'other:a']
  );

  // Selection has only a non-retryable item -> returns empty (never leaks unselected visible failures).
  assert.deepEqual(selectInboxRetryTargets(vis, sel, true), []);

  // Selection includes one retryable item -> returns only that item.
  const selWithFailed = sel.concat([{ key: 'other:a', id: 'a', manager: 'other', data: makeFailedItem('a') }]);
  assert.deepEqual(selectInboxRetryTargets(vis, selWithFailed, true).map(r => r.key), ['other:a']);
});

test('buildInboxRetryBatches groups strictly by manager, chunks at <= 1000, and never mixes managers', () => {
  assert.equal(INBOX_BULK_RETRY_BATCH_SIZE, 1000);
  assert.equal(INBOX_BULK_RETRY_CONFIRM_THRESHOLD, 10);
  assert.equal(needsInboxRetryConfirm(9), false);
  assert.equal(needsInboxRetryConfirm(10), true);

  const rows = [];
  for (let i = 0; i < 2505; i++) {
    rows.push({ key: 'work:' + i, id: 'w' + i, manager: 'work', data: makeFailedItem('w' + i) });
  }
  // Interleave another manager and duplicate IDs.
  for (let i = 0; i < 1001; i++) {
    rows.push({ key: 'personal:' + i, id: 'p' + i, manager: 'personal', data: makeFailedItem('p' + i) });
  }
  rows.push({ key: 'work:dup', id: 'w0', manager: 'work', data: makeFailedItem('w0') });
  rows.push({ key: 'fallback:1', id: 'f1', manager: '', data: makeFailedItem('f1') });

  const batches = buildInboxRetryBatches(rows, 'default-mgr');
  assert.deepEqual(
    batches.map(b => [b.manager, b.ids.length]),
    [
      ['work', 1000],
      ['work', 1000],
      ['work', 505],
      ['personal', 1000],
      ['personal', 1],
      ['default-mgr', 1]
    ]
  );
  // Every single batch must respect <= 1000 and single-manager purity.
  for (const batch of batches) {
    assert.ok(batch.ids.length >= 1 && batch.ids.length <= 1000);
    if (batch.manager === 'work') assert.ok(batch.ids.every(id => id.startsWith('w')));
    if (batch.manager === 'personal') assert.ok(batch.ids.every(id => id.startsWith('p')));
    if (batch.manager === 'default-mgr') assert.deepEqual(batch.ids, ['f1']);
  }
});

test('inboxRetryRequestManagerHeaders and summary/toast formatting match server & Apple contract', () => {
  assert.deepEqual(inboxRetryRequestManagerHeaders('work', ''), { 'X-Persona-Manager': 'work' });
  assert.deepEqual(inboxRetryRequestManagerHeaders('other', 'work'), { 'X-Persona-Manager': 'other' });
  assert.deepEqual(inboxRetryRequestManagerHeaders('work', 'work'), { 'X-Persona-Manager': '' });
  assert.deepEqual(inboxRetryRequestManagerHeaders('', 'work'), { 'X-Persona-Manager': '' });

  const copy = JSON.parse(readFileSync(new URL('../entry/src/main/resources/base/element/files_worktree_kb_inbox.json', import.meta.url), 'utf8')).string;
  const tr = key => copy.find(item => item.name === key)?.value || key;
  const trError = code => (code === 'permission_denied' ? 'Permission denied' : code);

  const batches = [{ manager: 'work', ids: ['a', 'b', 'c'] }, { manager: 'other', ids: ['d', 'e'] }];
  const replies = [
    { action: 'retry', changed: [{ id: 'a' }], unchanged: ['b'], skipped: [{ id: 'c', reason: 'changed' }], failed: [], ids: ['a'], undoAction: '', undoIds: [] }
  ];
  const partial = summarizeInboxBulkRetry(batches, replies, ['d', 'e'], 'permission_denied');
  assert.deepEqual(partial, {
    queued: 1, unchanged: 1, skipped: 1, failed: 2, totalRequested: 5, failure: 'permission_denied', allFailed: false
  });
  const partialToast = formatInboxRetryToast(partial, tr, trError);
  assert.equal(partialToast.isError, true);
  assert.equal(partialToast.message, 'Queued for retry: 1 · Unchanged: 1 · Skipped: 1 · Failed: 2. Some requests failed: Permission denied');

  // Older hub returning changed: [] with non-empty ids falls back to ids.length.
  const older = summarizeInboxBulkRetry(
    [{ manager: 'work', ids: ['a', 'b'] }],
    [{ action: 'retry', changed: [], unchanged: [], skipped: [], failed: [], ids: ['a', 'b'], undoAction: '', undoIds: [] }],
    [],
    ''
  );
  assert.equal(older.queued, 2);
  assert.equal(formatInboxRetryToast(older, tr, trError).isError, false);

  // All batches threw -> error toast.
  const totalFail = summarizeInboxBulkRetry(batches, [], ['a', 'b', 'c', 'd', 'e'], 'Inbox unavailable');
  assert.equal(totalFail.allFailed, true);
  assert.equal(formatInboxRetryToast(totalFail, tr, trError).message, 'Couldn’t retry 5 items: Inbox unavailable');
});

// ---------------------------------------------------------------------------
// 2. HubRepository.retryFailedInbox wire contract
// ---------------------------------------------------------------------------

test('HubRepository.retryFailedInbox sends POST /api/v1/inbox/bulk scoped by X-Persona-Manager and honors admit()', async () => {
  const sent = [];
  globalThis.__bulkRetryRequest = async (path, method, payload, op, _bytes, _timeout, headers) => {
    sent.push({ path, method, body: JSON.parse(payload), op, headers });
    return JSON.stringify({ action: 'retry', changed: [], ids: ['i1', 'i2'], unchanged: [], skipped: [], failed: [] });
  };
  const repo = new HubRepository({ hubId: 'hub-1', managerId: 'work' }, undefined, undefined, 'personal');

  await repo.retryFailedInbox(['i1', 'i2'], 'other', () => true);
  assert.equal(sent.length, 1);
  assert.equal(sent[0].method, 'POST');
  assert.equal(sent[0].path, '/api/v1/inbox/bulk?manager=other');
  assert.deepEqual(sent[0].body, { action: 'retry', ids: ['i1', 'i2'] });
  assert.equal(sent[0].headers['X-Persona-Manager'], 'other');

  // Targeting defaultOwner suppresses explicit X-Persona-Manager header while keeping ?manager= query.
  await repo.retryFailedInbox(['i3'], 'personal', () => true);
  assert.equal(sent[1].path, '/api/v1/inbox/bulk?manager=personal');
  assert.equal(sent[1].headers['X-Persona-Manager'], '');

  // Empty manager suppresses header and omits query.
  await repo.retryFailedInbox(['i4'], '', () => true);
  assert.equal(sent[2].path, '/api/v1/inbox/bulk');
  assert.equal(sent[2].headers['X-Persona-Manager'], '');

  // Stale admission gate refuses dispatch with zero transport calls.
  await assert.rejects(repo.retryFailedInbox(['i5'], 'other', () => false), err => err.code === 'request_updated');
  assert.equal(sent.length, 3);
  await assert.rejects(repo.retryFailedInbox([], 'work', () => true), /invalid_path/);
});

// ---------------------------------------------------------------------------
// 3. End-to-end InboxWorkspace & InboxWorkspacePage UI/Lifecycle tests
// ---------------------------------------------------------------------------

test('InboxWorkspacePage shows Retry failed only in selection bar when eligible, hidden in Demo/offline/hidden-placement', async () => {
  const f = makeWorkspaceHarness({
    rows: [makeFailedItem('f1', { manager: 'work' }), makeInboxItem('ok1', { manager: 'work' })]
  });
  const ws = new InboxWorkspace();
  const host = createInboxListPage(f.client, ws);
  host.page.aboutToAppear();
  await drainTasks();

  // Not selecting -> not shown.
  assert.equal(host.page.retryFailedTargets().length, 0);

  // Enter selecting with empty selection -> visible failed row makes Retry failed appear.
  ws.selecting = true;
  assert.equal(host.page.inboxBatchActions().some(a => a.id === 'retry_failed' && a.enabled), true);

  // Select ONLY non-failed row -> Retry failed disappears.
  ws.selectRowKeys([host.page.visibleInboxRows()[1].key()], host.page.visibleInboxRows());
  assert.equal(host.page.inboxBatchActions().some(a => a.id === 'retry_failed'), false);

  // Clear selection -> visible failed row makes it appear again.
  ws.selectedIds = [];
  assert.equal(host.page.inboxBatchActions().some(a => a.id === 'retry_failed'), true);

  // Demo mode -> hidden.
  f.client.demo = true;
  assert.equal(host.page.inboxBatchActions().some(a => a.id === 'retry_failed'), false);
  f.client.demo = false;

  // Offline -> hidden.
  f.client.connected = false;
  assert.equal(host.page.inboxBatchActions().some(a => a.id === 'retry_failed'), false);
  f.client.connected = true;

  // Placement hidden -> hidden.
  host.page.inboxListPlacement = { visibility: new Map([['core/inbox.selection-actions', 'hidden']]) };
  assert.equal(host.page.inboxBatchActions().some(a => a.id === 'retry_failed'), false);
});

test('Inbox bulk retry (<10) executes per manager, clears selection on success, offers no Undo, and preserves unsent drafts', async () => {
  const rows = [
    makeFailedItem('w1', { manager: 'work' }),
    makeFailedItem('o1', { manager: 'other' }),
    makeInboxItem('ok', { manager: 'work' })
  ];
  const f = makeWorkspaceHarness({ rows });
  const ws = new InboxWorkspace();
  const host = createInboxListPage(f.client, ws);
  host.page.aboutToAppear();
  await drainTasks();

  // Preserve an unsent reply draft on the workspace across retry + refresh.
  ws.replyDraft = 'Unsent reply draft must survive bulk retry';
  ws.selecting = true;

  host.page.handleInboxBatchAction('retry_failed');
  await drainTasks();

  // Zero confirmation dialog for < 10 items.
  assert.equal(host.dialogs.length, 0);

  const bulkCalls = f.calls.filter(c => c.method === 'POST' && c.path.startsWith('/api/v1/inbox/bulk'));
  assert.equal(bulkCalls.length, 2, 'must send strictly separate per-manager requests');
  assert.equal(bulkCalls[0].path, '/api/v1/inbox/bulk?manager=work');
  assert.deepEqual(bulkCalls[0].body, { action: 'retry', ids: ['w1'] });
  assert.equal(bulkCalls[0].extraHeaders['X-Persona-Manager'], 'work');
  assert.equal(bulkCalls[1].path, '/api/v1/inbox/bulk?manager=other');
  assert.deepEqual(bulkCalls[1].body, { action: 'retry', ids: ['o1'] });
  assert.equal(bulkCalls[1].extraHeaders['X-Persona-Manager'], 'other');

  // Toast shows summary with NO Undo action and NO fallback to /done.
  const toast = host.signals.find(s => typeof s === 'object' && s.text && s.text.includes('Queued for retry: 2'));
  assert.ok(toast, 'must publish retry summary toast');
  assert.equal(toast.kind, 'success');
  assert.equal(toast.undo, undefined, 'retry toast must never offer Undo');
  assert.equal(ws.lastBulkUndoIds.length, 0);
  assert.equal(f.calls.some(c => c.method === 'POST' && c.path.includes('/inbox/done')), false);

  // Unsent reply draft is preserved verbatim.
  assert.equal(ws.replyDraft, 'Unsent reply draft must survive bulk retry');
  // Refresh ran after retry finished.
  assert.ok(f.calls.filter(c => c.method === 'GET' && c.path.startsWith('/api/v1/inbox')).length >= 2);
});

test('Inbox bulk retry (>=10) asks for confirmation, re-intersects on confirm, and cancels across profile switch', async () => {
  const rows = [];
  for (let i = 0; i < 11; i++) rows.push(makeFailedItem('f' + i, { manager: 'work' }));
  const f = makeWorkspaceHarness({ rows });
  const ws = new InboxWorkspace();
  const host = createInboxListPage(f.client, ws);
  host.page.aboutToAppear();
  await drainTasks();

  ws.selecting = true;
  host.page.selectAllVisibleInbox();
  assert.equal(ws.selectedIds.length, 11);

  // First click opens confirmation dialog without dispatching network calls.
  host.page.handleInboxBatchAction('retry_failed');
  assert.equal(host.dialogs.length, 1);
  assert.equal(host.dialogs[0].title, 'Retry failed');
  assert.ok(host.dialogs[0].message.includes('11'));
  assert.equal(f.calls.some(c => c.method === 'POST'), false);

  // Profile switch invalidates the open dialog — clicking Retry afterward sends ZERO requests.
  f.client.profile = { id: 'hub-1', manager: 'personal' };
  host.page.profileChanged();
  await drainTasks();
  host.dialogs[0].secondaryButton.action();
  await drainTasks();
  assert.equal(f.calls.some(c => c.method === 'POST'), false, 'stale dialog after profile switch must never dispatch');

  // Re-select under new active manager ('personal'), open dialog, confirm -> dispatches strictly to 'personal' and clears selection.
  f.state.rows = rows.map(r => ({ ...r, manager: 'personal' }));
  await ws.refresh();
  host.page.syncItemRows();
  ws.selecting = true;
  host.page.selectAllVisibleInbox();
  host.page.handleInboxBatchAction('retry_failed');
  assert.equal(host.dialogs.length, 2);
  host.dialogs[1].secondaryButton.action();
  await drainTasks();

  const posts = f.calls.filter(c => c.method === 'POST' && c.path.startsWith('/api/v1/inbox/bulk'));
  assert.equal(posts.length, 1);
  assert.equal(posts[0].path, '/api/v1/inbox/bulk?manager=personal');
  assert.equal(posts[0].body.ids.length, 11);
  assert.equal(ws.selecting, false, 'selection clears on full retry success');
});

test('Inbox bulk retry fences double-taps, mid-flight generation/scope switches, and reports partial batch failures', async () => {
  let releaseFirst;
  const firstGate = new Promise(resolve => { releaseFirst = resolve; });
  let batchAttempt = 0;
  const rows = [
    makeFailedItem('a1', { manager: 'work' }),
    makeFailedItem('b1', { manager: 'other' })
  ];
  const f = makeWorkspaceHarness({
    rows,
    handle: async call => {
      if (call.method === 'POST' && call.path.startsWith('/api/v1/inbox/bulk')) {
        batchAttempt++;
        if (batchAttempt === 1) {
          await firstGate;
          return { action: 'retry', changed: [makeInboxItem('a1', { manager: 'work', handling: { state: 'looking' } })], ids: ['a1'], unchanged: [], skipped: [], failed: [] };
        }
        throw new HttpFailure(503, 'inbox_unavailable', false, false, 'Inbox unavailable');
      }
    }
  });
  const ws = new InboxWorkspace();
  const host = createInboxListPage(f.client, ws);
  host.page.aboutToAppear();
  await drainTasks();
  ws.selecting = true;

  // Double-tap while first batch is in flight must serialize / ignore second tap.
  const run1 = host.page.retryFailedSelected();
  assert.equal(ws.retryingFailed, true);
  assert.equal(host.page.inboxBatchActions().find(a => a.id === 'retry_failed')?.enabled, false);
  const run2 = host.page.retryFailedSelected();
  releaseFirst();
  await Promise.all([run1, run2]);
  await drainTasks();

  assert.equal(batchAttempt, 2, 'double-tap must not launch a duplicate retry sequence');
  assert.equal(ws.retryingFailed, false);
  const errToast = host.signals.find(s => typeof s === 'object' && s.kind === 'error');
  assert.ok(errToast && errToast.text.includes('Queued for retry: 1') && errToast.text.includes('Failed: 1') && errToast.text.includes('Inbox unavailable'));
  assert.equal(ws.selecting, true, 'partial failure keeps selection intact');

  // Mid-flight generation bump fences remaining batches and suppresses stale toast.
  let releaseStale;
  const staleGate = new Promise(resolve => { releaseStale = resolve; });
  let stalePosts = 0;
  const f2 = makeWorkspaceHarness({
    rows,
    handle: async call => {
      if (call.method === 'POST' && call.path.startsWith('/api/v1/inbox/bulk')) {
        stalePosts++;
        await staleGate;
        return { action: 'retry', changed: [], ids: call.body.ids, unchanged: [], skipped: [], failed: [] };
      }
    }
  });
  const ws2 = new InboxWorkspace();
  const host2 = createInboxListPage(f2.client, ws2);
  host2.page.aboutToAppear();
  await drainTasks();
  ws2.selecting = true;
  const pending = host2.page.retryFailedSelected();
  f2.state.generation++;
  releaseStale();
  await pending;
  assert.equal(stalePosts, 1, 'second manager batch must not fire after generation changed');
  assert.equal(host2.signals.length, 0, 'stale completion must not emit toast');
});

test('Seat A P1 #1: selected items transitioning failed -> looking before confirmation dispatch ZERO stale POSTs', async () => {
  const rows = [];
  for (let i = 0; i < 10; i++) rows.push(makeFailedItem('t' + i, { manager: 'work' }));
  const f = makeWorkspaceHarness({ rows });
  const ws = new InboxWorkspace();
  const host = createInboxListPage(f.client, ws);
  host.page.aboutToAppear();
  await drainTasks();

  ws.selecting = true;
  host.page.selectAllVisibleInbox();
  assert.equal(ws.selectedIds.length, 10);

  // Open confirmation dialog for 10 selected failed items.
  host.page.handleInboxBatchAction('retry_failed');
  assert.equal(host.dialogs.length, 1);

  // Refresh transitions ALL 10 items from failed -> looking while confirmation dialog is open!
  f.state.rows = rows.map(r => makeInboxItem(r.id, { manager: 'work', handling: { state: 'looking' } }));
  await ws.refresh();
  host.page.syncItemRows();

  // Retry failed must disappear from selection bar AND confirming the open dialog must send ZERO POSTs.
  assert.equal(host.page.inboxBatchActions().some(a => a.id === 'retry_failed'), false);
  host.dialogs[0].secondaryButton.action();
  await drainTasks();
  assert.equal(f.calls.filter(c => c.method === 'POST' && c.path.startsWith('/api/v1/inbox/bulk')).length, 0,
    'confirming after all 10 selected items moved to looking must send ZERO POSTs');

  // Partial transition: 6 move to looking, 4 remain failed -> confirming sends ONLY the 4 still-failed IDs.
  f.state.rows = rows.map(r => makeFailedItem(r.id, { manager: 'work' }));
  await ws.refresh();
  host.page.syncItemRows();
  ws.selecting = true;
  host.page.selectAllVisibleInbox();
  host.page.handleInboxBatchAction('retry_failed');
  assert.equal(host.dialogs.length, 2);

  f.state.rows = rows.map((r, idx) => idx < 6
    ? makeInboxItem(r.id, { manager: 'work', handling: { state: 'looking' } })
    : makeFailedItem(r.id, { manager: 'work' }));
  await ws.refresh();
  host.page.syncItemRows();
  host.dialogs[1].secondaryButton.action();
  await drainTasks();

  const posts = f.calls.filter(c => c.method === 'POST' && c.path.startsWith('/api/v1/inbox/bulk'));
  assert.equal(posts.length, 1);
  assert.deepEqual(posts[0].body.ids, ['t6', 't7', 't8', 't9']);
});

test('Seat A P1 #2 + Seat B P2 #1: late retry completion never clears newer re-selected pick or re-captures concurrent picks', async () => {
  let releaseRetry;
  const retryGate = new Promise(resolve => { releaseRetry = resolve; });
  const rowX = makeFailedItem('x', { manager: 'work', version: 'v1' });
  const rowY = makeInboxItem('y', { manager: 'work', version: 'y-v1' });
  const f = makeWorkspaceHarness({
    rows: [rowX, rowY],
    handle: async call => {
      if (call.method === 'POST' && call.path.startsWith('/api/v1/inbox/bulk')) {
        await retryGate;
        return {
          action: 'retry',
          changed: [makeInboxItem('x', { manager: 'work', version: 'v2', handling: { state: 'looking' } })],
          ids: ['x'],
          unchanged: [],
          skipped: [],
          failed: []
        };
      }
    }
  });
  const ws = new InboxWorkspace();
  const host = createInboxListPage(f.client, ws);
  host.page.aboutToAppear();
  await drainTasks();

  // Select item X (v1) and start retry (held in flight).
  ws.selecting = true;
  const visibleX = host.page.visibleInboxRows().find(r => r.id === 'x');
  ws.selectRowKeys([visibleX.key()], host.page.visibleInboxRows());
  const inFlight = host.page.retryFailedSelected();
  assert.equal(ws.retryingFailed, true);

  // User exits selection, item X updates to v2, and user re-selects item X at v2!
  ws.exitSelecting();
  f.state.rows = [makeFailedItem('x', { manager: 'work', version: 'v2' }), rowY];
  await ws.refresh();
  host.page.syncItemRows();
  ws.selecting = true;
  const visibleXv2 = host.page.visibleInboxRows().find(r => r.id === 'x');
  ws.selectRowKeys([visibleXv2.key()], host.page.visibleInboxRows());
  assert.equal(ws.selectedItemTargets()[0].version, 'v2');

  // Release original v1 retry response -> MUST NOT clear the newer v2 selection!
  releaseRetry();
  await inFlight;
  assert.equal(ws.selecting, true, 'late retry response must never exit newer selection');
  assert.deepEqual(ws.selectedIds, ['x'], 're-selected item X must remain selected');
  assert.equal(ws.selectedItemTargets()[0].version, 'v2', 'newer v2 pick version must be preserved');

  // Case 2: concurrent pick Y (y-v1) added while retry for X is in flight keeps Y's exact captured snapshot.
  let releaseRetry2;
  const retryGate2 = new Promise(resolve => { releaseRetry2 = resolve; });
  const f2 = makeWorkspaceHarness({
    rows: [makeFailedItem('x', { manager: 'work', version: 'v1' }), makeInboxItem('y', { manager: 'work', version: 'y-v1' })],
    handle: async call => {
      if (call.method === 'POST' && call.path.startsWith('/api/v1/inbox/bulk')) {
        await retryGate2;
        return { action: 'retry', changed: [], ids: ['x'], unchanged: [], skipped: [], failed: [] };
      }
    }
  });
  const ws2 = new InboxWorkspace();
  const host2 = createInboxListPage(f2.client, ws2);
  host2.page.aboutToAppear();
  await drainTasks();
  ws2.selecting = true;
  const rx = host2.page.visibleInboxRows().find(r => r.id === 'x');
  const ry = host2.page.visibleInboxRows().find(r => r.id === 'y');
  ws2.selectRowKeys([rx.key()], host2.page.visibleInboxRows());
  const inFlight2 = host2.page.retryFailedSelected();

  // While X's retry is in flight, user adds Y (at y-v1), and live list moves Y to y-v2.
  ws2.selectRowKeys([rx.key(), ry.key()], host2.page.visibleInboxRows(), true);
  f2.state.rows = [makeFailedItem('x', { manager: 'work', version: 'v1' }), makeInboxItem('y', { manager: 'work', version: 'y-v2' })];
  await ws2.refresh();
  releaseRetry2();
  await inFlight2;
  assert.equal(ws2.selecting, true);
  assert.deepEqual(ws2.selectedIds, ['y']);
  assert.equal(ws2.selectedItemTargets()[0].version, 'y-v1', 'concurrent pick Y must preserve its captured y-v1 snapshot without re-capturing y-v2');
});

test('Seat A P1 #5: inboxBatchActions memoizes retryable projection so repeated re-renders are O(1)', async () => {
  const rows = [];
  for (let i = 0; i < 200; i++) {
    rows.push(i % 10 === 0 ? makeFailedItem('r' + i, { manager: 'work' }) : makeInboxItem('r' + i, { manager: 'work' }));
  }
  const f = makeWorkspaceHarness({ rows });
  const ws = new InboxWorkspace();
  const host = createInboxListPage(f.client, ws);
  host.page.aboutToAppear();
  await drainTasks();

  ws.selecting = true;
  const scansBefore = host.page.retryProjectionScanCount;
  for (let render = 0; render < 25; render++) {
    const actions = host.page.inboxBatchActions();
    assert.equal(actions.some(a => a.id === 'retry_failed'), true);
  }
  assert.equal(host.page.retryProjectionScanCount - scansBefore, 1,
    '25 repeated selection-bar renders on unchanged 200-row list must scan strictly ONCE');

  // Selecting 5 items triggers strictly 1 recomputation across 25 subsequent renders.
  const firstFive = host.page.visibleInboxRows().slice(0, 5).map(r => r.key());
  ws.selectRowKeys(firstFive, host.page.visibleInboxRows());
  const scansAfterSelect = host.page.retryProjectionScanCount;
  for (let render = 0; render < 25; render++) {
    const actions = host.page.inboxBatchActions();
    assert.equal(actions.some(a => a.id === 'retry_failed'), true);
  }
  assert.equal(host.page.retryProjectionScanCount - scansAfterSelect, 1,
    '25 repeated renders with unchanged selection must scan strictly ONCE');
});

test('Seat A R2 P1 #1: mid-flight transition of batch-2 item from failed -> looking skips sending it in batch 2', async () => {
  let releaseBatch1;
  let batch1Entered;
  const batch1Gate = new Promise(resolve => { releaseBatch1 = resolve; });
  const batch1Ready = new Promise(resolve => { batch1Entered = resolve; });
  const dispatched = [];
  const rows = [
    makeFailedItem('w1', { manager: 'work' }),
    makeFailedItem('o1', { manager: 'other' }),
    makeFailedItem('o2', { manager: 'other' })
  ];
  const f = makeWorkspaceHarness({
    rows,
    handle: async call => {
      if (call.method === 'POST' && call.path.startsWith('/api/v1/inbox/bulk')) {
        dispatched.push({ path: call.path, ids: call.body.ids.slice() });
        if (dispatched.length === 1) {
          batch1Entered();
          await batch1Gate;
        }
        return { action: 'retry', changed: [], ids: call.body.ids, unchanged: [], skipped: [], failed: [] };
      }
    }
  });
  const ws = new InboxWorkspace();
  const host = createInboxListPage(f.client, ws);
  host.page.aboutToAppear();
  await drainTasks();
  ws.selecting = true;

  const retrying = host.page.retryFailedSelected();
  await batch1Ready;
  // While batch 1 (work) is awaiting, refresh transitions o1 from failed -> looking (leaving only o2 eligible in batch 2)!
  f.state.rows = [
    makeFailedItem('w1', { manager: 'work' }),
    makeInboxItem('o1', { manager: 'other', handling: { state: 'looking' } }),
    makeFailedItem('o2', { manager: 'other' })
  ];
  await ws.refresh();
  releaseBatch1();
  await retrying;
  await drainTasks();

  assert.equal(dispatched.length, 2);
  assert.deepEqual(dispatched[0], { path: '/api/v1/inbox/bulk?manager=work', ids: ['w1'] });
  assert.deepEqual(dispatched[1], { path: '/api/v1/inbox/bulk?manager=other', ids: ['o2'] });

  // Also test when ALL items in batch 2 transition to looking while batch 1 awaits -> batch 2 POST is skipped completely!
  let releaseAll;
  let allEntered;
  const allGate = new Promise(resolve => { releaseAll = resolve; });
  const allReady = new Promise(resolve => { allEntered = resolve; });
  const dispatchedAll = [];
  const f2 = makeWorkspaceHarness({
    rows: [makeFailedItem('w1', { manager: 'work' }), makeFailedItem('o1', { manager: 'other' })],
    handle: async call => {
      if (call.method === 'POST' && call.path.startsWith('/api/v1/inbox/bulk')) {
        dispatchedAll.push({ path: call.path, ids: call.body.ids.slice() });
        if (dispatchedAll.length === 1) { allEntered(); await allGate; }
        return { action: 'retry', changed: [], ids: call.body.ids, unchanged: [], skipped: [], failed: [] };
      }
    }
  });
  const ws2 = new InboxWorkspace();
  const host2 = createInboxListPage(f2.client, ws2);
  host2.page.aboutToAppear();
  await drainTasks();
  ws2.selecting = true;
  const retrying2 = host2.page.retryFailedSelected();
  await allReady;
  f2.state.rows = [
    makeFailedItem('w1', { manager: 'work' }),
    makeInboxItem('o1', { manager: 'other', handling: { state: 'looking' } })
  ];
  await ws2.refresh();
  releaseAll();
  await retrying2;
  assert.equal(dispatchedAll.length, 1, 'batch 2 must be skipped completely when 0 IDs remain eligible');
});

test('Seat A R2 P1 #2: skipped picks stay selected while confirmed picks clear cleanly', async () => {
  const rows = [
    makeFailedItem('x', { manager: 'work' }),
    makeFailedItem('y', { manager: 'work' })
  ];
  // Case 1: response returns ONLY skipped: [{ id: 'x', reason: 'disabled' }] -> 'x' MUST remain selected!
  const f1 = makeWorkspaceHarness({
    rows: [rows[0]],
    handle: async call => {
      if (call.method === 'POST' && call.path.startsWith('/api/v1/inbox/bulk')) {
        return { action: 'retry', changed: [], ids: [], unchanged: [], skipped: [{ id: 'x', reason: 'disabled' }], failed: [] };
      }
    }
  });
  const ws1 = new InboxWorkspace();
  const host1 = createInboxListPage(f1.client, ws1);
  host1.page.aboutToAppear();
  await drainTasks();
  ws1.selecting = true;
  host1.page.selectAllVisibleInbox();
  assert.deepEqual(ws1.selectedIds, ['x']);

  await host1.page.retryFailedSelected();
  assert.equal(ws1.selecting, true, 'skipped-only retry must NOT exit selection');
  assert.deepEqual(ws1.selectedIds, ['x'], 'skipped item x must remain selected');

  // Case 2: mixed response ('y' queued, 'x' skipped disabled) -> 'y' clears, 'x' stays selected!
  const f2 = makeWorkspaceHarness({
    rows,
    handle: async call => {
      if (call.method === 'POST' && call.path.startsWith('/api/v1/inbox/bulk')) {
        return {
          action: 'retry',
          changed: [makeInboxItem('y', { manager: 'work', handling: { state: 'looking' } })],
          ids: ['y'],
          unchanged: [],
          skipped: [{ id: 'x', reason: 'disabled' }],
          failed: []
        };
      }
    }
  });
  const ws2 = new InboxWorkspace();
  const host2 = createInboxListPage(f2.client, ws2);
  host2.page.aboutToAppear();
  await drainTasks();
  ws2.selecting = true;
  host2.page.selectAllVisibleInbox();
  assert.deepEqual(ws2.selectedIds, ['x', 'y']);

  await host2.page.retryFailedSelected();
  assert.equal(ws2.selecting, true);
  assert.deepEqual(ws2.selectedIds, ['x'], 'confirmed y clears while skipped x remains selected');
});

test('InboxBulkRetry.ts stays pure, @kit-free, ArkTS-strict, and all 4 locale packs carry identical retry keys', () => {
  const src = readFileSync(new URL('../entry/src/main/ets/core/InboxBulkRetry.ts', import.meta.url), 'utf8');
  assert.equal(/from\s+['"]@kit\./.test(src), false);
  assert.equal(/:\s*(any|unknown)\s*(?=[=,;)>|&\r\n])|\bas\s+(any|unknown)\b/.test(src), false);
  assert.equal(/['"]#[0-9a-fA-F]{3,8}['"]/.test(src), false);

  const requiredKeys = [
    'inbox_retry_failed',
    'inbox_retry_failed_confirm',
    'inbox_retry_failed_summary',
    'inbox_retry_failed_partial',
    'inbox_retry_failed_error'
  ];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const data = JSON.parse(readFileSync(
      new URL(`../entry/src/main/resources/${locale}/element/files_worktree_kb_inbox.json`, import.meta.url),
      'utf8'
    ));
    const map = new Map(data.string.map(entry => [entry.name, entry.value]));
    for (const key of requiredKeys) {
      assert.ok(map.has(key) && map.get(key).trim().length > 0, `${locale} missing non-empty key ${key}`);
    }
  }
});
