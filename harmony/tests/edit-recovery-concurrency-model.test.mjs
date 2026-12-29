import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { liveConversation, wire } from './support/live-conversation-host.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers } from './support/test-resources.mjs';
import { ConversationFeedWindow } from '../entry/src/main/ets/core/ConversationFeedWindow.ts';
import * as drop from '../entry/src/main/ets/core/DragDropPayload.ts';
import { utf8Bytes } from '../entry/src/main/ets/core/TranscriptCache.ts';

registerHooks({
  resolve(id, context, next) {
    if (context.parentURL?.endsWith('/SessionRevision.ets') && id === '@kit.ArkTS')
      return { url: 'model-concurrency:arkts', shortCircuit: true };
    if (id === 'model-concurrency:transport' || (context.parentURL?.endsWith('/SessionRevision.ets') && id === '../platform/HubTransport'))
      return { url: 'client-boundary:../platform/HubTransport', shortCircuit: true };
    if (context.parentURL?.endsWith('/SessionRevision.ets') && id.startsWith('.')) return resolveArkTSImport(id, context.parentURL);
    return next(id, context);
  },
  load(url, context, next) {
    if (url === 'model-concurrency:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `let n = 0; export const util = {
          generateRandomUUID() { return 'mc-uuid-' + (++n); },
          Base64Helper: class { decodeSync(raw) { return Buffer.from(raw, 'base64'); } },
          TextDecoder: { create: () => ({ decodeToString: bytes => Buffer.from(bytes).toString('utf8') }) }
        };`,
      };
    }
    return next(url, context);
  },
});

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { SessionRevision } = await import('../entry/src/main/ets/models/SessionRevision.ets');
const { HttpFailure } = await import('model-concurrency:transport');

// Extract REAL runConversationComposerDrop, stripConversationDroppedSnippet, and conversationDropChipKey from ConversationControllers.ets
const controllersSrc = readFileSync(new URL('../entry/src/main/ets/components/ConversationControllers.ets', import.meta.url), 'utf8');
const dropControlNames = ['runConversationComposerDrop', 'stripConversationDroppedSnippet', 'conversationDropChipKey'];
const dropControlBody = dropControlNames.map(name => {
  const start = controllersSrc.indexOf('export function ' + name + '(');
  assert.ok(start >= 0, 'missing ' + name + ' in ConversationControllers.ets');
  return controllersSrc.slice(start + 'export '.length, controllersSrc.indexOf('\n}', start) + 2);
}).join('\n');

function createRealDropControllerApi(maxBytes) {
  const notices = [];
  const haptics = [];
  const env = {
    ...drop,
    utf8Bytes,
    Tokens: { maxMessage: maxBytes },
    extractUnifiedDropRecords: records => records,
    DragResult: { DRAG_FAILED: 'refused', DRAG_SUCCESSFUL: 'accepted' },
    Haptics: { semantic(kind) { haptics.push(kind); }, tap() {} },
    tr: key => key,
    toastCenter: {
      info(msg) { notices.push({ level: 'info', msg }); },
      error(msg) { notices.push({ level: 'error', msg }); },
      success(msg) { notices.push({ level: 'success', msg }); },
    },
  };
  const api = new Function(...Object.keys(env), stripTypeScriptTypes(dropControlBody) +
    '\nreturn { ' + dropControlNames.join(',') + ' };')(...Object.values(env));
  return { api, notices, haptics };
}

// Extract REAL Conversation.ets inline-edit cancel & retry onClick handlers to verify off-row recovery reachability
const conversationSrc = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
function extractEditControlCallback(idSuffix, view, getRevision) {
  const end = conversationSrc.indexOf(".id('chat.inline_edit." + idSuffix + "')");
  assert.ok(end >= 0, 'missing chat.inline_edit.' + idSuffix);
  const raw = conversationSrc.slice(conversationSrc.lastIndexOf('.onClick(', end) + 9, end).trim();
  const body = stripTypeScriptTypes('const callback = ' + raw.slice(0, -1) + ';');
  const host = { messages: view, get revisions() { return getRevision(); } };
  return Function('Haptics', 'editor', 'intent', body + '\nreturn callback;').call(
    host, { tap() {} }, getRevision(), view.editControlKey());
}

const flush = () => new Promise(resolve => setImmediate(resolve));

function mulberry32(seed) {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6D2B79F5) >>> 0;
    let t = Math.imul(state ^ (state >>> 15), 1 | state);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function pick(rng, list) {
  return list[Math.floor(rng() * list.length)];
}

// Independent reference oracle for active-tail ownership (does NOT call RewindEdit helpers).
function oracleIsOwnerPrompt(item) {
  if (!item || item.role !== 'user' || item.kind !== 'text') return false;
  if (item.injected || item.queued || item.wake || item.from) return false;
  if (item.task !== undefined && item.task !== null) return false;
  if (item.source !== undefined && item.source !== null) return false;
  return true;
}

function oracleAnchorMatchesTail(items, anchorId) {
  for (let i = items.length - 1; i >= 0; i--) {
    if (anchorId && items[i].id === anchorId) return true;
    if (oracleIsOwnerPrompt(items[i])) return false;
  }
  return !anchorId;
}

function oracleActiveBranches(items, branches) {
  return branches.filter(b => b.kind !== 'edit' || oracleAnchorMatchesTail(items, b.anchor_item_id));
}

function makeTurn(tag, seq, role = 'user', extra = {}) {
  return {
    id: 'segment:seg1:' + tag + '#0',
    seq,
    role,
    kind: 'text',
    text: tag,
    ts: '2026-12-01T12:20:' + String(seq).padStart(2, '0') + 'Z',
    ...extra,
  };
}

// Dedicated unit regressions for Astra Part A1 + Part A2 P1 findings
test('P1-A1#1: checkEditReceipt completes cleanly when branch_group_id is omitted instead of wedging journal in rewinding', async t => {
  const { view, model } = liveConversation(t, 'session');
  const row = wire.ResourceRow.from({
    id: 'sess-nogrp', session_id: 'sess-nogrp', machine_id: 'machine', manager: 'personal',
    status: 'idle', agent: 'codex', assistant: false,
    capabilities: { read: true, send: true, rewind: true, edit_in_place: true },
  }, 'session');
  model.selected = row;
  model.sessions = [row];
  model.connected = model.itemsAnchored = model.transcriptHistoryReady = true;
  model.viewerRole = 'full';
  model.features = ['client_ops'];
  model.canSend = () => true;
  const feed = { items: [], plans: {}, timeline: undefined, conversationId: '', owner: '' };
  view.host.feed = () => feed;
  view.prefetchReplyCatalogPrices = () => {};

  const u0 = makeTurn('u0', 11, 'user');
  const calls = [];
  let rewindOp = '';
  let serverItems = [u0];
  let history = 'h1';
  model.repository = {
    async call(path, method = 'GET', body = {}, op = '', admit) {
      if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
      calls.push({ path, method, op, body: structuredClone(body) });
      if (path.endsWith('/rewind')) {
        rewindOp = op;
        serverItems = [];
        history = 'h2';
        throw new HttpFailure(0, 'lost_rewind_response', true);
      }
      if (path.startsWith('/api/v1/ops/')) {
        // Notice: branch_group_id is intentionally OMITTED (matching agents/hubs without branch groups)!
        const replyBody = { history: 'h2', restore: 'conversation', input_cleared: true, prompt: 'u0' };
        return {
          id: rewindOp, kind: 'rewind', state: 'done',
          target: { path: '/api/v1/sessions/machine/sess-nogrp/rewind' },
          result: { body: Buffer.from(JSON.stringify(replyBody), 'utf8').toString('base64') },
        };
      }
      if (path.endsWith('/messages')) return { ok: true };
      throw new Error('unexpected path: ' + path);
    },
  };

  const revision = new SessionRevision();
  view.host.revisions = () => revision;
  revision.open(model, row, serverItems, true, history, []);
  t.after(() => revision.hide());
  await flush();
  model.publishTranscript(serverItems, false, true, false, history);
  revision.updateItems(serverItems, history, []);
  view.syncTimeline();

  assert.equal(revision.beginEdit(u0.id), true);
  revision.updateEditText('updated without group');
  await flush();
  assert.equal(await revision.submitEdit(), false);
  assert.equal(revision.editState, 'send_failed');
  assert.equal(revision.editCheckNeeded, true);

  // Sync rewound transcript & check receipt -> MUST promote journal from rewinding -> ready even without branch_group_id!
  model.publishTranscript(serverItems, false, true, false, history);
  revision.updateItems(serverItems, history, []);
  await revision.retryEditSend();
  assert.equal(revision.editState, 'send_failed');
  assert.equal(revision.editCheckNeeded, false, 'receipt without branch_group_id must settle to ready');
  assert.equal(revision.rewindState, 'done');

  // Subsequent explicit retry MUST dispatch POST /messages once and return to idle!
  assert.equal(await revision.retryEditSend(), true);
  assert.equal(revision.editState, 'idle');
  assert.equal(calls.filter(c => c.path.endsWith('/rewind')).length, 1);
  assert.equal(calls.filter(c => c.path.endsWith('/messages')).length, 1);
});

test('P1-A1#2 + P1-A2#4: permanently removed original prompt surfaces off-row recovery controls and cancel unblocks edits & rewinds', async t => {
  for (const kind of ['conversation', 'session']) {
    const { view, model } = liveConversation(t, kind);
    const row = wire.ResourceRow.from({
      id: 'missing-' + kind, session_id: 'missing-' + kind, machine_id: 'machine', manager: 'personal',
      status: 'idle', agent: 'claude', assistant: kind === 'conversation',
      capabilities: { read: true, send: true, rewind: true, edit_in_place: true, rewind_any_point: true },
    }, kind);
    model.selected = row;
    model.sessions = [row];
    if (kind === 'conversation') model.conversations = [row];
    model.connected = model.itemsAnchored = model.transcriptHistoryReady = true;
    model.decisionReadyTarget = model.target();
    model.viewerRole = 'full';
    model.canSend = () => true;
    const feedWindow = new ConversationFeedWindow();
    const feed = { items: [], plans: {}, timeline: kind === 'conversation' ? feedWindow.timeline : undefined, conversationId: row.id, owner: 'personal' };
    view.host.feed = () => feed;
    view.prefetchReplyCatalogPrices = () => {};
    let loadCalls = 0;
    model.loadChat = async () => { loadCalls++; };
    model.repository = { async call() { return { history: 'h2', restore: 'conversation' }; } };
    if (kind === 'conversation') {
      feedWindow.acceptPage({ clearFloorSeq: 1, clearFloorAt: '2026-12-01T12:20:00Z' },
        model.repository, model.target(), [], feedWindow.intent);
    }

    const original = makeTurn('gone', 11, 'user');
    const survivor = makeTurn('keep', 12, 'user');
    let revision = new SessionRevision();
    view.host.revisions = () => revision;
    revision.open(model, row, [original, survivor], true, 'h1', []);
    await flush();
    model.publishTranscript([original, survivor], false, true, false, 'h1');
    revision.updateItems([original, survivor], 'h1', []);
    view.syncTimeline();

    assert.equal(revision.beginEdit(original.id), true);
    revision.updateEditText('orphaned draft');
    await flush();

    // Disconnect and reopen with a loaded transcript where `original` was PERMANENTLY removed!
    revision.hide();
    model.generation++;
    revision = new SessionRevision();
    revision.open(model, row, [survivor], true, 'h2', []);
    await flush();
    model.publishTranscript([survivor], false, true, false, 'h2');
    revision.updateItems([survivor], 'h2', []);
    view.syncTimeline();

    assert.equal(revision.editState, 'editing');
    assert.equal(revision.editSourceState, 'failed', kind + ': missing prompt must not stay wedged in loading');
    assert.equal(view.editRecoveryVisible, true, kind + ': off-row recovery controls must be visible');
    assert.equal(view.displaysEditControls(undefined), true);
    assert.ok(view.editControlKey().endsWith('/recovery'));
    assert.equal(revision.beginEdit(survivor.id), false, 'while stranded edit is unresolved, new edit stays fenced');

    // Off-row check/retry triggers reload without throwing or wedging
    const retryCb = extractEditControlCallback('retry_send', view, () => revision);
    retryCb();
    await flush();
    assert.equal(loadCalls, 1);

    // Off-row Cancel via real Conversation.ets handler clears journal and unblocks new edits & rewinds!
    const cancelCb = extractEditControlCallback('send_failed.cancel', view, () => revision);
    cancelCb();
    await flush();
    view.syncTimeline();
    assert.equal(revision.editState, 'idle');
    assert.equal(view.editRecoveryVisible, false);
    assert.equal(revision.beginEdit(survivor.id), true, kind + ': cancel must immediately unblock new edits');
    revision.cancelEdit();
    await flush();
    revision.hide();
  }
});

test('P1-A1#3: ordinary Agent session rows enforce snapshot-version and preceding-item replacement-tail validation', async t => {
  const { view, model } = liveConversation(t, 'session');
  const row = wire.ResourceRow.from({
    id: 'agent-sess', session_id: 'agent-sess', machine_id: 'machine', manager: 'personal',
    status: 'idle', agent: 'codex', assistant: false,
    capabilities: { read: true, send: true, rewind: true, edit_in_place: true },
  }, 'session');
  model.selected = row;
  model.sessions = [row];
  model.connected = model.itemsAnchored = model.transcriptHistoryReady = true;
  model.viewerRole = 'full';
  model.canSend = () => true;
  const feed = { items: [], plans: {}, timeline: undefined, conversationId: '', owner: '' };
  view.host.feed = () => feed;
  view.prefetchReplyCatalogPrices = () => {};

  const u0 = makeTurn('u0', 11, 'user');
  const a0 = makeTurn('a0', 12, 'assistant');
  const u1 = makeTurn('u1', 13, 'user');
  const sent = [];
  let beforeDispatch;
  model.repository = {
    async call(path, method = 'GET', body = {}, op = '', admit) {
      if (path.endsWith('/messages') && beforeDispatch) await beforeDispatch();
      if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
      if (path.endsWith('/rewind')) {
        return { history: 'h2', restore: 'conversation', branch_group_id: 'g1', branch_id: 'b1', input_cleared: true, prompt: 'u1' };
      }
      if (path.endsWith('/messages')) {
        sent.push({ op, body });
        throw new HttpFailure(409, 'not_available');
      }
      throw new Error('unexpected route: ' + path);
    },
  };

  const revision = new SessionRevision();
  view.host.revisions = () => revision;
  revision.open(model, row, [u0, a0, u1], true, 'h1', []);
  t.after(() => revision.hide());
  await flush();
  model.publishTranscript([u0, a0, u1], false, true, false, 'h1');
  revision.updateItems([u0, a0, u1], 'h1', []);
  view.syncTimeline();

  assert.equal(revision.beginEdit(u1.id), true);
  revision.updateEditText('edited agent turn');
  await flush();
  assert.equal(await revision.submitEdit(), false);
  assert.equal(sent.length, 1);

  // Server delivers rewound transcript [u0, a0] at h2 -> still owns tail!
  model.publishTranscript([u0, a0], false, true, false, 'h2');
  revision.updateItems([u0, a0], 'h2', []);
  view.syncTimeline();
  assert.equal(revision.ownsReplacement(model.target(), 'h2'), true);

  // Case A: transcriptVersion advances mid-dispatch before updateItems -> MUST block POST on Agent session!
  beforeDispatch = async () => {
    model.publishTranscript([u0, a0, makeTurn('displacing', 14, 'user')], false, true, false, 'h2');
  };
  assert.equal(await revision.retryEditSend(), false);
  assert.equal(sent.length, 1, 'mid-dispatch transcriptVersion bump must block POST on Agent session');

  // Case B: updateItems delivers the new owner prompt on the SAME history 'h2' -> MUST fail tail check!
  beforeDispatch = undefined;
  revision.updateItems([u0, a0, makeTurn('displacing', 14, 'user')], 'h2', []);
  view.syncTimeline();
  assert.equal(revision.ownsReplacement(model.target(), 'h2'), false, 'new owner prompt must invalidate session tail');
  assert.equal(view.editRecoveryVisible, true);
  assert.equal(await revision.retryEditSend(), false);
  assert.equal(sent.length, 1, 'displaced session tail must NEVER dispatch stale POST');
});

test('P1-r2#1: reopening a session with send_failed while transcript is still loading must NOT own replacement or POST before transcript anchors', async t => {
  for (const kind of ['session', 'conversation']) {
    const { view, model } = liveConversation(t, kind);
    const row = wire.ResourceRow.from({
      id: 'reopen-loading-' + kind, session_id: 'reopen-loading-' + kind, machine_id: 'machine', manager: 'personal',
      status: 'idle', agent: 'codex', assistant: kind === 'conversation',
      capabilities: { read: true, send: true, rewind: true, edit_in_place: true },
    }, kind);
    model.selected = row;
    model.sessions = [row];
    if (kind === 'conversation') model.conversations = [row];
    model.connected = model.itemsAnchored = model.transcriptHistoryReady = true;
    model.chatHistoryLoading = false;
    model.viewerRole = 'full';
    model.canSend = () => true;
    const feedWindow = new ConversationFeedWindow();
    const feed = { items: [], plans: {}, timeline: kind === 'conversation' ? feedWindow.timeline : undefined, conversationId: row.id, owner: 'personal' };
    view.host.feed = () => feed;
    view.prefetchReplyCatalogPrices = () => {};

    const u0 = makeTurn('u0', 11, 'user');
    let postCount = 0;
    let loadCalls = 0;
    model.loadChat = async () => { loadCalls++; };
    model.repository = {
      async call(path, _method = 'GET', _body = {}, _op = '', admit) {
        if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
        if (path.endsWith('/rewind')) {
          // Exact Astra repro: rewind returns no history & no branch_group_id on single-turn session.
          return { prompt: 'u0', restore: 'conversation', input_cleared: true, code_restored: false };
        }
        if (path.endsWith('/messages')) {
          postCount++;
          throw new HttpFailure(409, 'not_available');
        }
        throw new Error('unexpected route: ' + path);
      },
    };
    if (kind === 'conversation') {
      feedWindow.acceptPage({ clearFloorSeq: 1, clearFloorAt: '2026-12-01T12:20:00Z' },
        model.repository, model.target(), [], feedWindow.intent);
    }

    let revision = new SessionRevision();
    view.host.revisions = () => revision;
    revision.open(model, row, [u0], true, 'h1', []);
    await flush();
    model.publishTranscript([u0], false, true, false, 'h1');
    revision.updateItems([u0], 'h1', []);
    view.syncTimeline();

    assert.equal(revision.beginEdit(u0.id), true);
    revision.updateEditText('edited while single turn');
    await flush();
    assert.equal(await revision.submitEdit(), false);
    assert.equal(postCount, 1);

    // Server tail gets displaced by a new owner prompt
    const displaced = [makeTurn('new', 12, 'user')];
    model.publishTranscript(displaced, false, true, false, 'h2');
    revision.updateItems(displaced, 'h2', []);
    view.syncTimeline();
    assert.equal(revision.ownsReplacement(model.target(), 'h2'), false);

    // Reopen session BEFORE transcript/history finishes loading (empty placeholder!)
    revision.hide();
    model.generation++;
    model.transcriptHistoryReady = false;
    model.itemsAnchored = false;
    model.chatHistoryLoading = true;
    revision = new SessionRevision();
    revision.open(model, row, [], true, '', []);
    await flush();
    model.publishTranscript([], false, false, false, '');
    revision.updateItems([], '', []);
    view.syncTimeline();

    assert.equal(revision.editState, 'send_failed');
    assert.equal(revision.ownsReplacement(model.target(), ''), false, kind + ': unanchored loading reopen must NEVER own replacement');
    assert.ok(!view.lines.some(line => line.id.startsWith('message:edit-pending:')), kind + ': must NOT synthesize edit-pending bubble while loading');
    assert.equal(view.editRecoveryVisible, true, kind + ': off-row recovery must be shown instead of synthetic send row');

    // Tapping retry_send via real Conversation.ets handler OR calling retryEditSend directly MUST NOT POST!
    const retryCb = extractEditControlCallback('retry_send', view, () => revision);
    retryCb();
    await flush();
    assert.equal(loadCalls, 1, kind + ': off-row tap during loading should only refresh');
    assert.equal(postCount, 1, kind + ': off-row tap during loading must NEVER fire POST /messages');
    assert.equal(await revision.retryEditSend(), false, kind + ': direct retryEditSend during loading must be blocked');
    assert.equal(postCount, 1, kind + ': direct retryEditSend during loading must NEVER fire POST /messages');

    // Once real displaced transcript finishes loading, POST stays blocked!
    model.transcriptHistoryReady = true;
    model.itemsAnchored = true;
    model.chatHistoryLoading = false;
    model.publishTranscript(displaced, false, true, false, 'h2');
    revision.updateItems(displaced, 'h2', []);
    view.syncTimeline();
    assert.equal(revision.ownsReplacement(model.target(), 'h2'), false);
    assert.equal(await revision.retryEditSend(), false);
    assert.equal(postCount, 1, kind + ': displaced transcript after load must still block POST /messages');
    revision.hide();
  }
});

test('P1-r3#1: same-screen retry after definitive send failure never reuses initial admitted snapshot or bypasses loading/anchoring', async t => {
  for (const kind of ['session', 'conversation']) {
    const { view, model } = liveConversation(t, kind);
    const row = wire.ResourceRow.from({
      id: 'same-screen-retry-' + kind, session_id: 'same-screen-retry-' + kind, machine_id: 'machine', manager: 'personal',
      status: 'idle', agent: 'codex', assistant: kind === 'conversation',
      capabilities: { read: true, send: true, rewind: true, edit_in_place: true },
    }, kind);
    model.selected = row;
    model.sessions = [row];
    if (kind === 'conversation') model.conversations = [row];
    model.connected = model.itemsAnchored = model.transcriptHistoryReady = true;
    model.chatHistoryLoading = false;
    model.viewerRole = 'full';
    model.canSend = () => true;
    const feedWindow = new ConversationFeedWindow();
    const feed = { items: [], plans: {}, timeline: kind === 'conversation' ? feedWindow.timeline : undefined, conversationId: row.id, owner: 'personal' };
    view.host.feed = () => feed;
    view.prefetchReplyCatalogPrices = () => {};

    const u0 = makeTurn('u0', 11, 'user');
    let postCount = 0;
    let failSend = true;
    model.repository = {
      async call(path, _method = 'GET', _body = {}, _op = '', admit) {
        if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
        if (path.endsWith('/rewind')) {
          return { history: 'h2', prompt: 'u0', restore: 'conversation', input_cleared: true, code_restored: false };
        }
        if (path.endsWith('/messages')) {
          postCount++;
          if (failSend) throw new HttpFailure(503, 'offline');
          return { ok: true };
        }
        throw new Error('unexpected route: ' + path);
      },
    };
    if (kind === 'conversation') {
      feedWindow.acceptPage({ clearFloorSeq: 1, clearFloorAt: '2026-12-01T12:20:00Z' },
        model.repository, model.target(), [], feedWindow.intent);
    }

    const revision = new SessionRevision();
    view.host.revisions = () => revision;
    revision.open(model, row, [u0], true, 'h1', []);
    t.after(() => revision.hide());
    await flush();
    model.publishTranscript([u0], false, true, false, 'h1');
    revision.updateItems([u0], 'h1', []);
    view.syncTimeline();

    assert.equal(revision.beginEdit(u0.id), true);
    revision.updateEditText('same-screen edit');
    await flush();
    // Initial post-rewind dispatch fires /rewind + 1st /messages (definitive 503 failure), WITHOUT updateItems yet.
    assert.equal(await revision.submitEdit(), false);
    assert.equal(revision.editState, 'send_failed');
    assert.equal(postCount, 1);

    // Case A: reload starts on the same screen BEFORE transcriptVersion advances!
    model.chatHistoryLoading = true;
    model.itemsAnchored = false;
    model.transcriptHistoryReady = false;
    view.syncTimeline();
    assert.equal(revision.ownsReplacement(model.target(), 'h2'), false, kind + ': loading same-screen retry must NOT own replacement');
    assert.equal(view.editRecoveryVisible, true);
    failSend = false;
    assert.equal(await revision.retryEditSend(), false, kind + ': loading same-screen retry must NEVER POST');
    assert.equal(postCount, 1);

    // Case B: even when loading flips false, pre-rewind items [u0] (unverified tail) cannot reuse initial admittedSnapshot!
    model.chatHistoryLoading = false;
    model.itemsAnchored = true;
    model.transcriptHistoryReady = true;
    assert.equal(revision.ownsReplacement(model.target(), 'h2'), false, kind + ': unverified pre-rewind items must NOT pass same-screen retry');
    assert.equal(await revision.retryEditSend(), false, kind + ': pre-rewind items must NEVER bypass tail validation on retry');
    assert.equal(postCount, 1);

    // Case C: once anchored post-rewind transcript [] arrives, same-screen retry succeeds cleanly!
    model.publishTranscript([], false, true, false, 'h2');
    revision.updateItems([], 'h2', []);
    view.syncTimeline();
    assert.equal(revision.ownsReplacement(model.target(), 'h2'), true);
    assert.equal(await revision.retryEditSend(), true);
    assert.equal(postCount, 2);
    assert.equal(revision.editState, 'idle');
  }
});

test('REVIEW.md 64-seed randomized interleaving model: inline-edit recovery across BOTH conversation and ordinary Agent session rows', async t => {
  const SEEDS = 64;
  const STEPS_PER_SEED = 38;

  function makeCounters() {
    return {
      reconnectDuringEditing: 0,
      reconnectDuringPendingSend: 0,
      reopenWhileLoadingBlockedPost: 0,
      permanentlyMissingPromptRecoveredViaOffRowCancel: 0,
      uncertainRewindReceiptChecked: 0,
      uncertainRewindReceiptMissingBranchGroupCompleted: 0,
      neutralTurnKeptTailLive: 0,
      ownerPromptDisplacedTailBlockedPost: 0,
      midDispatchDisplacementBlockedPost: 0,
      staleControlLeaseRejected: 0,
      rewindPointBlockedDuringEdit: 0,
      completedEdits: 0,
      rejectedRewindsPreservedDraft: 0,
      cancelledEdits: 0,
    };
  }
  const byKind = {
    conversation: makeCounters(),
    session: makeCounters(),
  };
  const convOnly = {
    logicalPhysicalDivergenceRebound: 0,
    wrongBranchProofRejected: 0,
  };

  let staleRetryLeaks = 0;
  let duplicateRewindAfterCommit = 0;
  let droppedRecoverableEdits = 0;
  let composerMutations = 0;
  let rewindPointRaceLeaks = 0;
  let missingPromptWedged = 0;

  for (let seed = 1; seed <= SEEDS; seed++) {
    const kind = seed % 2 === 1 ? 'conversation' : 'session';
    const isConv = kind === 'conversation';
    const counters = byKind[kind];
    const rng = mulberry32(seed * 2654435761);
    const { view, model } = liveConversation(t, kind);
    const row = wire.ResourceRow.from({
      id: kind + '-' + seed,
      session_id: kind + '-' + seed,
      machine_id: 'machine',
      manager: 'personal',
      status: 'idle',
      agent: isConv ? 'claude' : 'codex',
      assistant: isConv,
      clear_floor_seq: 10,
      capabilities: { read: true, send: true, rewind: true, edit_in_place: true, rewind_any_point: true },
    }, kind);
    model.selected = row;
    model.sessions = [row];
    if (isConv) model.conversations = [row];
    model.connected = model.itemsAnchored = model.transcriptHistoryReady = true;
    model.decisionReadyTarget = model.target();
    model.viewerRole = 'full';
    model.features = ['client_ops'];
    model.canSend = () => true;
    const initialComposerDraft = 'separate composer draft #' + seed;
    const initialSourceContext = 'separate context #' + seed;
    const initialDraftRevision = 'composer-rev-' + seed;
    model.draft = initialComposerDraft;
    model.sourceContext = initialSourceContext;
    model.draftRevision = initialDraftRevision;

    const feedWindow = new ConversationFeedWindow();
    const feed = { items: [], plans: {}, timeline: isConv ? feedWindow.timeline : undefined, conversationId: row.id, owner: 'personal' };
    view.host.feed = () => feed;
    view.prefetchReplyCatalogPrices = () => {};

    let seqCounter = 11;
    let historyRev = 1;
    let currentHistory = isConv ? 'logical:h1' : 'h1';
    let serverItems = [
      makeTurn('u0', seqCounter++, 'user'),
      makeTurn('a0', seqCounter++, 'assistant'),
      makeTurn('u1', seqCounter++, 'user'),
      makeTurn('a1', seqCounter++, 'assistant'),
    ];
    let serverBranches = [];

    const oracle = {
      phase: 'idle', // 'idle' | 'editing' | 'rewinding_unknown' | 'ready'
      targetItemId: '',
      anchorItemId: '',
      draftText: '',
      expectedHistory: '',
      groupId: '',
      branchId: '',
      rewindCommittedForEdit: false,
      activeMessageId: '',
      receiptOmittedGroup: false,
      ops: new Map(),
    };

    let revision;
    view.host.revisions = () => revision;

    let nextRewindMode = 'ok_send_409';
    let nextSendMode = 'fail_409';
    let midDispatchHook = null;
    let opCounter = 0;
    const networkLog = [];

    function oracleMayDispatchNow() {
      if (oracle.phase !== 'ready') return false;
      if (oracle.expectedHistory && oracle.expectedHistory !== currentHistory) {
        if (!isConv || oracle.expectedHistory.startsWith('logical:') || !currentHistory.startsWith('logical:')) return false;
        const liveBranches = oracleActiveBranches(serverItems, serverBranches);
        const matched = liveBranches.some(b =>
          b.kind === 'edit' && b.group_id === oracle.groupId && b.branch_id === oracle.branchId);
        if (!matched) return false;
      }
      return oracleAnchorMatchesTail(serverItems, oracle.anchorItemId);
    }

    const repo = {
      async call(path, method = 'GET', body = {}, op = '', admit) {
        if (path.endsWith('/messages') && midDispatchHook) {
          const hook = midDispatchHook;
          midDispatchHook = null;
          await hook();
        }
        if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
        networkLog.push({ path, method, op, body: structuredClone(body) });

        if (path.endsWith('/rewind')) {
          if (body.reason !== 'edit') {
            if (oracle.phase !== 'idle') rewindPointRaceLeaks++;
            return { history: currentHistory, restore: body.restore || 'conversation', input_cleared: false };
          }
          if (oracle.rewindCommittedForEdit) duplicateRewindAfterCommit++;
          if (nextRewindMode === 'fail_409') {
            oracle.ops.set(op, { kind: 'rewind', state: 'failed' });
            throw new HttpFailure(409, 'session_revision_mismatch');
          }
          const cutIdx = serverItems.findIndex(it => it.id === body.target_item_id);
          if (cutIdx >= 0) serverItems = serverItems.slice(0, cutIdx);
          historyRev++;
          currentHistory = isConv ? ('logical:h' + historyRev) : ('h' + historyRev);
          const omitGroup = nextRewindMode === 'uncertain_commit_no_group' || nextRewindMode === 'ok_no_history_send_409';
          const omitHistory = nextRewindMode === 'ok_no_history_send_409';
          const groupId = omitGroup ? '' : ('grp-' + seed + '-' + (++opCounter));
          const branchId = omitGroup ? '' : ('br-' + seed + '-' + opCounter);
          const anchor = serverItems.length > 0 ? serverItems[serverItems.length - 1].id : '';
          const physicalReceipt = isConv && !omitGroup && nextRewindMode !== 'ok_logical_send_409' && nextRewindMode !== 'ok_logical_send_ok';
          const receiptHistory = omitHistory ? '' : (physicalReceipt ? ('physical:r' + historyRev) : currentHistory);
          const replyBody = {
            restore: 'conversation',
            input_cleared: true,
            first_message: serverItems.length === 0,
            prompt: body.prompt,
          };
          if (receiptHistory) replyBody.history = receiptHistory;
          if (groupId) {
            replyBody.branch_id = branchId;
            replyBody.branch_group_id = groupId;
          }
          oracle.rewindCommittedForEdit = true;
          oracle.groupId = groupId;
          oracle.branchId = branchId;
          oracle.expectedHistory = receiptHistory;
          oracle.anchorItemId = anchor;
          oracle.receiptOmittedGroup = omitGroup;
          oracle.ops.set(op, { kind: 'rewind', state: 'done', replyBody });

          if (nextRewindMode === 'uncertain_commit' || nextRewindMode === 'uncertain_commit_no_group') {
            oracle.phase = 'rewinding_unknown';
            throw new HttpFailure(0, 'lost_rewind_response', true);
          }
          oracle.phase = 'ready';
          if (isConv && groupId && rng() < 0.5) {
            serverBranches = [{ branch_id: branchId, group_id: groupId, anchor_item_id: anchor, source: 'hub', kind: 'edit', item_count: 1 }];
            publishTranscript(true);
          } else {
            serverBranches = [];
            publishTranscript(true);
          }
          return replyBody;
        }

        if (path.endsWith('/messages')) {
          if (!oracleMayDispatchNow()) staleRetryLeaks++;
          if (oracle.activeMessageId && op !== oracle.activeMessageId) staleRetryLeaks++;
          oracle.activeMessageId = op;
          if (nextSendMode === 'fail_409') throw new HttpFailure(409, 'not_available');
          const newUser = makeTurn('u_ed_' + (++opCounter), seqCounter++, 'user');
          newUser.text = body.text;
          serverItems = serverItems.concat([newUser, makeTurn('a_ed_' + opCounter, seqCounter++, 'assistant')]);
          serverBranches = [];
          oracle.phase = 'idle';
          oracle.targetItemId = '';
          oracle.anchorItemId = '';
          oracle.draftText = '';
          oracle.expectedHistory = '';
          oracle.groupId = '';
          oracle.branchId = '';
          oracle.rewindCommittedForEdit = false;
          oracle.activeMessageId = '';
          oracle.receiptOmittedGroup = false;
          counters.completedEdits++;
          publishTranscript(true);
          return { ok: true };
        }

        if (path.startsWith('/api/v1/ops/')) {
          const opId = decodeURIComponent(path.slice('/api/v1/ops/'.length));
          const rec = oracle.ops.get(opId);
          if (!rec) return { id: opId, kind: 'rewind', state: 'pending' };
          const base = {
            id: opId,
            kind: rec.kind,
            state: rec.state,
            target: { path: '/api/v1/sessions/' + row.machine + '/' + row.id + (rec.kind === 'rewind' ? '/rewind' : '/messages') },
          };
          if (rec.replyBody) {
            base.result = { body: Buffer.from(JSON.stringify(rec.replyBody), 'utf8').toString('base64') };
          }
          return base;
        }
        throw new Error('unexpected route: ' + path);
      },
      async requestDirect() {
        return { target_item_id: '', restore: 'preview' };
      },
    };
    model.repository = repo;
    model.loadChat = async () => { publishTranscript(true); };
    if (isConv) {
      assert.ok(feedWindow.acceptPage({ clearFloorSeq: 10, clearFloorAt: '2026-12-01T12:20:00Z' },
        repo, model.target(), [], feedWindow.intent));
    }

    function publishTranscript(syncRevision = true) {
      model.publishTranscript(serverItems, false, true, false, currentHistory);
      if (syncRevision && revision && revision.isCurrent()) {
        revision.updateItems(serverItems, currentHistory, serverBranches);
        view.syncTimeline();
      }
    }

    async function mountFresh(items = serverItems, hist = currentHistory, branches = serverBranches, ready = true) {
      revision?.hide();
      model.generation++;
      model.transcriptHistoryReady = ready;
      model.itemsAnchored = ready;
      model.chatHistoryLoading = !ready;
      revision = new SessionRevision();
      revision.open(model, row, items, true, hist, branches);
      await flush();
      model.publishTranscript(items, false, ready, false, hist);
      revision.updateItems(items, hist, branches);
      view.syncTimeline();
    }

    await mountFresh();
    t.after(() => revision?.hide());

    for (let step = 0; step < STEPS_PER_SEED; step++) {
      if (model.draft !== initialComposerDraft || model.sourceContext !== initialSourceContext || model.draftRevision !== initialDraftRevision) {
        composerMutations++;
      }

      if (revision.editState !== 'idle' && rng() < 0.25) {
        const targetId = serverItems[0]?.id || 'u0';
        const rp = await revision.rewindToPoint(targetId);
        if (rp.error !== 'pending_action') rewindPointRaceLeaks++;
        else counters.rewindPointBlockedDuringEdit++;
      }

      if (oracle.phase === 'idle') {
        const editableUsers = serverItems.filter(it => oracleIsOwnerPrompt(it));
        if (editableUsers.length === 0) {
          serverItems = [makeTurn('u_seed_' + (++opCounter), seqCounter++, 'user'), makeTurn('a_seed_' + opCounter, seqCounter++, 'assistant')];
          publishTranscript(true);
        }
        const target = pick(rng, serverItems.filter(it => oracleIsOwnerPrompt(it)));
        const ok = revision.beginEdit(target.id);
        assert.equal(ok, true, `seed ${seed} (${kind}) step ${step}: beginEdit failed (editState=${revision.editState}, rewindState=${revision.rewindState})`);
        const text = 'edited-s' + seed + '-st' + step + (rng() < 0.3 ? ' 中文🚀' : '');
        revision.updateEditText(text);
        await flush();
        oracle.phase = 'editing';
        oracle.targetItemId = target.id;
        oracle.draftText = text;
        oracle.rewindCommittedForEdit = false;
        oracle.activeMessageId = '';
        continue;
      }

      if (oracle.phase === 'editing') {
        const roll = rng();
        if (roll < 0.20) {
          const text = 'draft-v' + seed + '-' + step;
          revision.updateEditText(text);
          await flush();
          oracle.draftText = text;
        } else if (roll < 0.36) {
          // Permanently remove the original prompt WITHOUT repopulating it!
          // Must surface off-row recovery controls and escape cleanly via Cancel, unblocking subsequent edits!
          serverItems = serverItems.filter(it => it.id !== oracle.targetItemId);
          if (!serverItems.some(it => oracleIsOwnerPrompt(it))) {
            serverItems = [makeTurn('u_surv_' + (++opCounter), seqCounter++, 'user')];
          }
          historyRev++;
          currentHistory = isConv ? ('logical:h' + historyRev) : ('h' + historyRev);
          await mountFresh(serverItems, currentHistory, [], true);
          if (revision.editSourceState !== 'failed' || !view.editRecoveryVisible || !view.displaysEditControls(undefined)) {
            missingPromptWedged++;
          } else {
            // Escape via real Conversation.ets Cancel callback
            const cancelCb = extractEditControlCallback('send_failed.cancel', view, () => revision);
            cancelCb();
            await flush();
            view.syncTimeline();
            if (revision.editState !== 'idle' || view.editRecoveryVisible) {
              missingPromptWedged++;
            } else {
              oracle.phase = 'idle';
              oracle.draftText = '';
              oracle.targetItemId = '';
              counters.permanentlyMissingPromptRecoveredViaOffRowCancel++;
            }
          }
        } else if (roll < 0.54) {
          // Reconnect mid-edit (sometimes unhydrated first, then transcript arrives)
          const lateTranscript = rng() < 0.4;
          await mountFresh(lateTranscript ? [] : serverItems, lateTranscript ? '' : currentHistory, serverBranches, !lateTranscript);
          if (lateTranscript) {
            model.transcriptHistoryReady = true;
            model.itemsAnchored = true;
            model.chatHistoryLoading = false;
            publishTranscript(true);
          }
          if (revision.editState !== 'editing' || revision.editText !== oracle.draftText) {
            droppedRecoverableEdits++;
          }
          if (revision.editBranchChanged) revision.acknowledgeEditBranchChange();
          counters.reconnectDuringEditing++;
        } else if (roll < 0.88) {
          if (revision.editBranchChanged) revision.acknowledgeEditBranchChange();
          nextRewindMode = pick(rng, [
            'fail_409', 'uncertain_commit', 'uncertain_commit_no_group',
            'ok_no_history_send_409', 'ok_send_409', 'ok_logical_send_409', 'ok_logical_send_ok'
          ]);
          nextSendMode = nextRewindMode === 'ok_logical_send_ok' ? 'ok' : 'fail_409';
          const ok = await revision.submitEdit();
          if (nextRewindMode === 'fail_409') {
            assert.equal(ok, false);
            assert.equal(revision.editState, 'editing');
            assert.equal(revision.editText, oracle.draftText);
            counters.rejectedRewindsPreservedDraft++;
          } else if (nextRewindMode === 'uncertain_commit' || nextRewindMode === 'uncertain_commit_no_group') {
            assert.equal(ok, false);
            assert.equal(revision.editState, 'send_failed');
            assert.equal(revision.editCheckNeeded, true);
          } else if (nextRewindMode === 'ok_logical_send_ok') {
            assert.equal(ok, true);
            assert.equal(revision.editState, 'idle');
          } else {
            assert.equal(ok, false);
            assert.equal(revision.editState, 'send_failed');
          }
          view.syncTimeline();
        } else {
          revision.cancelEdit();
          await flush();
          oracle.phase = 'idle';
          oracle.draftText = '';
          counters.cancelledEdits++;
          view.syncTimeline();
        }
        continue;
      }

      if (oracle.phase === 'rewinding_unknown') {
        if (rng() < 0.4) {
          await mountFresh();
          if (revision.editState !== 'send_failed' || !revision.editCheckNeeded || revision.editText !== oracle.draftText) {
            droppedRecoverableEdits++;
          }
          counters.reconnectDuringPendingSend++;
        }
        const beforePosts = networkLog.filter(r => r.method === 'POST').length;
        await revision.retryEditSend();
        const afterPosts = networkLog.filter(r => r.method === 'POST').length;
        assert.equal(afterPosts, beforePosts, 'status check must NEVER issue a POST');
        assert.equal(revision.editState, 'send_failed');
        assert.equal(revision.editCheckNeeded, false, 'resolved rewind receipt must clear editCheckNeeded (even without branch_group_id)');
        assert.equal(revision.rewindState, 'done');
        oracle.phase = 'ready';
        counters.uncertainRewindReceiptChecked++;
        if (oracle.receiptOmittedGroup) counters.uncertainRewindReceiptMissingBranchGroupCompleted++;
        // Deliver rewound transcript so tail matches server
        publishTranscript(true);
        continue;
      }

      // oracle.phase === 'ready' (send_failed recovery state)
      const roll = rng();
      if (roll < 0.14) {
        // Reopen while transcript is STILL loading (empty unanchored placeholder) -> MUST NOT own replacement or POST!
        await mountFresh([], '', [], false);
        const beforeMsgs = networkLog.filter(r => r.path.endsWith('/messages')).length;
        if (revision.ownsReplacement(model.target(), '') || view.lines.some(l => l.id.startsWith('message:edit-pending:'))) {
          staleRetryLeaks++;
        }
        const okDuringLoad = await revision.retryEditSend();
        const afterMsgs = networkLog.filter(r => r.path.endsWith('/messages')).length;
        if (okDuringLoad || afterMsgs !== beforeMsgs) {
          staleRetryLeaks++;
        } else {
          counters.reopenWhileLoadingBlockedPost++;
        }
        // Finish loading real server state
        model.transcriptHistoryReady = true;
        model.itemsAnchored = true;
        model.chatHistoryLoading = false;
        publishTranscript(true);
      } else if (roll < 0.24) {
        await mountFresh();
        if (revision.editState !== 'send_failed' || revision.editText !== oracle.draftText) {
          droppedRecoverableEdits++;
        }
        counters.reconnectDuringPendingSend++;
      } else if (isConv && roll < 0.34 && oracle.groupId) {
        serverBranches = [{
          branch_id: oracle.branchId,
          group_id: oracle.groupId,
          anchor_item_id: oracle.anchorItemId,
          source: 'hub',
          kind: 'edit',
          item_count: 1,
        }];
        publishTranscript(true);
        const expectedOwn = oracleMayDispatchNow();
        assert.equal(revision.ownsReplacement(model.target(), currentHistory), expectedOwn);
        if (expectedOwn && oracle.expectedHistory !== currentHistory) {
          convOnly.logicalPhysicalDivergenceRebound++;
        }
      } else if (isConv && roll < 0.42 && oracle.groupId) {
        const wrong = rng() < 0.5
          ? { branch_id: oracle.branchId, group_id: 'wrong-grp', anchor_item_id: oracle.anchorItemId, source: 'hub', kind: 'edit', item_count: 1 }
          : { branch_id: 'wrong-br', group_id: oracle.groupId, anchor_item_id: oracle.anchorItemId, source: 'hub', kind: 'edit', item_count: 1 };
        serverBranches = [wrong];
        publishTranscript(true);
        if (oracle.expectedHistory !== currentHistory) {
          assert.equal(revision.ownsReplacement(model.target(), currentHistory), false);
          convOnly.wrongBranchProofRejected++;
        }
      } else if (roll < 0.52) {
        const neutralKind = pick(rng, [
          { kind: 'tool_result', role: 'user', tool_use_id: 't1' },
          { kind: 'text', role: 'assistant' },
          { kind: 'text', role: 'user', wake: true },
          { kind: 'text', role: 'user', queued: true },
          { kind: 'text', role: 'user', from: 'helper' },
          { kind: 'text', role: 'user', task: {} },
          { kind: 'text', role: 'user', source: { kind: 'supervision' } },
          { kind: 'text', role: 'user', injected: {} },
        ]);
        const wasOwned = oracleMayDispatchNow();
        serverItems = serverItems.concat([{ ...makeTurn('n_' + (++opCounter), seqCounter++, neutralKind.role), ...neutralKind }]);
        publishTranscript(true);
        const nowOwned = oracleMayDispatchNow();
        assert.equal(revision.ownsReplacement(model.target(), currentHistory), nowOwned);
        if (wasOwned && nowOwned) counters.neutralTurnKeptTailLive++;
      } else if (roll < 0.72) {
        const staleLease = view.editControlKey();
        const midDispatch = rng() < 0.45 && oracleMayDispatchNow();
        if (midDispatch) {
          const beforeMsgs = networkLog.filter(r => r.path.endsWith('/messages')).length;
          midDispatchHook = async () => {
            serverItems = serverItems.concat([makeTurn('disp_' + (++opCounter), seqCounter++, 'user')]);
            publishTranscript(false);
          };
          nextSendMode = 'ok';
          await revision.retryEditSend();
          const afterMsgs = networkLog.filter(r => r.path.endsWith('/messages')).length;
          assert.equal(afterMsgs, beforeMsgs, kind + ': mid-dispatch tail displacement MUST block POST');
          publishTranscript(true);
          counters.midDispatchDisplacementBlockedPost++;
        } else {
          serverItems = serverItems.concat([makeTurn('disp_' + (++opCounter), seqCounter++, 'user')]);
          publishTranscript(true);
          assert.equal(revision.ownsReplacement(model.target(), currentHistory), false);
          if (staleLease && !view.acceptsEditControl(revision, staleLease)) {
            counters.staleControlLeaseRejected++;
          }
          const beforeMsgs = networkLog.filter(r => r.path.endsWith('/messages')).length;
          nextSendMode = 'ok';
          await revision.retryEditSend();
          const afterMsgs = networkLog.filter(r => r.path.endsWith('/messages')).length;
          assert.equal(afterMsgs, beforeMsgs, kind + ': displaced tail retry MUST block POST');
          counters.ownerPromptDisplacedTailBlockedPost++;
        }
      } else if (roll < 0.88) {
        const expectedOwn = oracleMayDispatchNow();
        const staleLease = view.editControlKey();
        nextSendMode = rng() < 0.7 ? 'ok' : 'fail_409';
        const beforeMsgs = networkLog.filter(r => r.path.endsWith('/messages')).length;
        const ok = await revision.retryEditSend();
        const afterMsgs = networkLog.filter(r => r.path.endsWith('/messages')).length;
        if (!expectedOwn) {
          assert.equal(ok, false);
          assert.equal(afterMsgs, beforeMsgs);
        } else {
          assert.equal(afterMsgs, beforeMsgs + 1);
          assert.equal(ok, nextSendMode === 'ok');
          if (staleLease && view.acceptsEditControl(revision, staleLease) === false) {
            counters.staleControlLeaseRejected++;
          }
        }
        view.syncTimeline();
      } else {
        revision.cancelEdit();
        await flush();
        oracle.phase = 'idle';
        oracle.draftText = '';
        oracle.rewindCommittedForEdit = false;
        oracle.activeMessageId = '';
        counters.cancelledEdits++;
        view.syncTimeline();
      }
    }
  }

  assert.equal(staleRetryLeaks, 0, 'ZERO stale edit retry POST leaks allowed');
  assert.equal(duplicateRewindAfterCommit, 0, 'ZERO duplicate rewind POSTs after commit allowed');
  assert.equal(droppedRecoverableEdits, 0, 'ZERO dropped recoverable edits allowed');
  assert.equal(composerMutations, 0, 'ZERO bottom composer mutations allowed');
  assert.equal(rewindPointRaceLeaks, 0, 'ZERO rewindToPoint race leaks during active edit allowed');
  assert.equal(missingPromptWedged, 0, 'ZERO permanently missing prompt wedges allowed');

  // Independent non-vacuity assertions for BOTH conversation AND ordinary Agent session rows!
  for (const kind of ['conversation', 'session']) {
    for (const [name, count] of Object.entries(byKind[kind])) {
      assert.ok(count > 0, `non-vacuity failed for ${kind}: coverage counter '${name}' was 0`);
    }
  }
  for (const [name, count] of Object.entries(convOnly)) {
    assert.ok(count > 0, `non-vacuity failed for conversation: coverage counter '${name}' was 0`);
  }
});

test('REVIEW.md 64-seed randomized interleaving model: real runConversationComposerDrop across draftLoading, busy/queueRecoveryPending, ambiguous edits & moving revisions', t => {
  const SEEDS = 64;
  const STEPS_PER_SEED = 48;
  const MAX_BYTES = 160;
  const { api, notices } = createRealDropControllerApi(MAX_BYTES);

  const counters = {
    acceptedStructuredDrops: 0,
    utf8CapacityRejections: 0,
    duplicateRejections: 0,
    cleanChipRemovalsPreservingIdenticalText: 0,
    overlappingEditsRelinquishedChip: 0,
    ambiguousPrefixEditsRelinquishedChip: 0,
    ownerSwitchesInvalidatedChips: 0,
    draftLoadingBlockedRealControllerDrops: 0,
    busyMixedDropsPreservedErrorToastAndFailed: 0,
    queueRecoveryMixedDropsPreservedErrorToastAndFailed: 0,
    survivingSpansShiftedByEdits: 0,
  };

  let corruptedDropSpans = 0;
  let staleOwnerLeaks = 0;
  let draftLoadingLeaks = 0;
  let mixedDropToastOverwriteLeaks = 0;

  const refCatalog = [
    { kind: 'code_file', path: 'a', label: 'a' },
    { kind: 'code_file', path: 'src/app.ts', label: 'app.ts' },
    { kind: 'meeting_item', id: 'm1', title: 'Design Sync' },
    { kind: 'todo_item', id: 't1', title: '修复测试' },
    { kind: 'inbox_item', id: 'i1', title: '评审 🚀' },
  ];

  for (let seed = 1; seed <= SEEDS; seed++) {
    const rng = mulberry32(seed * 2246822519);
    const model = new ClientModel();
    model.useDemo();
    model.demo = false;
    t.after(() => stopClientTimers(model));
    model.draft = '';
    model.draftLoading = false;
    let pairingRev = 0;
    model.pairingRevision = () => pairingRev;
    let targetId = 'chat-a';
    model.target = () => targetId;

    const ownerOf = () => JSON.stringify([model.target(), model.pairingRevision()]);
    const attachments = {
      busy: false,
      queueRecoveryPending: false,
      addCalls: 0,
      addDroppedUris: async (uris) => { attachments.addCalls++; return uris.length; },
    };
    const host = {
      model,
      attachments,
      canAcceptDrop: true,
      selection: new drop.ComposerDropSelection(ownerOf(), ''),
      publish: next => { host.selection = next; },
    };

    function invokeRealDrop(records) {
      notices.length = 0;
      let status;
      api.runConversationComposerDrop(host, {
        getData: () => records,
        setResult: s => { status = s; },
      });
      return { status, notices: notices.slice() };
    }

    // Independent oracle tracks exact spans using true edit coordinates.
    let oracleOwner = ownerOf();
    let oracleSpans = []; // [{ item, offset, inserted }]

    function assertSelectionMatchesText() {
      if (utf8Bytes(model.draft) > MAX_BYTES) corruptedDropSpans++;
      host.selection = host.selection.current(ownerOf(), model.draft);
      if (oracleOwner !== ownerOf()) {
        if (host.selection.chips.length !== 0) staleOwnerLeaks++;
        oracleOwner = ownerOf();
        oracleSpans = [];
      }
      for (const chip of host.selection.chips) {
        const match = oracleSpans.find(s => s.item === chip);
        if (!match || model.draft.slice(match.offset, match.offset + match.inserted.length) !== match.inserted) {
          corruptedDropSpans++;
        }
      }
    }

    for (let step = 0; step < STEPS_PER_SEED; step++) {
      const roll = rng();

      if (roll < 0.08) {
        model.draftLoading = !model.draftLoading;
        continue;
      }

      if (roll < 0.16) {
        if (rng() < 0.5) targetId = targetId === 'chat-a' ? 'chat-b' : 'chat-a';
        else pairingRev++;
        const prevCount = host.selection.chips.length;
        host.selection = host.selection.current(ownerOf(), model.draft);
        oracleOwner = ownerOf();
        oracleSpans = [];
        if (host.selection.chips.length !== 0) staleOwnerLeaks++;
        else if (prevCount > 0) counters.ownerSwitchesInvalidatedChips++;
        continue;
      }

      if (roll < 0.30) {
        // Mixed text + URI drop under busy OR queueRecoveryPending via REAL runConversationComposerDrop!
        if (model.draftLoading) {
          const beforeDraft = model.draft, beforeChips = host.selection.chips.length, beforeCalls = attachments.addCalls;
          const res = invokeRealDrop([{ kind: 'text', text: 'note' }, { kind: 'uri', uri: 'file:///tmp/x.png' }]);
          if (res.status !== 'refused' || model.draft !== beforeDraft || host.selection.chips.length !== beforeChips || attachments.addCalls !== beforeCalls) {
            draftLoadingLeaks++;
          }
          counters.draftLoadingBlockedRealControllerDrops++;
          continue;
        }
        const useBusy = rng() < 0.5;
        attachments.busy = useBusy;
        attachments.queueRecoveryPending = !useBusy;
        const beforeDraft = model.draft;
        const beforeCalls = attachments.addCalls;
        const textNote = 'm' + step;
        const sep = beforeDraft.length > 0 && !/\s$/.test(beforeDraft) ? '\n' : '';
        const canFit = utf8Bytes(beforeDraft) + sep.length + utf8Bytes(textNote) <= MAX_BYTES;
        const expectedDraft = canFit ? beforeDraft + sep + textNote : beforeDraft;
        const res = invokeRealDrop([
          { kind: 'text', text: textNote },
          { kind: 'uri', uri: 'file:///data/item-' + step + '.jpg' },
        ]);
        if (attachments.addCalls !== beforeCalls || res.status !== 'refused' ||
          model.draft !== expectedDraft ||
          res.notices.length === 0 || res.notices.at(-1).level !== 'error' ||
          res.notices.some(n => n.level === 'success')) {
          mixedDropToastOverwriteLeaks++;
        } else if (canFit) {
          assert.equal(model.draft, expectedDraft);
          if (useBusy) counters.busyMixedDropsPreservedErrorToastAndFailed++;
          else counters.queueRecoveryMixedDropsPreservedErrorToastAndFailed++;
        }
        attachments.busy = false;
        attachments.queueRecoveryPending = false;
        assertSelectionMatchesText();
        continue;
      }

      if (roll < 0.54) {
        // Real runConversationComposerDrop with structured ref or multibyte plain text
        const ref = pick(rng, refCatalog);
        const dropText = rng() < 0.8 ? drop.serializeCrossPaneDrop(ref) : ('文字🚀'.repeat(1 + Math.floor(rng() * 14)));
        const beforeDraft = model.draft;
        const beforeChips = host.selection.chips.length;
        const existingKeys = new Set(host.selection.current(ownerOf(), model.draft).chips.map(item => drop.crossPaneDropIdentityKey(item)));
        const norm = drop.normalizeExternalDropToComposer([{ kind: 'text', text: dropText }], existingKeys);
        const expectedApplied = drop.applyComposerDropToDraft(model.draft, norm, MAX_BYTES, existingKeys, utf8Bytes);

        const res = invokeRealDrop([{ kind: 'text', text: dropText }]);
        if (model.draftLoading) {
          if (res.status !== 'refused' || model.draft !== beforeDraft || host.selection.chips.length !== beforeChips) {
            draftLoadingLeaks++;
          }
          counters.draftLoadingBlockedRealControllerDrops++;
          continue;
        }
        if (expectedApplied.capacityRejectedCount > 0) counters.utf8CapacityRejections++;
        if (norm.duplicateExistingCount > 0 || expectedApplied.duplicateStructuredCount > 0) counters.duplicateRejections++;
        const handled = expectedApplied.acceptedStructured.length + expectedApplied.acceptedPlainCount;
        if (handled > 0) {
          let end = beforeDraft.length;
          // Match real accepted items published by host.selection
          const newChips = host.selection.chips.slice(beforeChips);
          for (let i = 0; i < expectedApplied.acceptedStructured.length; i++) {
            const snip = expectedApplied.acceptedSnippets[i];
            const start = model.draft.indexOf(snip, end);
            const after = start + snip.length;
            oracleSpans.push({ item: newChips[i], offset: end, inserted: model.draft.slice(end, after) });
            end = after;
            counters.acceptedStructuredDrops++;
          }
        }
        assertSelectionMatchesText();
        continue;
      }

      if (roll < 0.82) {
        if (model.draftLoading) {
          const beforeDraft = model.draft;
          const res = invokeRealDrop([{ kind: 'text', text: 'blocked' }]);
          if (res.status !== 'refused' || model.draft !== beforeDraft) draftLoadingLeaks++;
          counters.draftLoadingBlockedRealControllerDrops++;
          continue;
        }
        const editRoll = rng();
        if (oracleSpans.length > 0 && editRoll < 0.28) {
          // Ambiguous prefix-colliding paste directly before an existing chip (e.g. 'go @a' -> 'go @abc @a')!
          const targetSpan = oracleSpans[0];
          const prefixPaste = targetSpan.inserted + 'bc';
          if (utf8Bytes(model.draft) + utf8Bytes(prefixPaste) <= MAX_BYTES) {
            const pos = targetSpan.offset;
            const nextDraft = model.draft.slice(0, pos) + prefixPaste + model.draft.slice(pos);
            model.draft = nextDraft;
            // Shift oracle spans strictly after pos
            oracleSpans = oracleSpans.map(s => s.offset >= pos ? { ...s, offset: s.offset + prefixPaste.length } : s);
            host.selection = host.selection.current(ownerOf(), model.draft);
            // The ambiguous span MUST be relinquished (never bound to the prefix inside prefixPaste)!
            if (host.selection.chips.includes(targetSpan.item)) {
              const removed = host.selection.without(targetSpan.item, model.draft, api.stripConversationDroppedSnippet);
              const expectedIfTrueSpan = nextDraft.slice(0, targetSpan.offset + prefixPaste.length) +
                nextDraft.slice(targetSpan.offset + prefixPaste.length + targetSpan.inserted.length);
              if (removed.text !== expectedIfTrueSpan) corruptedDropSpans++;
            } else {
              counters.ambiguousPrefixEditsRelinquishedChip++;
            }
            assertSelectionMatchesText();
            continue;
          }
        }

        const overlap = oracleSpans.length > 0 && editRoll < 0.56;
        let pos, delLen, ins;
        let unambiguousPrefixShift = false;
        if (overlap) {
          const targetSpan = pick(rng, oracleSpans);
          pos = targetSpan.offset + Math.floor(targetSpan.inserted.length / 2);
          delLen = Math.min(2, targetSpan.offset + targetSpan.inserted.length - pos);
          ins = 'X';
        } else {
          const atStart = rng() < 0.5;
          pos = atStart ? 0 : model.draft.length;
          delLen = 0;
          if (rng() < 0.4 && oracleSpans.length > 0) {
            ins = '  ' + drop.formatCrossPaneComposerSnippet(oracleSpans[0].item) + '  ';
          } else if (atStart && oracleSpans.length > 0) {
            // Guaranteed non-colliding prefix insertion at offset 0 (e.g. 'go @a' -> 'note_7 go @a')
            // where every existing live chip MUST survive and shift cleanly!
            ins = 'note_' + step + ' ';
            unambiguousPrefixShift = true;
          } else {
            ins = pick(rng, ['note ', '  中文 ', '\n', ' ok']);
          }
          if (utf8Bytes(model.draft) + utf8Bytes(ins) > MAX_BYTES) continue;
        }

        const prevLiveChips = new Set(host.selection.chips);
        const nextDraft = model.draft.slice(0, pos) + ins + model.draft.slice(pos + delLen);
        const delta = ins.length - delLen;
        const editEnd = pos + delLen;
        const beforeOracleCount = oracleSpans.length;
        const nextOracleSpans = [];
        for (const s of oracleSpans) {
          const sEnd = s.offset + s.inserted.length;
          if (sEnd <= pos) nextOracleSpans.push(s);
          else if (s.offset >= editEnd) {
            nextOracleSpans.push({ ...s, offset: s.offset + delta });
          }
        }
        model.draft = nextDraft;
        oracleSpans = nextOracleSpans;
        host.selection = host.selection.current(ownerOf(), model.draft);
        if (unambiguousPrefixShift) {
          for (const s of oracleSpans) {
            if (!prevLiveChips.has(s.item)) continue;
            // Every previously live chip MUST actually survive in production ComposerDropSelection
            // AND remove its exact shifted span without corrupting the inserted prefix!
            if (!host.selection.chips.includes(s.item)) {
              corruptedDropSpans++;
              continue;
            }
            const probeRemoved = host.selection.without(s.item, model.draft, api.stripConversationDroppedSnippet);
            const expectedRemoved = model.draft.slice(0, s.offset) + model.draft.slice(s.offset + s.inserted.length);
            if (probeRemoved.text !== expectedRemoved) {
              corruptedDropSpans++;
            } else {
              counters.survivingSpansShiftedByEdits++;
            }
          }
        }
        if (overlap && oracleSpans.length < beforeOracleCount && host.selection.chips.length <= oracleSpans.length) {
          counters.overlappingEditsRelinquishedChip++;
        }
        assertSelectionMatchesText();
        continue;
      }

      // Remove an active chip and verify ONLY its inserted span is removed!
      if (host.selection.chips.length > 0 && !model.draftLoading) {
        const chip = pick(rng, host.selection.chips);
        const oracleSpan = oracleSpans.find(s => s.item === chip);
        assert.ok(oracleSpan, 'every live chip must match an oracle span');
        const expectedDraft = model.draft.slice(0, oracleSpan.offset) +
          model.draft.slice(oracleSpan.offset + oracleSpan.inserted.length);
        const hadIdenticalElsewhere = expectedDraft.includes(drop.formatCrossPaneComposerSnippet(chip));
        const next = host.selection.current(ownerOf(), model.draft)
          .without(chip, model.draft, api.stripConversationDroppedSnippet);
        if (next.text !== expectedDraft) corruptedDropSpans++;
        model.draft = next.text;
        host.selection = next;
        oracleSpans = oracleSpans
          .filter(s => s !== oracleSpan)
          .map(s => s.offset < oracleSpan.offset ? s : { ...s, offset: s.offset - oracleSpan.inserted.length });
        if (hadIdenticalElsewhere) counters.cleanChipRemovalsPreservingIdenticalText++;
        assertSelectionMatchesText();
      }
    }
  }

  assert.equal(corruptedDropSpans, 0, 'ZERO corrupted drop spans or UTF-8 overflows allowed');
  assert.equal(staleOwnerLeaks, 0, 'ZERO stale owner chip leaks allowed');
  assert.equal(draftLoadingLeaks, 0, 'ZERO draftLoading leaks allowed');
  assert.equal(mixedDropToastOverwriteLeaks, 0, 'ZERO mixed-drop rejection toast overwrites or false DRAG_SUCCESSFUL leaks allowed');

  for (const [name, count] of Object.entries(counters)) {
    assert.ok(count > 0, `non-vacuity failed: drop coverage counter '${name}' was 0`);
  }
});
