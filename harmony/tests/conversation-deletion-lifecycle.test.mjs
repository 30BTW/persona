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
    if (parent?.endsWith('/ClientModel.ets') && specifier === './TranscriptModel' ||
        /\/(TranscriptModel|InteractionHistory|AssistantFeed|AssistantFeedActions|AssistantPlanController|AssistantTodoController|BriefRowActions|AssistantReceipt|TaskRouteCompat|TodoDomainRead)\.ets$/.test(parent) && specifier.startsWith('.')) {
      if (specifier === '../platform/LocalStore') return { url: 'client-boundary:' + specifier, shortCircuit: true };
      return resolveArkTSImport(specifier, parent);
    }
    return next(specifier, context);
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
const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { parseConversationDeleteResult, mapRemovalError } = await import('../entry/src/main/ets/core/RemovalRules.ts');

// Load the production dialog action and socket-to-shell binding without the
// unrelated ArkUI builders in these files. Only native UI effects are stubbed.
function loadAction(file, name, imports) {
  const source = readFileSync(new URL('../entry/src/main/ets/' + file + '.ets', import.meta.url), 'utf8');
  const start = source.indexOf('export function ' + name + '(');
  const end = source.indexOf('\n}', start);
  assert.ok(start >= 0 && end > start);
  const body = stripTypeScriptTypes(source.slice(start + 7, end + 2));
  return new Function(...Object.keys(imports), body + '\nreturn ' + name)(...Object.values(imports));
}
const confirmDelete = loadAction('components/RemovalActions', 'confirmAndDeleteAssistantConversation', {
  Wire, ResourceRow, parseConversationDeleteResult, mapRemovalError, Colors: {}, tr: message => message,
  Haptics: {success() {}, error() {}}, toastCenter: {success() {}, info() {}, error() {}}
});
const bindCalls = loadAction('pages/IndexRouteHelpers', 'bindIndexDeviceAndUrgentCalls', {
  Wire, deviceFeatures: {setVoiceCallSessionHooks() {}}, urgentCallCenter: {bind() {}, async refreshLiveCalls() {}}
});

function conversation(id = 'thread', machine = 'computer') {
  const row = new ResourceRow(id, id, 'conversation');
  row.machine = machine; row.session = id; row.manager = 'work';
  return row;
}

function page(count = 1, history = 'h1') {
  return {items: Array.from({length: count}, (_, i) => item(i + 1)), history, from_seq: 0, to_seq: count, has_more: false};
}

const activity = id => ({items: [{id, kind: 'notice', at: '2026-10-12T10:11:12Z', conversation: 'thread', manager: 'work'}]});
const deleted = {type: 'conversation_deleted', machine_id: 'computer', session_id: 'thread'};

async function mounted(t) {
  const model = clientFixture(t), row = conversation(), feed = new AssistantFeedModel();
  const main = Promise.withResolvers();
  const state = {reads: [], commands: [], routes: [], transcript: page(), cards: activity('first')};
  let receive;
  const transport = {
    async connect(frame, status) { receive = frame; status('ready'); },
    send() { return true; }, close() {}
  };
  const repository = new HubRepository({managerId: 'work', hubId: 'fixture'}, undefined, () => {}, 'work', transport);
  repository.decisions = async () => [];
  repository.call = async (path, method = 'GET', body) => {
    if (method === 'DELETE') {
      state.commands.push({path, body});
      return state.deleting.promise;
    }
    state.reads.push(path);
    // No new selected row while the shell is still resolving its main destination.
    if (path === '/api/v1/assistant') return main.promise;
    if (path.includes('/sessions/') && path.includes('/items?')) return state.transcript;
    if (path.includes('/feed?')) return state.cards;
    return {};
  };
  model.repository = repository;
  await model.connection.connectHubSocket(transport, model.profile.hubId, () => true, undefined, assert.fail);
  model.conversations = [row]; model.selected = row;
  const onDeleted = id => { state.routes.push(id); };
  bindCalls({getHostContext() {}}, model, () => {}, onDeleted);
  t.after(async () => { feed.close(); await model.background(true); main.resolve({}); });
  await model.showConversation(row);
  await feed.open(model, row);
  assert.equal(model.transcript.constructor.name, 'TranscriptModel');
  assert.deepEqual(model.transcriptItems().map(x => x.id), ['1#0']);
  assert.deepEqual(feed.items.map(x => x.id), ['first']);

  const confirm = () => {
    const done = Promise.withResolvers();
    state.deleting = Promise.withResolvers();
    let dialog;
    confirmDelete({showAlertDialog(options) { dialog = options; }}, model, row, {
      onDeleted, onBusyChange(value) { if (!value) done.resolve(); }
    });
    assert.equal(state.commands.length, 0);
    dialog.secondaryButton.action();
    assert.deepEqual(state.commands, [{path: '/api/v1/assistant/conversations/thread', body: {machine_id: 'computer'}}]);
    return done.promise;
  };
  return {model, row, feed, state, confirm, emit: payload => receive(JSON.stringify(payload))};
}

async function gatedReads({model, feed, state}) {
  const offset = state.reads.length, latest = Promise.withResolvers(), cards = Promise.withResolvers();
  state.transcript = latest.promise; state.cards = cards.promise;
  const pending = Promise.all([model.loadChat(model.selected), feed.refresh()]);
  await settle();
  const calls = state.reads.slice(offset);
  assert.ok(calls.some(path => path.includes('/items?')) && calls.some(path => path.includes('/feed?')));
  return async () => {
    latest.resolve(page(2)); cards.resolve(activity('late'));
    await pending;
    await settle();
  };
}

function retired({model, feed, state}) {
  assert.deepEqual({
    directory: model.conversations.map(x => x.id), transcript: model.transcriptItems().map(x => x.id),
    messages: model.messages.map(x => x.text), feed: feed.items.map(x => x.id),
    attached: !!model.transcript, notice: feed.error, routes: state.routes
  }, {directory: [], transcript: [], messages: [], feed: [], attached: false, notice: 'conversation_deleted', routes: ['thread']});
}

test('R06 Go machine_id/session_id deletion retires both readers before delayed HTTP responses', async t => {
  const f = await mounted(t), release = await gatedReads(f);
  f.emit(deleted);
  await release();
  retired(f);
});

test('R06 an acknowledged DELETE retires the old chat while navigation to Main is pending', async t => {
  const f = await mounted(t), release = await gatedReads(f);
  const complete = f.confirm();
  f.state.deleting.resolve({ok: true, deleted: true});
  await complete;
  await release();
  retired(f);
});

test('R06 an unconfirmed DELETE preserves the open chat, pending reads and draft', async t => {
  const f = await mounted(t), release = await gatedReads(f);
  f.model.updateDraft('keep');
  const complete = f.confirm();
  f.state.deleting.resolve({deleted: false});
  await complete;
  await release();
  assert.deepEqual(f.model.messages.map(x => x.text), ['line 1', 'line 2']);
  assert.deepEqual(f.feed.items.map(x => x.id), ['first', 'late']);
  assert.equal(f.model.draft, 'keep');
  assert.deepEqual(f.state.routes, []);
});

test('R06 legacy deletion and the matching command response retire the active chat once', async t => {
  const f = await mounted(t), release = await gatedReads(f);
  const complete = f.confirm();
  f.emit({type: 'conversation_deleted', manager: 'work', conversation_id: 'thread'});
  f.state.deleting.resolve({code: 'conversation_deleted'});
  await complete;
  await release();
  retired(f);
});

test('R06 same-id sessions from another machine or manager leave both readers live', async t => {
  const f = await mounted(t), release = await gatedReads(f);
  f.emit({...deleted, machine_id: 'other'});
  f.emit({...deleted, manager: 'other'});
  await release();
  assert.deepEqual(f.model.messages.map(x => x.text), ['line 1', 'line 2']);
  assert.deepEqual(f.feed.items.map(x => x.id), ['first', 'late']);
  assert.deepEqual(f.state.routes, []);
});

test('R06 a delayed DELETE cannot navigate away from a replacement selection with the same id', async t => {
  const f = await mounted(t), complete = f.confirm();
  const replacement = conversation('thread', 'other');
  f.model.conversations.push(replacement);
  f.state.transcript = page(1, 'replacement');
  await f.model.select(replacement);
  f.model.updateDraft('new draft');
  f.state.deleting.resolve({deleted: true});
  await complete;
  assert.equal(f.model.selected.machine, 'other');
  assert.equal(f.model.transcript.history(), 'replacement');
  assert.equal(f.model.draft, 'new draft');
  assert.deepEqual(f.state.routes, []);
});

test('R06 same machine and id reopened after a socket acknowledgement survives an older command completion', async t => {
  const f = await mounted(t), complete = f.confirm();
  f.emit(deleted);
  const before = f.state.routes.length;
  const replacement = conversation();
  f.model.conversations = [replacement];
  f.state.transcript = page(1, 'replacement');
  await f.model.select(replacement);
  f.model.updateDraft('replacement draft');
  f.state.deleting.resolve({ok: true});
  await complete;
  assert.equal(f.model.transcript.history(), 'replacement');
  assert.equal(f.model.draft, 'replacement draft');
  assert.deepEqual([before, f.state.routes.length], [1, 1]);
});

test('R06 a confirmed deletion purges only the affected transcript, composer and queued sends', async t => {
  const f = await mounted(t);
  const model = f.model, scope = model.scope(), target = model.target(), other = model.target(conversation('another'));
  const drafts = model.queueDraftStore();
  model.updateDraft('retired draft');
  await model.persistDraft();
  await drafts.save(other, {text: 'untouched', revision: 'other', context: ''});
  for (const [key, id] of [[target, 'discard'], [other, 'keep']]) {
    await model.offlineOutbox.stage(scope, key, id, id);
    await drafts.stage(scope, {target: key, id, text: id, at: Date.now(), state: 'pending'});
  }
  f.emit(deleted);
  await settle();
  assert.deepEqual({
    active: model.draft,
    old: (await drafts.read(target)).text,
    other: (await drafts.read(other)).text,
    outbox: (await drafts.list(scope)).map(x => x.id),
    offline: (await model.offlineOutbox.loadChat(scope, target)).items.map(x => x.id),
    retained: (await model.offlineOutbox.loadChat(scope, other)).items.map(x => x.id),
    saved: !!(await model.local.get('transcript:' + target))
  }, {active: '', old: '', other: 'untouched', outbox: ['keep'], offline: [], retained: ['keep'], saved: false});
});

test('R06 a duplicate push following an idempotent DELETE never reopens Main twice', async t => {
  const f = await mounted(t), complete = f.confirm();
  f.state.deleting.resolve({code: 'conversation_deleted'});
  await complete;
  f.emit(deleted);
  f.emit({...deleted, conversation_id: 'thread'});
  retired(f);
});

test('R06 foreign machine data with a compatible conversation alias cannot retire this chat', async t => {
  const f = await mounted(t), release = await gatedReads(f);
  f.emit({...deleted, conversation_id: 'thread', machine_id: 'other'});
  await release();
  assert.deepEqual(f.model.messages.map(x => x.text), ['line 1', 'line 2']);
  assert.deepEqual(f.feed.items.map(x => x.id), ['first', 'late']);
  assert.deepEqual(f.state.routes, []);
});

function dialogFor(f, row) {
  let dialog;
  const finished = Promise.withResolvers();
  f.state.deleting = Promise.withResolvers();
  confirmDelete({showAlertDialog(options) { dialog = options; }}, f.model, row, {
    onDeleted(id) { f.state.routes.push(id); },
    onBusyChange(value) { if (!value) finished.resolve(); }
  });
  assert.ok(dialog);
  return {click: () => dialog.secondaryButton.action(), done: finished.promise};
}

test('R06 reuse of a row between showing and confirming the deletion cannot change its target', async t => {
  const f = await mounted(t);
  const dialog = dialogFor(f, f.row);
  f.row.machine = 'new-machine';
  f.row.session = 'new-session';
  dialog.click();
  f.state.deleting.resolve({deleted: true});
  await settle();
  assert.deepEqual(f.state.commands, []);
  assert.deepEqual(f.state.routes, []);
});

test('R06 repeated delivery of one confirmation issues just one DELETE', async t => {
  const f = await mounted(t);
  const dialog = dialogFor(f, f.row);
  dialog.click();
  dialog.click();
  f.state.deleting.resolve({deleted: true});
  await dialog.done;
  await settle();
  assert.equal(f.state.commands.length, 1);
  retired(f);
});

test('R06 deleting an unselected archive row leaves the selected reader, feed and draft intact', async t => {
  const f = await mounted(t);
  const archived = conversation('archived');
  f.model.conversations.push(archived);
  f.model.updateDraft('keep this draft');
  const dialog = dialogFor(f, archived);
  dialog.click();
  f.state.deleting.resolve({deleted: true});
  await dialog.done;
  assert.deepEqual(f.state.commands, [{path: '/api/v1/assistant/conversations/archived', body: {machine_id: 'computer'}}]);
  assert.deepEqual(f.model.conversations.map(x => x.id), ['thread']);
  assert.deepEqual(f.model.transcriptItems().map(x => x.id), ['1#0']);
  assert.deepEqual(f.feed.items.map(x => x.id), ['first']);
  assert.equal(f.model.draft, 'keep this draft');
});

test('R06 immediate same-id reopen cannot restore the pre-deletion composer or queued sends', async t => {
  const f = await mounted(t);
  const scope = f.model.scope(), target = f.model.target();
  f.model.updateDraft('before');
  await f.model.persistDraft();
  await f.model.queueDraftStore().stage(scope, {target, id: 'before', text: 'before', at: Date.now(), state: 'pending'});
  await f.model.offlineOutbox.stage(scope, target, 'queued', 'before');
  f.emit(deleted);
  const row = conversation();
  f.model.conversations = [row];
  f.state.transcript = page(1, 'next');
  await f.model.select(row);
  assert.equal(f.model.transcript.history(), 'next');
  assert.deepEqual({
    draft: f.model.draft,
    staged: (await f.model.queueDraftStore().list(scope)).map(x => x.id),
    queued: (await f.model.offlineOutbox.loadChat(scope, target)).items.map(x => x.id)
  }, {draft: '', staged: [], queued: []});
  f.model.updateDraft('after');
  await f.model.persistDraft();
  assert.equal((await f.model.queueDraftStore().read(target)).text, 'after');
});

function deleteRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (s + 0x6D2B79F5) >>> 0;
    let r = Math.imul(s ^ (s >>> 15), 1 | s);
    r = (r + Math.imul(r ^ (r >>> 7), 61 | r)) ^ r;
    return ((r ^ (r >>> 14)) >>> 0) / 4294967296;
  };
}

test('R06 64-seed HTTP+WS conversation deletion retirement, reopen and isolation model', async t => {
  const coverage = {
    wsBeforeHttp: 0,
    httpBeforeWs: 0,
    reopenSurvivedLateHttp: 0,
    foreignIgnored: 0,
    unconfirmedPreserved: 0,
    sideWindowDeletes: 0
  };

  for (let seed = 1; seed <= 64; seed++) {
    const rng = deleteRng(seed * 9137 + 13);
    const f = await mounted(t);
    const { model, feed, state } = f;
    const other = conversation('other', 'computer');
    model.conversations = [f.row, other];
    const scope = model.scope();
    const target = model.target(f.row);
    const otherTarget = model.target(other);
    const drafts = model.queueDraftStore();

    // Seed durable state for both conversations.
    model.updateDraft('draft-thread');
    await model.persistDraft();
    await drafts.save(otherTarget, { text: 'draft-other', revision: 'other-rev', context: '' });
    await model.offlineOutbox.stage(scope, target, 'q-thread', 'queued-thread');
    await model.offlineOutbox.stage(scope, otherTarget, 'q-other', 'queued-other');
    await model.local.put('transcript:' + otherTarget, JSON.stringify({ history: 'other', items: [item(1)] }));

    // Choose scenario mode deterministically from RNG while covering all protocol branches.
    const mode = seed % 6;
    let confirmed = false;
    let reopened = false;

    if (mode === 0) {
      // Foreign machine/manager frames + unconfirmed DELETE must leave everything live.
      const release = await gatedReads(f);
      f.emit({ ...deleted, machine_id: 'foreign-host' });
      f.emit({ ...deleted, manager: 'foreign-mgr' });
      coverage.foreignIgnored++;
      const complete = f.confirm();
      state.deleting.resolve({ deleted: false });
      await complete;
      await release();
      coverage.unconfirmedPreserved++;
    } else if (mode === 1) {
      // WS precedes HTTP DELETE (plus duplicate WS frames)
      const release = await gatedReads(f);
      const complete = f.confirm();
      f.emit(deleted);
      if (rng() < 0.5) f.emit({ type: 'conversation_deleted', manager: 'work', conversation_id: 'thread' });
      f.emit(deleted);
      state.deleting.resolve(rng() < 0.5 ? { deleted: true } : { code: 'conversation_deleted' });
      await complete;
      await release();
      confirmed = true;
      coverage.wsBeforeHttp++;
    } else if (mode === 2) {
      // HTTP DELETE precedes WS (plus duplicate WS frames)
      const release = await gatedReads(f);
      const complete = f.confirm();
      state.deleting.resolve({ ok: true, deleted: true });
      await complete;
      f.emit(deleted);
      f.emit(deleted);
      await release();
      confirmed = true;
      coverage.httpBeforeWs++;
    } else if (mode === 3) {
      // WS retires, same-id conversation immediately reopens, then delayed HTTP DELETE resolves
      const complete = f.confirm();
      f.emit(deleted);
      const fresh = conversation();
      model.conversations = [fresh, other];
      state.transcript = page(1, 'reopened-' + seed);
      await model.select(fresh);
      model.updateDraft('reopened-draft');
      await model.persistDraft();
      state.deleting.resolve({ ok: true, deleted: true });
      await complete;
      reopened = true;
      coverage.reopenSurvivedLateHttp++;
    } else if (mode === 4) {
      // Side-overlay deletion retires both side and owning window once, followed by WS duplicate
      const side = model.createSideOverlayModel(f.row);
      await settle();
      state.deleting = Promise.withResolvers();
      const pending = side.deleteAssistantConversation(f.row);
      if (rng() < 0.5) f.emit(deleted);
      state.deleting.resolve({ deleted: true });
      await pending;
      f.emit(deleted);
      model.releaseSideOverlayModel(side);
      confirmed = true;
      coverage.sideWindowDeletes++;
    } else {
      // Unselected conversation deleted while user switched to `other`:
      // socket route listener must NOT navigate away from `other`, and dialog callback fires at most once.
      await model.select(other);
      const wsBefore = state.routes.length;
      const dialogCallbacks = [];
      let dialog;
      const finished = Promise.withResolvers();
      state.deleting = Promise.withResolvers();
      confirmDelete({ showAlertDialog(options) { dialog = options; } }, model, f.row, {
        onDeleted(id) { dialogCallbacks.push(id); },
        onBusyChange(value) { if (!value) finished.resolve(); }
      });
      dialog.secondaryButton.action();
      if (rng() < 0.5) f.emit(deleted);
      state.deleting.resolve({ deleted: true });
      await finished.promise;
      f.emit(deleted);
      assert.equal(state.routes.length, wsBefore, `seed ${seed}: deleting unselected row must not trigger route navigation`);
      assert.ok(dialogCallbacks.length <= 1, `seed ${seed}: dialog onDeleted must fire at most once`);
      assert.equal(model.selected.id, 'other', `seed ${seed}: selected conversation 'other' must stay active`);
      confirmed = true;
    }

    await Promise.allSettled([...model.connection.chatPurges.values()]);
    await settle();

    // Universal isolation invariants (unrelated conversation `other` NEVER touched):
    assert.ok(model.conversations.some(r => r.id === 'other'), `seed ${seed}: unrelated conversation disappeared`);
    assert.equal((await drafts.read(otherTarget)).text, 'draft-other', `seed ${seed}: unrelated draft damaged`);
    assert.deepEqual((await model.offlineOutbox.loadChat(scope, otherTarget)).items.map(x => x.id), ['q-other']);
    assert.ok(await model.local.get('transcript:' + otherTarget), `seed ${seed}: unrelated transcript purged`);

    // Mode-specific retirement invariants:
    if (mode === 0) {
      assert.deepEqual(state.routes, [], `seed ${seed}: foreign/unconfirmed must emit 0 route notices`);
      assert.equal(model.draft, 'draft-thread');
      assert.equal(!!model.transcript, true);
    } else if (reopened) {
      assert.deepEqual(state.routes, ['thread'], `seed ${seed}: late HTTP must not re-fire route notice`);
      assert.equal(model.transcript?.history(), 'reopened-' + seed);
      assert.equal(model.draft, 'reopened-draft');
    } else if (confirmed) {
      const expectedRoutes = mode === 5 ? [] : ['thread'];
      assert.deepEqual(state.routes, expectedRoutes, `seed ${seed} mode=${mode}: route notice must fire at most once`);
      assert.equal(model.conversations.some(r => r.id === 'thread'), false, `seed ${seed}: deleted row still listed`);
      assert.equal((await drafts.read(target)).text, '', `seed ${seed}: deleted draft persisted`);
      assert.deepEqual((await model.offlineOutbox.loadChat(scope, target)).items, [], `seed ${seed}: deleted outbox persisted`);
      assert.equal(await model.local.get('transcript:' + target), '', `seed ${seed}: deleted transcript persisted`);
      if (mode !== 5) assert.equal(model.transcript === undefined, true, `seed ${seed}: reader stayed attached`);
    }

    feed.close();
    await model.background(true);
    stopClientTimers(model);
  }

  for (const [metric, count] of Object.entries(coverage)) {
    assert.ok(count > 0, `anti-vacuity: expected ${metric} > 0 across 64 seeds, got ${count}`);
  }
});
