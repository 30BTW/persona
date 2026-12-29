import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { setImmediate as drain } from 'node:timers/promises';
import { stopClientTimers } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const updated = '2026-12-19T06:00:00.123456780Z';
const oldSeen = '2026-12-18T06:00:00Z';

function fixture(t, seenAt = oldSeen, legacy = false) {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const model = new ClientModel();
  t.after(() => {
    model.clearPendingSeen();
    stopClientTimers(model);
  });
  model.profile = new HubProfile('synthetic-hub');
  model.profile.manager = 'personal';
  model.connected = true;
  model.chatVisible = true;
  const row = ResourceRow.from({
    machine_id: 'machine', session_id: 'chat', manager: 'personal', state: 'unread', unread: true,
    updated_at: updated, seen_at: seenAt, view: legacy ? undefined : { phase: 'done', reason: { kind: 'unseen' }, rank: 23 }
  }, 'session');
  row.group = model.profile.id;
  model.sessions = [row];
  model.selected = row;
  const io = { frames: [], posts: [], reply: async () => ({ ok: true, recorded: false }), ws: true, refreshes: 0 };
  model.repository = {
    transport: { send(frame) { io.frames.push(JSON.parse(frame)); return io.ws; } },
    async call(path, method, body, _id, admit) {
      assert.equal(path, '/api/v1/sessions/machine/chat/seen');
      assert.equal(method, 'POST');
      if (admit) assert.ok(admit());
      io.posts.push(body);
      return io.reply();
    }
  };
  // A lost refresh cannot be relied on to reverse a rejected write.
  model.refresh = async () => { io.refreshes++; throw new Error('refresh unavailable'); };
  const manual = value => model.event(JSON.stringify({ type: 'read_settings', manual: value }));
  const confirm = async () => { t.mock.timers.tick(4001); await drain(); };
  const unread = () => {
    for (const candidate of [model.selected, model.sessions[0]]) {
      assert.equal(candidate.state, 'unread', 'an unrecorded look must not consume the unread mark');
      assert.equal(candidate.raw, row.raw, 'the projection, rank and timestamps stay as the Hub supplied them');
      if (!legacy) assert.equal(candidate.data().view.reason.kind, 'unseen');
    }
  };
  return { model, row, io, manual, confirm, unread };
}

test('B33 visible-session HTTP receipt recorded:false keeps both row projections unread', async t => {
  const { model, row, io, unread } = fixture(t);
  await model.acknowledgeVisibleSession(row);
  assert.equal(io.posts.length, 1);
  unread();
});

test('B33 visible-session writes use the exact observed_at, including sub-millisecond precision', async t => {
  const { model, row, io } = fixture(t);
  io.reply = async () => ({ ok: true, recorded: true });
  await model.acknowledgeVisibleSession(row);
  assert.deepEqual(io.posts, [{ observed_at: updated }]);
});

test('B33 read_settings manual:true suppresses automatic WS and HTTP marks without disabling later automatic reads', async t => {
  const { model, row, io, manual, confirm, unread } = fixture(t);
  manual(true);
  await model.acknowledgeVisibleSession(row);
  model.markSessionSeenOnOpen(row);
  await confirm();
  assert.deepEqual({ frames: io.frames, posts: io.posts }, { frames: [], posts: [] });
  unread();
  manual(false);
  if (!io.frames.length && !io.posts.length) model.markSessionSeenOnOpen(row);
  assert.equal(io.frames.length + io.posts.length, 1, 'turning the switch off re-enables automatic marks');
});

for (const [name, seenAt] of [['zero', '0001-01-01T00:00:00Z'], ['unchanged', oldSeen]]) {
  test('B33 ' + name + ' seen_at cannot acknowledge the new WS look', async t => {
    const { model, row, io, confirm, unread } = fixture(t, seenAt);
    model.markSessionSeenOnOpen(row);
    assert.deepEqual(io.frames, [{ type: 'seen', machine_id: 'machine', session_id: 'chat', observed_at: updated }]);
    await confirm();
    assert.deepEqual(io.posts, [{ observed_at: updated }], 'a nonempty old stamp must not suppress the confirmation');
    unread();
  });
}

test('B33 switching to manual while a WS look is outstanding retracts that look and cancels fallback', async t => {
  const { model, row, io, manual, confirm, unread } = fixture(t, '');
  model.markSessionSeenOnOpen(row);
  assert.equal(io.frames.length, 1);
  manual(true);
  await confirm();
  assert.equal(io.posts.length, 0, 'a cancelled automatic mark must not be retried');
  unread();
});

for (const failure of ['negative receipt', 'transport failure']) {
  test('B33 immediate HTTP fallback rolls back on ' + failure + ' even when refresh fails', async t => {
    const { model, row, io, unread } = fixture(t, oldSeen, true);
    io.ws = false;
    if (failure === 'transport failure') io.reply = async () => { throw new Error('offline'); };
    model.markSessionSeenOnOpen(row);
    await drain();
    assert.equal(io.posts.length, 1);
    unread();
  });
}

test('B33 opening an offline row without a receipt route does not consume its unread state', t => {
  const { model, row, unread } = fixture(t);
  model.connected = false;
  model.markSessionSeenOnOpen(row);
  unread();
});

test('B33 a newer result in the same millisecond is not acknowledged by the previous look', async t => {
  const { model, row, io, confirm } = fixture(t, '');
  model.markSessionSeenOnOpen(row);
  const next = row.copy();
  next.raw = JSON.stringify({ ...row.data(), updated_at: '2026-12-19T06:00:00.123456781Z' });
  model.sessions = [next];
  model.selected = next;
  await confirm();
  assert.deepEqual(io.posts, [], 'the old timer must not mark a new revision');
  assert.equal(model.sessions[0], next);
});

test('B33 a server-projected view and rank stay authoritative while a socket mark is unconfirmed', t => {
  const { model, row, unread } = fixture(t);
  model.markSessionSeenOnOpen(row);
  unread();
});

test('B33 multiple automatic entry points do not duplicate one in-flight receipt', async t => {
  const { model, row, io } = fixture(t);
  model.markSessionSeenOnOpen(row);
  model.markSessionSeenOnOpen(row);
  await model.acknowledgeVisibleSession(row);
  assert.equal(io.frames.length, 1);
  assert.equal(io.posts.length, 0);
});

test('B33 a Hub-level manual policy follows its manager view but cannot bleed to another Hub', async t => {
  const { model, row, manual } = fixture(t);
  const same = fixturePeer(t, model, row, model.profile.id);
  const foreign = fixturePeer(t, model, row, 'another-hub');
  manual(true);
  await same.model.acknowledgeVisibleSession(same.row);
  await foreign.model.acknowledgeVisibleSession(foreign.row);
  assert.deepEqual([same.count(), foreign.count()], [0, 1]);
});

function fixturePeer(t, owner, row, hub) {
  const model = new ClientModel();
  model.profile = new HubProfile(hub);
  model.profile.manager = 'secondary';
  model.directoryParent = owner;
  model.connected = model.chatVisible = true;
  const other = ResourceRow.from({ ...row.data(), manager: 'secondary' }, 'session');
  other.group = hub;
  model.selected = other;
  model.sessions = [other];
  let calls = 0;
  model.repository = { call: async () => { calls++; return { recorded: true }; } };
  t.after(() => { model.clearPendingSeen(); stopClientTimers(model); });
  return { model, row: other, count: () => calls };
}

async function startReadPolicy(model) {
  const gate = Promise.withResolvers();
  const call = model.repository.call;
  let reads = 0;
  model.repository.call = async (path, ...rest) => {
    if (path === '/api/v1/read-settings') { reads++; return gate.promise; }
    if (path.endsWith('/seen')) return call(path, ...rest);
    return {};
  };
  model.repository.transport.hello = () => true;
  model.reconcileWrites = async () => {};
  model.hydrateSessionListAfterHello = async () => {};
  model.drainAutoSendOfflineQueue = async () => {};
  model.event(JSON.stringify({ type: 'hello', protocol: 1, features: [] }));
  await drain();
  return { gate, reads: () => reads };
}

test('B33 a first hello loads the read policy once and a newer event wins over its late result', async t => {
  const { model, row, io, manual, unread } = fixture(t);
  const { gate, reads } = await startReadPolicy(model);
  assert.equal(reads(), 1);
  model.markSessionSeenOnOpen(row);
  assert.equal(io.frames.length, 0, 'wait for the initial Hub policy');
  manual(true);
  gate.resolve({ manual: false, can_write: true });
  await drain();
  await model.acknowledgeVisibleSession(row);
  assert.equal(io.posts.length, 0);
  unread();
});

test('Read receipt control: an advancing seen_at suppresses confirmation after WS delivery', async t => {
  const { model, row, io, confirm } = fixture(t);
  model.markSessionSeenOnOpen(row);
  const confirmed = row.copy(row.group, 'idle');
  confirmed.raw = JSON.stringify({ ...row.data(), state: 'idle', seen_at: '2026-12-19T07:00:00Z', unread: false, view: { phase: 'idle', reason: { kind: 'seen' }, rank: 40 } });
  model.sessions = [confirmed];
  model.selected = confirmed;
  await confirm();
  assert.equal(io.posts.length, 0);
  assert.equal(model.selected, confirmed);
});

test('Read receipt control: delayed HTTP rejection leaves the next server projection intact', async t => {
  const { model, row, io } = fixture(t, '', true);
  const gate = Promise.withResolvers();
  io.ws = false;
  io.reply = () => gate.promise;
  model.markSessionSeenOnOpen(row);
  const newer = row.copy(row.group, 'working');
  newer.raw = JSON.stringify({ ...row.data(), state: 'working', updated_at: '2026-12-19T06:00:01Z' });
  model.sessions = [newer];
  model.selected = newer;
  gate.resolve({ ok: true, recorded: false });
  await drain();
  assert.equal(model.selected, newer);
  assert.equal(model.sessions[0], newer);
});

test('B33 a delayed visibility callback cannot consume a newer result it never observed', async t => {
  const { model, row, io } = fixture(t);
  const newer = row.copy();
  newer.raw = JSON.stringify({ ...row.data(), updated_at: '2026-12-19T06:00:00.123456781Z' });
  model.sessions = [newer];
  model.markSessionSeenOnOpen(row);
  await model.acknowledgeVisibleSession(row);
  assert.deepEqual([io.frames, io.posts], [[], []]);
  assert.equal(model.sessions[0], newer);
});

test('B33 switching to manual mode cancels an automatic HTTP operation before a late success', async t => {
  const { model, row, io, manual, unread } = fixture(t, '', true);
  const gate = Promise.withResolvers();
  io.reply = () => gate.promise;
  const pending = model.acknowledgeVisibleSession(row);
  assert.equal(io.posts.length, 1);
  manual(true);
  gate.resolve({ ok: true, recorded: true });
  await pending;
  unread();
});

test('B33 a socket handoff retires the old timer and its exact provisional legacy row', async t => {
  const { model, row, io, unread, confirm } = fixture(t, '', true);
  model.markSessionSeenOnOpen(row);
  assert.equal(model.sessions[0].state, 'idle');
  model.repository.transport = { send: () => true };
  await confirm();
  assert.equal(io.posts.length, 0);
  unread();
});

test('B33 a recorded projected result waits for the Hub list without resubmitting or inventing a rank', async t => {
  const { model, row, io } = fixture(t);
  io.reply = async () => ({ ok: true, recorded: true });
  await model.acknowledgeVisibleSession(row);
  assert.equal(model.selected.raw, row.raw);
  await model.acknowledgeVisibleSession(model.selected);
  assert.equal(io.posts.length, 1);
  const next = row.copy();
  next.raw = JSON.stringify({ ...row.data(), updated_at: '2026-12-19T06:00:00.123456781Z' });
  model.sessions = [next];
  model.selected = next;
  await model.acknowledgeVisibleSession(next);
  assert.equal(io.posts.length, 2, 'the next result needs its own receipt');
});

test('B33 an authoritative seen projection wins over a contradictory legacy unread flag', async t => {
  const { model, row, io } = fixture(t);
  row.raw = JSON.stringify({ ...row.data(), view: { phase: 'idle', reason: { kind: 'seen' }, rank: 41 } });
  model.markSessionSeenOnOpen(row);
  await model.acknowledgeVisibleSession(row);
  assert.deepEqual([io.frames, io.posts], [[], []]);
});

test('B33 an inactive hello defers one policy read until the first automatic look', async t => {
  const { model, row, io, unread } = fixture(t);
  model.chatVisible = false;
  const { gate, reads } = await startReadPolicy(model);
  assert.equal(reads(), 0);
  model.chatVisible = true;
  model.markSessionSeenOnOpen(row);
  await model.acknowledgeVisibleSession(row);
  assert.equal(reads(), 1);
  gate.resolve({ manual: true, can_write: true });
  await drain();
  assert.deepEqual([io.frames, io.posts], [[], []]);
  unread();
});

test('B33 a side overlay of a detached manager view inherits root manual read policy across multiple parent hops', async t => {
  const { model, row, manual } = fixture(t);
  const detached = fixturePeer(t, model, row, model.profile.id);
  const overlay = fixturePeer(t, detached.model, row, model.profile.id);
  let wsFrames = 0;
  overlay.model.repository.transport = { send() { wsFrames++; return true; } };
  manual(true);
  overlay.model.markSessionSeenOnOpen(overlay.row);
  await overlay.model.acknowledgeVisibleSession(overlay.row);
  assert.deepEqual({ wsFrames, httpPosts: overlay.count() }, { wsFrames: 0, httpPosts: 0 });
  manual(false);
  await overlay.model.acknowledgeVisibleSession(overlay.row);
  assert.equal(overlay.count(), 1, 'disabling root manual policy re-enables receipts on nested overlays');
});
