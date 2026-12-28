import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { stopClientTimers, waitForRequest } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { ResourceRow, HubProfile, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { ChatDraftStore } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');
const { formatSharedDraftText } = await import('../entry/src/main/ets/core/XiaoYiRoutes.ts');
const { formatSharedMediaUrisSummary } = await import('../entry/src/main/ets/core/ShareExtensionFlow.ts');
const source = readFileSync(new URL('../entry/src/main/ets/pages/IndexRouteHelpers.ets', import.meta.url), 'utf8');
const action = source.slice(source.indexOf('export async function runIndexApplyShareHandoff('));
const apply = new Function('Wire', 'formatSharedDraftText', 'formatSharedMediaUrisSummary',
  stripTypeScriptTypes(action.replaceAll('export ', '')) + '\nreturn runIndexApplyShareHandoff;')(
  Wire, formatSharedDraftText, formatSharedMediaUrisSummary);

function chat(id, machine = 'desktop', kind = 'conversation') {
  return Object.assign(new ResourceRow(id, id, kind), {
    machine, session: id, state: 'idle', raw: JSON.stringify({ capabilities: { read: true, send: true } })
  });
}

function claim(text, token = 'share-one', destination = {}) {
  const events = [];
  return {
    events, until: Date.now() + 60000,
    envelope: {
      token, mode: 'draft', autoSend: false, targetProfileId: 'studio', targetManagerId: 'personal',
      targetMachineId: '', targetSessionId: '', draftText: text, ...destination
    },
    acknowledge: async () => { events.push('ack'); return true; },
    release: async () => { events.push('release'); return true; }
  };
}

const drain = () => new Promise(resolve => setImmediate(resolve));

async function fixture(t, text = '', options = {}) {
  const owner = new ClientModel(), store = new ChatDraftStore(owner.local);
  t.after(() => stopClientTimers(owner));
  const selected = options.selected || chat('main');
  owner.profile = new HubProfile('studio');
  owner.profile.manager = 'personal';
  owner.mainId = 'main';
  owner.mainMachineId = 'desktop';
  owner.section = options.section ?? 0;
  owner.foreground = true;
  owner.conversations = [chat('main')];
  await owner.select(selected, false);
  owner.chatVisible = options.visible ?? true;
  owner.updateDraft(text);
  await owner.persistDraft();
  owner.cancelDraftTimer();
  const calls = [], stack = owner.chatVisible ? [selected.kind] : [];
  owner.connected = true;
  owner.openMain = async () => { calls.push('openMain'); return owner.conversations[0]; };
  owner.loadChat = async () => {};
  const host = {
    currentModel: () => owner,
    closeDrawerOverlays() {},
    clearStackAndSave() { calls.push('clear'); stack.splice(0); },
    changeSection(section) { calls.push('section-' + section); owner.section = section; owner.chatVisible = false; },
    pushChat(row) { calls.push('push-' + row.id); stack.push(row.kind); owner.chatVisible = true; },
    openRow(row) { calls.push('open-' + row.id); stack.push(row.kind); owner.chatVisible = true; },
    openSpace(space) { calls.push('space-' + space); }
  };
  const handle = async received => {
    assert.equal(owner.receiveShareHandoff(received), true);
    await apply(host, owner.consumePendingShareHandoff());
    await drain();
  };
  return { owner, store, host, handle, calls, stack };
}

test('R27 an already visible main editor receives a durable share without clearing or pushing its route', async t => {
  const { owner, store, stack, calls, handle } = await fixture(t, 'original');
  const share = claim('new paragraph');
  await handle(share);
  assert.deepEqual(share.events, ['ack']);
  assert.equal((await store.read(owner.target())).text, 'original\n\nnew paragraph');
  assert.equal(owner.draft, 'original\n\nnew paragraph');
  assert.deepEqual(stack, ['conversation'], 'the visible conversation must not fall back to the list');
  assert.deepEqual(calls, []);
});

for (const [draft, snippet] of [
  ['client ABC1234 and notes', 'ABC123'],
  ['start\nfirst\nsecond extra', 'first\nsecond'],
  ['attached: invoice', 'invoice']
]) {
  test('R27 only complete shared lines count as duplicates in ' + JSON.stringify(draft), async t => {
    const { owner, store, handle } = await fixture(t, draft);
    const share = claim(snippet);
    await handle(share);
    const merged = draft + '\n\n' + snippet;
    assert.equal(owner.draft, merged, 'a substring cannot stand in for a complete shared paragraph');
    assert.equal((await store.read(owner.target())).text, merged);
    assert.deepEqual(share.events, ['ack']);
    const wholeLine = claim(snippet, 'another-review');
    await handle(wholeLine);
    assert.equal(owner.draft, merged, 'an exact paragraph must not be duplicated');
    assert.deepEqual(wholeLine.events, ['ack']);
    owner.updateDraft('replacement');
    const replay = claim(snippet, wholeLine.envelope.token);
    await handle(replay);
    assert.equal(owner.draft, 'replacement', 'a consumed token cannot reapply after an edit');
    assert.deepEqual(replay.events, ['ack']);
  });
}

test('R27 a hidden but selected main editor is brought back without a second selection', async t => {
  const { owner, handle, calls, stack } = await fixture(t, 'buffer', { visible: false });
  const placement = owner.composerPlacementTarget();
  await handle(claim('new paragraph'));
  assert.deepEqual(calls, ['push-main']);
  assert.deepEqual(stack, ['conversation']);
  assert.equal(owner.composerPlacementTarget(), placement);
  assert.equal(owner.draft, 'buffer\n\nnew paragraph');
});

test('R27 an already visible explicit session is not hidden by switching back to its current section', async t => {
  const selected = chat('session-a', 'desktop', 'session');
  const { owner, handle, calls } = await fixture(t, 'before', { selected, section: 1 });
  const share = claim('append', 'targeted', { targetSessionId: selected.id, targetMachineId: selected.machine });
  await handle(share);
  assert.equal(owner.draft, 'before\n\nappend');
  assert.deepEqual(share.events, ['ack']);
  assert.equal(owner.isForegroundChat(), true);
  assert.deepEqual(calls, []);
});

test('R27 a selected conversation with the main ID on a different machine cannot consume the handoff', async t => {
  const { owner, handle, store } = await fixture(t, 'other machine', { selected: chat('main', 'other-device') });
  const wrongTarget = owner.target(), share = claim('for main');
  await handle(share);
  assert.equal(owner.draft, 'other machine');
  assert.equal((await store.read(wrongTarget)).text, 'other machine');
  assert.deepEqual(share.events, []);
  assert.equal(owner.hasPendingShareDraft(), true);
  await owner.select(chat('main'), false);
  assert.equal(owner.draft, 'for main');
  assert.deepEqual(share.events, ['ack']);
});

test('R27 a visible main draft still loading only applies once its existing read finishes', async t => {
  const { owner, handle, stack, calls } = await fixture(t, 'before');
  owner.draftLoading = true;
  const share = claim('one');
  await handle(share);
  assert.deepEqual(calls, [], 'never restart the chat lookup or pop a loading editor');
  assert.deepEqual(stack, ['conversation']);
  assert.equal(owner.draft, 'before');
  assert.deepEqual(share.events, []);
  owner.draftLoading = false;
  assert.equal(owner.consumePendingShareDraftNow(), true);
  await drain();
  assert.equal(owner.draft, 'before\n\none');
  assert.deepEqual(share.events, ['ack']);
});

test('R27 an over-budget substring is released without acknowledging, navigating or losing the original draft', async t => {
  const original = 'A'.repeat(100000);
  const { owner, handle, calls } = await fixture(t, original);
  const share = claim('AAA');
  await handle(share);
  assert.deepEqual(share.events, ['release']);
  assert.equal(owner.draft, original);
  assert.equal(owner.error, 'chat_attachment_text_too_large');
  assert.deepEqual(calls, []);
});

function delayReceipt(owner) {
  const entered = Promise.withResolvers(), result = Promise.withResolvers();
  const key = 'share-receipt:' + owner.scope(), get = owner.local.get.bind(owner.local);
  owner.local.get = async k => {
    if (k !== key) return get(k);
    owner.local.get = get;
    entered.resolve();
    return result.promise;
  };
  return { entered, result };
}

test('R27 a receipt lookup cannot route or write after a later A to B to A selection', async t => {
  const { owner, handle, calls } = await fixture(t, 'first');
  const gate = delayReceipt(owner), share = claim('late');
  const action = handle(share);
  await waitForRequest(gate.entered.promise, action);
  await owner.select(chat('other'), false);
  await owner.select(chat('main'), false);
  owner.updateDraft('new edit');
  gate.result.resolve('');
  await action;
  assert.deepEqual(share.events, ['release']);
  assert.equal(owner.draft, 'new edit');
  assert.equal(owner.hasPendingShareDraft(), false);
  assert.deepEqual(calls, []);
});

test('R27 late receipt failure cannot replace the new owner error or pop its route', async t => {
  const { owner, host, handle, calls } = await fixture(t, 'first');
  const { owner: replacement } = await fixture(t, 'second');
  const gate = delayReceipt(owner), share = claim('late');
  const action = handle(share);
  await waitForRequest(gate.entered.promise, action);
  replacement.error = 'independent_error';
  host.currentModel = () => replacement;
  gate.result.reject(new Error('disk unavailable'));
  await action;
  assert.equal(replacement.error, 'independent_error');
  assert.equal(replacement.draft, 'second');
  assert.deepEqual(share.events, ['release']);
  assert.deepEqual(calls, []);
});

test('R27 a newer share wins over a superseded receipt read without losing the newer token', async t => {
  const { owner, store, handle } = await fixture(t, 'first');
  const gate = delayReceipt(owner), stale = claim('stale', 'older'), newer = claim('newer', 'newer');
  const action = handle(stale);
  await waitForRequest(gate.entered.promise, action);
  await handle(newer);
  gate.result.resolve('');
  await action;
  assert.deepEqual(stale.events, ['release']);
  assert.deepEqual(newer.events, ['ack']);
  assert.equal(owner.draft, 'first\n\nnewer');
  assert.equal(await store.acceptedShare(owner.scope(), 'newer'), true);
});

test('R27 a later manual selection wins while same-owner target preparation is suspended', async t => {
  const { owner, handle, calls } = await fixture(t, 'original');
  const entered = Promise.withResolvers(), result = Promise.withResolvers();
  owner.prepareShareHandoffTarget = async () => { entered.resolve(); return result.promise; };
  const share = claim('stale');
  const action = handle(share);
  await waitForRequest(entered.promise, action);
  await owner.select(chat('other'), false);
  result.resolve(true);
  await action;
  assert.deepEqual(share.events, ['release']);
  assert.equal(owner.hasPendingShareDraft(), false);
  assert.equal(owner.selected.id, 'other');
  assert.deepEqual(calls, []);
});

test('R27 a late receipt read failure in a new chat on the same model preserves that chat error', async t => {
  const { owner, handle, calls } = await fixture(t, 'first');
  const gate = delayReceipt(owner), share = claim('stale');
  const action = handle(share);
  await waitForRequest(gate.entered.promise, action);
  await owner.select(chat('other'), false);
  owner.error = 'newer_failure';
  gate.result.reject(new Error('read failed'));
  await action;
  assert.equal(owner.error, 'newer_failure');
  assert.deepEqual(share.events, ['release']);
  assert.deepEqual(calls, []);
});

test('R27 an offline Main share from another conversation selects Main, writes Main draft and acknowledges the claim', async t => {
  const other = chat('other');
  const { owner, store, handle, calls } = await fixture(t, 'other draft', { selected: other });
  owner.conversations = [chat('main'), other];
  const otherTarget = owner.target(other);
  const mainTarget = owner.target(owner.conversations[0]);
  await store.save(mainTarget, { text: 'existing main', context: '', revision: 'main-rev' });
  owner.connected = false;
  const share = claim('offline shared note', 'offline-main-token');
  await handle(share);
  assert.equal(owner.selected.id, 'main', 'offline share must select cached Main rather than leaving another chat selected');
  assert.equal(owner.draft, 'existing main\n\noffline shared note');
  assert.equal((await store.read(mainTarget)).text, 'existing main\n\noffline shared note');
  assert.equal((await store.read(otherTarget)).text, 'other draft', 'other conversation draft must stay intact');
  assert.deepEqual(share.events, ['ack'], 'offline Main share claim must be acknowledged once persisted');
  assert.equal(owner.hasPendingShareDraft(), false);
  assert.deepEqual(calls, ['push-main']);
});
