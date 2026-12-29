import './support/client-model-host.mjs';
import { readFileSync } from 'node:fs';
import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers } from './support/test-resources.mjs';
import { validateHubAddressInput } from '../entry/src/main/ets/core/PostPairingNetwork.ts';

// Keep the actual transcript reader, reducer, and connection controller. Substitute only
// the platform services, storage, and the connection to the computer.
registerHooks({
  resolve(specifier, context, next) {
    const parent = context.parentURL;
    if (parent?.endsWith('/ClientModel.ets') && specifier === './TranscriptModel' ||
        /\/(TranscriptModel|InteractionHistory)\.ets$/.test(parent) && specifier.startsWith('.')) {
      if (specifier === '../platform/LocalStore') return { url: 'client-boundary:' + specifier, shortCircuit: true };
      return resolveArkTSImport(specifier, parent);
    }
    return next(specifier, context);
  }
});

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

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

async function connectedChat(t, restoringInBackground = false) {
  const model = clientFixture(t);
  const row = ResourceRow.from({ machine_id: 'computer', session_id: 'conversation', manager: 'work',
    capabilities: { read: true, send: true }, state: 'idle' }, 'session');
  const sent = [], reads = [];
  let publish;
  let through = 1;
  const transport = {
    async connect(frame, state) { publish = frame; state('ready'); },
    send(raw) { sent.push(JSON.parse(raw)); return true; },
    close() {}
  };
  model.repository = {
    transport,
    async decisions() { return []; },
    async call(path) {
      if (!path.includes('/items?')) return {};
      reads.push(path);
      const params = new URLSearchParams(path.split('?')[1]);
      const start = Number(params.get('after_seq') || 0);
      return { history: 'history', has_more: false, from_seq: start, to_seq: through,
        items: Array.from({ length: through - start }, (_, i) => item(start + i + 1)) };
    }
  };
  if (restoringInBackground) {
    await model.background(true);
    model.selected = row;
    await model.showConversation(row);
  }
  await model.connection.connectHubSocket(transport, model.profile.hubId, () => true, undefined, assert.fail);
  model.sessions = [row];
  model.selected = row;
  t.after(async () => { await model.background(true); });
  if (!restoringInBackground) await model.showConversation(row);
  await settle();
  const emit = seq => publish(JSON.stringify({ type: 'items', session_id: row.session, machine_id: row.machine,
    history: 'history', from_seq: seq - 1, to_seq: seq, items: [item(seq)] }));
  return { model, sent, reads, emit, latest: n => { through = n; } };
}

// EntryAbility activates synchronously, then foregrounded() runs after notification refresh.
// Exercise the same ordering without a new hello, a directory refresh or a route change.
async function returnToApp(model) {
  model.activateForeground();
  await Promise.all([model.foregrounded(), model.foregrounded()]);
  await settle();
}

test('B30 retained voice transport catches up the visible conversation and consumes the next socket event once', async t => {
  const { model, sent, reads, emit, latest } = await connectedChat(t);
  const messages = () => model.messages.map(message => message.text);
  const liveReaders = () => sent.reduce((n, frame) =>
    n + Number(frame.type === 'subscribe') - Number(frame.type === 'unsubscribe'), 0);
  assert.deepEqual(messages(), ['line 1']);
  assert.equal(liveReaders(), 1);
  const transport = model.repository.transport;
  for (let seq = 2; seq <= 6; seq += 2) {
    await model.background(true);
    assert.equal(model.connected, true);
    assert.equal(liveReaders(), 0);
    latest(seq);
    const before = reads.length;
    await returnToApp(model);
    assert.equal(model.repository.transport, transport);
    assert.equal(model.connected, true);
    assert.equal(messages().at(-1), 'line ' + seq, 'the last missed reply must appear without reopening the chat');
    assert.equal(reads.length, before + 1, 'one catch-up read per foreground transition');
    assert.equal(liveReaders(), 1);
    assert.equal(model.decisionsReady(), true);
    emit(seq + 1);
    await settle();
    assert.deepEqual(messages(), Array.from({ length: seq + 1 }, (_, i) => 'line ' + (i + 1)));
    assert.equal(sent.filter(frame => frame.type === 'subscribe').length, 1 + seq / 2);
  }
});

test('B30 a hidden conversation stays closed while its visible decisions resume on a retained transport', async t => {
  const { model, sent, reads } = await connectedChat(t);
  model.hideConversation();
  model.watchDecisions(true);
  await settle();
  assert.equal(model.decisionsReady(), true);
  await model.background(true);
  assert.equal(model.decisionsReady(), false);
  await returnToApp(model);
  assert.equal(model.decisionsReady(), true, 'a visible decision surface must leave its disconnected state');
  assert.equal(reads.length, 1);
  assert.deepEqual(sent.map(frame => frame.type), ['subscribe', 'unsubscribe']);
});

test('B30 foreground churn never leaves a hidden chat subscribed, even with a buffered old page', async t => {
  const { model, sent, reads, latest } = await connectedChat(t);
  model.repository.transport.reconnectFence.noteEarlierPage();
  await model.background(true);
  latest(2);
  model.activateForeground();
  await model.background(true);
  await returnToApp(model);
  assert.deepEqual(model.transcriptItems().map(value => value.seq), [1, 2]);
  assert.equal(sent.filter(frame => frame.type === 'subscribe').length, 2);
  const currentReads = reads.length;
  model.hideConversation();
  await model.background(true);
  await returnToApp(model);
  assert.equal(reads.length, currentReads);
  assert.equal(sent.at(-1).type, 'unsubscribe');
});

const backup = 'https://backup.example.com/';
function addressStatus(profile) {
  return validateHubAddressInput(backup, [profile.baseUrl, ...profile.addresses], profile.addresses.length).status;
}

test('B41 a failed backup address save leaves the same input retryable and reconnects only after commit', async t => {
  const model = clientFixture(t);
  const selected = [];
  model.selectProfile = async (profile, preserve) => { selected.push([profile.id, preserve]); };
  await model.saveProfiles();
  const previous = await model.local.get('profiles');
  const put = model.local.put.bind(model.local);
  let fail = true;
  model.local.put = async (key, ...args) => {
    if (key === 'profiles' && fail) {
      fail = false;
      throw new Error('storage_unavailable');
    }
    return put(key, ...args);
  };
  assert.equal(addressStatus(model.profile), 'ready');
  assert.equal(await model.updateHubAddresses(model.profile.id, [backup]), false);
  assert.equal(await model.local.get('profiles'), previous);
  assert.deepEqual(selected, []);
  assert.equal(addressStatus(model.profile), 'ready', 'a rejected address must not become a duplicate');
  assert.deepEqual(model.profiles[0].addresses, []);
  assert.equal(model.profile.manualAddressOrder, false);
  assert.equal(await model.updateHubAddresses(model.profile.id, [backup]), true);
  assert.equal(addressStatus(model.profile), 'duplicate');
  assert.deepEqual(model.profiles[0].addresses, [backup]);
  assert.deepEqual(JSON.parse(await model.local.get('profiles')).profiles[0].addresses, [backup]);
  assert.deepEqual(selected, [['fixture', true]]);
});

test('B41 rejected removal on another profile never becomes durable through a later unrelated save', async t => {
  const model = clientFixture(t);
  const other = new HubProfile('other', 'Other workspace', 'https://other.example.com/');
  other.addresses = [backup];
  other.manualAddressOrder = true;
  model.profiles = [model.profile, other];
  await model.saveProfiles();
  const put = model.local.put.bind(model.local);
  model.local.put = async () => { throw new Error('storage_unavailable'); };
  assert.equal(await model.updateHubAddresses(other.id, []), false);
  model.local.put = put;
  await model.saveProfiles();
  const stored = JSON.parse(await model.local.get('profiles'));
  assert.equal(stored.active, 'fixture');
  assert.deepEqual(stored.profiles[1].addresses, [backup], 'failed removal persisted through a later save');
  assert.equal(stored.profiles[1].manualAddressOrder, true);
});

// Use the sheet's action handlers without ArkUI's layout language. The dialog uses
// the real candidate validator, controller, serializer and in-memory SQLite store.
function networkSheet(model) {
  const source = readFileSync(new URL('../entry/src/main/ets/components/PostPairingNetworkSheet.ets', import.meta.url), 'utf8');
  const methods = source.slice(source.indexOf('  private hubProfileKey('),
    source.indexOf('  private async saveCloudflareAccess(')).replace(/^\s*@Monitor\(.*\)$/gm, '');
  const notices = [];
  const toastCenter = {
    success: text => notices.push(['success', text]),
    error: text => notices.push(['error', text])
  };
  const Sheet = new Function('validateHubAddressInput', 'Haptics', 'toastCenter', 'tr', 'trError',
    stripTypeScriptTypes('class Sheet {\n' + methods + '\n}') + '\nreturn Sheet;')(
    validateHubAddressInput, { success() {} }, toastCenter, key => key, key => key);
  const sheet = Object.assign(new Sheet(), { model, mounted: true, addressSerial: 0,
    savingAddresses: false, draftAddress: backup });
  return { sheet, notices };
}

test('B41 a failed address edit shows feedback in the sheet and keeps the draft actionable', async t => {
  const model = clientFixture(t);
  const { sheet, notices } = networkSheet(model);
  model.local.put = async () => { throw new Error('storage_unavailable'); };
  await sheet.addCandidateAddress();
  assert.equal(sheet.savingAddresses, false);
  assert.equal(sheet.draftAddress, backup);
  assert.deepEqual(notices.map(([kind]) => kind), ['error']);
  assert.equal(sheet.draftValidationStatus(), 'ready');
});

test('B41 pending address writes stay private, survive unrelated saves, and preserve the next draft', async t => {
  const local = await localStoreDatabase(t)('addresses.db');
  const model = clientFixture(t, local);
  const { sheet, notices } = networkSheet(model);
  model.selectProfile = async () => {};
  await model.saveProfiles();
  const entered = Promise.withResolvers(), resume = Promise.withResolvers();
  const put = local.put.bind(local);
  let first = true;
  local.put = async (...args) => {
    if (first) {
      first = false;
      entered.resolve();
      await resume.promise;
    }
    return put(...args);
  };
  const pending = sheet.addCandidateAddress();
  await entered.promise;
  const atWrite = [model.profile.addresses.slice(), model.profiles[0].addresses.slice()];
  sheet.draftAddress = 'https://later.example.com/';
  const concurrent = model.saveProfiles();
  resume.resolve();
  await Promise.all([pending, concurrent]);
  assert.deepEqual(atWrite, [[], []], 'the picker must not offer an uncommitted address');
  assert.deepEqual(JSON.parse(await local.get('profiles')).profiles[0].addresses, [backup]);
  assert.equal(sheet.draftAddress, 'https://later.example.com/');
  assert.deepEqual(notices.map(([kind]) => kind), ['success']);
});

test('B41 an address edit must not reconfigure a replacement pairing with the same workspace ID', async t => {
  const model = clientFixture(t);
  const connections = [];
  model.selectProfile = async profile => { connections.push(profile.id); };
  await model.saveProfiles();
  const original = model.profile;
  const pause = Promise.withResolvers();
  const held = model.changePreferences(async () => pause.promise);
  const updating = model.updateHubAddresses(original.id, [backup]);
  const replacement = new HubProfile(original.id, 'Paired again', original.baseUrl);
  replacement.manager = original.manager;
  replacement.hubId = original.hubId;
  model.retirePairing(original.id);
  model.profiles = [replacement];
  model.profile = replacement;
  pause.resolve();
  await held;
  assert.equal(await updating, false);
  assert.deepEqual(connections, []);
  assert.deepEqual(replacement.addresses, []);
  assert.deepEqual(JSON.parse(await model.local.get('profiles')).profiles[0].addresses, []);
});

test('B41 changing a backup from a manager detail commits through the registry owner', async t => {
  const model = clientFixture(t);
  await model.saveProfiles();
  const callbacks = [];
  t.mock.method(ClientModel.prototype, 'selectProfile', async function (profile) {
    this.profile = profile;
    this.connected = true;
    callbacks.push(profile.manager);
  });
  const row = ResourceRow.from({ id: 'chat', machine_id: 'computer', manager: 'other' }, 'session');
  const detail = await model.viewFor(row);
  assert.equal(detail.isDetached(), true);
  const put = model.local.put.bind(model.local);
  model.local.put = async () => { throw new Error('storage_unavailable'); };
  assert.equal(await detail.updateHubAddresses(model.profile.id, [backup]), false);
  assert.equal(addressStatus(detail.profile), 'ready');
  assert.equal(addressStatus(model.profile), 'ready');
  model.local.put = put;
  assert.equal(await detail.updateHubAddresses(model.profile.id, [backup]), true);
  assert.deepEqual(JSON.parse(await model.local.get('profiles')).profiles[0].addresses, [backup]);
  assert.equal(model.profile.manager, 'work');
  assert.equal(detail.profile.manager, 'other');
  assert.equal(addressStatus(detail.profile), 'duplicate');
  assert.deepEqual(callbacks, ['other', 'work', 'other']);
});

function liveRow(session = 'conversation', unread = false) {
  return ResourceRow.from({
    machine_id: 'computer', session_id: session, manager: 'work',
    state: unread ? 'unread' : 'idle', updated_at: '2026-12-26T08:00:00Z',
    view: { phase: 'done', rank: 23, reason: { kind: unread ? 'unseen' : 'seen' } },
    capabilities: { read: true, send: true }
  }, 'session');
}

test('B30 lifetime a profile restored while suspended opens one visible reader on the first foreground edge', async t => {
  const { model, reads, sent, latest } = await connectedChat(t, true);
  assert.equal(model.isAppInForeground(), false);
  assert.equal(model.connected, true);
  assert.equal(reads.length, 0, 'ready transport alone does not imply a visible reader');
  latest(2);
  await returnToApp(model);
  assert.deepEqual(sent.map(frame => frame.type), ['subscribe']);
  assert.equal(model.messages.at(-1).text, 'line 2');
  assert.equal(reads.length, 1);
});

function nextRoster(model) {
  const repo = model.repository;
  const posts = [], pages = [];
  const call = repo.call.bind(repo);
  repo.sessions = async () => { pages.push('r2'); return [liveRow('conversation', true)]; };
  repo.machines = async () => [];
  repo.todos = async () => [];
  repo.inbox = async () => [];
  repo.hasSessionRevision = () => false;
  repo.call = async (path, method, body, ...rest) => {
    if (path.endsWith('/seen')) {
      posts.push({ method, body });
      return { recorded: true };
    }
    if (path === '/api/v1/assistant') return { conversations: [] };
    return call(path, method, body, ...rest);
  };
  return { pages, posts };
}

test('B30 lifetime a retained background socket refreshes the directory without looking at the new result', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { model, sent, reads, latest } = await connectedChat(t);
  const { pages, posts } = nextRoster(model);
  await model.background(true);
  latest(2);
  model.event(JSON.stringify({ type: 'sessions_list', revision: 'r2' }));
  t.mock.timers.tick(100);
  await model.sessionStore.refreshTask;
  await settle();
  assert.deepEqual(pages, ['r2'], 'the voice connection may still process directory invalidations');
  assert.equal(model.isForegroundChat(), false);
  assert.equal(model.selected.state, 'unread');
  assert.deepEqual({ sent: sent.map(frame => frame.type), reads: reads.length, posts },
    { sent: ['subscribe', 'unsubscribe'], reads: 1, posts: [] });
  await returnToApp(model);
  assert.equal(model.messages.at(-1).text, 'line 2');
  assert.equal(reads.length, 2);
  assert.deepEqual(posts, [{ method: 'POST', body: { observed_at: '2026-12-26T08:00:00Z' } }]);
});

test('B30 lifetime delayed visible look callbacks and settings recovery cannot acknowledge a background row', async t => {
  const { model, sent } = await connectedChat(t);
  const { posts } = nextRoster(model);
  const row = liveRow('conversation', true);
  model.sessions = [row];
  model.selected = row;
  await model.background(true);
  model.event(JSON.stringify({ type: 'read_settings', manual: true }));
  model.event(JSON.stringify({ type: 'read_settings', manual: false }));
  await model.acknowledgeVisibleSession(row);
  model.markSessionSeenOnOpen(row);
  await settle();
  assert.deepEqual({ posts, sent: sent.map(frame => frame.type) },
    { posts: [], sent: ['subscribe', 'unsubscribe'] });
});

test('B30 lifetime the receipt journal rechecks foreground ownership before a deferred dispatch', async t => {
  const { model } = await connectedChat(t);
  const row = liveRow('conversation', true);
  model.sessions = [row];
  model.selected = row;
  const start = Promise.withResolvers(), resume = Promise.withResolvers();
  const admitted = [];
  model.repository.call = async (path, method, body, id, admit) => {
    if (!path.endsWith('/seen')) return {};
    start.resolve();
    await resume.promise;
    if (admit()) admitted.push(body);
    return { recorded: false };
  };
  const pending = model.acknowledgeVisibleSession(row);
  await start.promise;
  await model.background(true);
  resume.resolve();
  await pending;
  assert.deepEqual(admitted, []);
});

test('B30 lifetime the shared side reader unsubscribes and catches up once alongside its parent', async t => {
  const { model, sent, reads, latest } = await connectedChat(t);
  const sideRow = liveRow('side');
  model.sessions = [model.selected, sideRow];
  const side = model.createSideOverlayModel(sideRow);
  await settle();
  const sideFrames = () => sent.filter(frame => frame.session_id === 'side').map(frame => frame.type);
  assert.deepEqual(sideFrames(), ['subscribe']);
  assert.equal(side.messages.at(-1).text, 'line 1');
  await model.background(true);
  latest(2);
  const suspended = { visible: side.isForegroundChat(), frames: sideFrames() };
  await returnToApp(model);
  assert.deepEqual({ suspended, frames: sideFrames(), reply: side.messages.at(-1).text },
    { suspended: { visible: false, frames: ['subscribe', 'unsubscribe'] },
      frames: ['subscribe', 'unsubscribe', 'subscribe'], reply: 'line 2' });
  assert.equal(reads.filter(path => path.includes('/side/')).length, 2);
  assert.equal(model.messages.at(-1).text, 'line 2');
  model.event(JSON.stringify({ type: 'items', machine_id: 'computer', session_id: 'side',
    history: 'history', from_seq: 2, to_seq: 3, items: [item(3)] }));
  await settle();
  assert.equal(side.messages.at(-1).text, 'line 3');
  assert.equal(model.messages.at(-1).text, 'line 2');
  model.releaseSideOverlayModel(side);
  await model.background(true);
  await returnToApp(model);
  assert.deepEqual(sideFrames(), ['subscribe', 'unsubscribe', 'subscribe', 'unsubscribe']);
});

test('B30 lifetime side selection finishing after suspension waits for foreground before opening its reader', async t => {
  const { model, sent } = await connectedChat(t);
  const get = model.local.get.bind(model.local);
  const entered = Promise.withResolvers(), resume = Promise.withResolvers();
  model.local.get = async key => {
    if (key.startsWith('draft:')) { entered.resolve(); await resume.promise; }
    return get(key);
  };
  const side = model.createSideOverlayModel(liveRow('late'));
  await entered.promise;
  await model.background(true);
  resume.resolve();
  await settle();
  const subscriptions = () => sent.filter(frame => frame.type === 'subscribe' && frame.session_id === 'late').length;
  assert.equal(subscriptions(), 0, 'resolving the draft in background must not start a reader');
  await returnToApp(model);
  assert.equal(side.isForegroundChat(), true);
  assert.equal(subscriptions(), 1);
  assert.equal(side.messages.at(-1).text, 'line 1');
  model.releaseSideOverlayModel(side);
});

for (const retained of [false, true]) {
  test('B30 lifetime only the socket owner tears down shared transport on ' + (retained ? 'voice expiry' : 'suspension'), async t => {
    const { model, sent } = await connectedChat(t);
    const side = model.createSideOverlayModel(liveRow('side'));
    await settle();
    let closes = 0;
    model.repository.close = () => { closes++; };
    await model.background(retained);
    if (retained) model.suspendBackgroundTransport();
    assert.deepEqual({ closes, visible: side.isAppInForeground(), connected: side.connected,
      detached: sent.filter(frame => frame.type === 'unsubscribe').map(frame => frame.session_id).sort() },
      { closes: 1, visible: false, connected: false, detached: ['conversation', 'side'] });
    model.releaseSideOverlayModel(side);
  });
}

test('B30 lifetime suspending one overlay directly cannot disconnect its parent', async t => {
  const { model, emit } = await connectedChat(t);
  const side = model.createSideOverlayModel(liveRow('side'));
  await settle();
  let closes = 0;
  model.repository.close = () => { closes++; };
  await side.background(false);
  assert.equal(closes, 0, 'the shared transport belongs to the parent');
  emit(2);
  await settle();
  assert.equal(model.messages.at(-1).text, 'line 2');
  model.releaseSideOverlayModel(side);
});

test('B30 control a directory-only view retains its connection without subscribing to a hidden selection', async t => {
  const { model } = await connectedChat(t);
  const other = clientFixture(t);
  other.detached = true;
  other.directoryParent = model;
  other.profile.manager = 'other';
  other.selected = liveRow('other');
  model.views.set('other', other);
  const frames = [];
  const transport = {
    async connect(_frame, state) { state('ready'); },
    send(raw) { frames.push(JSON.parse(raw)); return true; }
  };
  other.repository = { transport };
  await other.connection.connectHubSocket(transport, other.profile.hubId, () => true, undefined, assert.fail);
  await model.background(true);
  assert.equal(other.isAppInForeground(), false);
  await returnToApp(model);
  assert.equal(other.connected, true);
  assert.equal(other.isForegroundChat(), false);
  assert.deepEqual(frames, []);
  assert.equal(other.transcript, undefined);
});
