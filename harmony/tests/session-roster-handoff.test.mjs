import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure } = await import('client-boundary:../platform/HubTransport');
const createClient = testFixture(ClientModel, stopClientTimers);
const drain = () => new Promise(resolve => setImmediate(resolve));
const page = id => ({ sessions: [{ machine_id: 'desk', session_id: id, manager: 'work' }], revision: id, total: 1 });
const assistant = id => ({ conversations: [{ id: 'chat-' + id, machine_id: 'desk' }] });

// Only the transport and unrelated workspaces are doubles. Closing the old
// socket does not retract an HTTP response already waiting for a continuation.
function route(id, respond = () => undefined) {
  const paths = [];
  return {
    paths,
    sessionReads: () => paths.filter(path => path.startsWith('/api/v1/sessions')),
    close() {},
    async request(path) {
      paths.push(path);
      const reply = await respond(path);
      if (reply !== undefined) return JSON.stringify(reply);
      if (path.startsWith('/api/v1/sessions')) return JSON.stringify(page(id));
      if (path === '/api/v1/assistant') return JSON.stringify(assistant(id));
      if (path === '/api/v1/machines') return JSON.stringify({ machines: [] });
      return '{}';
    }
  };
}

function client(transport, paged = true) {
  const model = createClient();
  model.profile = new HubProfile('workspace');
  model.profile.hubId = 'hub';
  model.profile.manager = 'work';
  model.profiles = [model.profile];
  model.connected = true;
  model.features = paged ? ['sessions_list'] : [];
  const repo = new HubRepository({ managerId: 'work' }, undefined, () => {}, 'work', transport);
  model.repository = repo;
  const failures = [];
  model.failure = error => failures.push(error.message);
  model.refreshPhoneList = model.refreshAgentsDisplay = model.refreshTurnChangesSettings =
    model.refreshTodayTokens = model.refreshNavigation = async () => {};
  model.readInteractionSnapshot = async () => [];
  return { model, repo, failures };
}

test('B31 a new route reads its own pages once and a late old reply cannot roll back its revision', async () => {
  const blocked = Promise.withResolvers();
  const old = route('old', () => blocked.promise);
  const fresh = route('fresh');
  const { repo } = client(old);
  const initial = Promise.allSettled([repo.sessions(true), repo.sessions(true)]);
  assert.equal(old.sessionReads().length, 1);
  repo.replaceTransport(fresh);
  const current = Promise.all([repo.sessions(true), repo.sessions(true)]);
  await drain();
  const beforeOldSettled = fresh.sessionReads().length;
  blocked.resolve(page('old'));
  await initial;
  const results = await current;
  assert.deepEqual([beforeOldSettled, ...results.map(rows => rows[0].id), repo.sessionListRevision],
    [1, 'fresh', 'fresh', 'fresh']);
  await repo.sessions(true);
  assert.match(fresh.sessionReads().at(-1), /[?&]since=fresh(?:&|$)/);
});

test('B31 an obsolete cursor cannot continue on the replacement route', async () => {
  const blocked = Promise.withResolvers();
  const { repo } = client(route('old', () => blocked.promise));
  const oldRead = Promise.allSettled([repo.sessions(true)]);
  const fresh = route('fresh');
  repo.replaceTransport(fresh);
  blocked.resolve({ ...page('old'), has_more: true, next_cursor: 'retired/cursor', total: 2 });
  await oldRead;
  assert.deepEqual(fresh.sessionReads(), []);
  assert.equal(repo.sessionListRevision, '');
});

test('B31 an obsolete 409 cannot restart a full session scan on the replacement route', async () => {
  const blocked = Promise.withResolvers();
  const { repo } = client(route('old', () => blocked.promise));
  const oldRead = Promise.allSettled([repo.sessions(true)]);
  const fresh = route('fresh');
  repo.replaceTransport(fresh);
  blocked.reject(new HttpFailure(409, 'revision_expired'));
  await oldRead;
  assert.deepEqual(fresh.sessionReads(), []);
  assert.equal(repo.sessionListRevision, '');
});

test('B31 a late legacy roster never publishes stale sessions or persists a mixed-route snapshot', async () => {
  const blocked = Promise.withResolvers();
  const { model, repo, failures } = client(route('old', path => path === '/api/v1/assistant' ? blocked.promise : undefined), false);
  const read = model.refresh();
  const fresh = route('fresh');
  repo.replaceTransport(fresh);
  blocked.resolve(assistant('old'));
  await read;
  assert.deepEqual({
    sessions: model.sessions.map(row => row.id), chats: model.conversations.map(row => row.id),
    snapshots: (await model.local.keys('snapshot:')).length, reads: fresh.paths, busy: model.busy, failures
  }, { sessions: [], chats: [], snapshots: 0, reads: [], busy: false, failures: [] });
});

test('B31 an old transport failure cannot put the healthy new route into the failure path', async () => {
  const blocked = Promise.withResolvers();
  const { model, repo, failures } = client(route('old', path => path === '/api/v1/assistant' ? blocked.promise : undefined), false);
  const read = model.refresh();
  repo.replaceTransport(route('fresh'));
  blocked.reject(new Error('retired transport'));
  await read;
  assert.deepEqual(failures, []);
  assert.equal(model.busy, false);
});

test('B31 a replacement refresh starts immediately and owns busy state through the old completion', async () => {
  const first = Promise.withResolvers(), second = Promise.withResolvers();
  const old = route('old', path => path === '/api/v1/assistant' ? first.promise : undefined);
  const fresh = route('fresh', path => path === '/api/v1/assistant' ? second.promise : undefined);
  const { model, repo, failures } = client(old, false);
  const stale = model.refresh();
  repo.replaceTransport(fresh);
  const replacement = Promise.all([model.refresh(), model.refresh()]);
  first.resolve(assistant('old'));
  await stale;
  const during = [fresh.sessionReads().length, model.busy, model.sessions.length, model.conversations.length];
  second.resolve(assistant('fresh'));
  await replacement;
  assert.deepEqual(during, [1, true, 0, 0]);
  assert.deepEqual(model.sessions.map(row => row.id), ['fresh']);
  assert.deepEqual(model.conversations.map(row => row.id), ['chat-fresh']);
  assert.equal(model.busy, false);
  assert.deepEqual(failures, []);
});

test('B31 one successful hello hydration covers only its route, including a same-generation handoff', async () => {
  const old = route('old');
  const fresh = route('fresh', path => path.includes('since=old') ?
    { ...page('fresh'), remove: [JSON.stringify(['desk', 'old'])] } : undefined);
  const { model, repo, failures } = client(old);
  const hello = () => model.hydrateSessionListAfterHello(model.connectionGeneration(), model.scope());
  await hello();
  await hello();
  assert.equal(old.sessionReads().length, 1);
  repo.replaceTransport(fresh);
  model.sessionStore.resetRefreshThrottles();
  await Promise.all([hello(), hello()]);
  assert.deepEqual([fresh.sessionReads().length, model.sessions[0]?.id, failures], [1, 'fresh', []]);
  assert.match(fresh.sessionReads()[0], /[?&]since=old(?:&|$)/);
});

test('B31 a new push must not wait for an unresolved refresh on a retired route', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 100000 });
  const blocked = Promise.withResolvers();
  const { model, repo } = client(route('old', path => path === '/api/v1/assistant' ? blocked.promise : undefined));
  const stale = model.refresh();
  const fresh = route('fresh');
  repo.replaceTransport(fresh);
  model.event(JSON.stringify({ type: 'sessions_list', revision: 'fresh' }));
  t.mock.timers.tick(100);
  await drain();
  const started = fresh.sessionReads().length;
  blocked.resolve(assistant('old'));
  await stale;
  await drain();
  assert.equal(started, 1);
});

for (const urgent of [false, true]) {
  test('B31 continuous ' + (urgent ? 'interactive' : 'background') + ' pushes cannot postpone a first refresh indefinitely', async t => {
    t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 100000 });
    const transport = route('live');
    const { model, failures } = client(transport);
    const reads = [], pending = [];
    const refresh = model.refresh.bind(model);
    model.refresh = background => {
      reads.push([Date.now() - 100000, background]);
      const job = refresh(background);
      pending.push(job);
      return job;
    };
    for (let i = 0; i < 20; i++) {
      model.event(JSON.stringify({ type: urgent ? 'interactions' : 'sessions_list', revision: 'v' + i }));
      t.mock.timers.tick(50);
      await drain();
      await Promise.all(pending);
    }
    assert.deepEqual(reads[0], [100, !urgent]);
    assert.equal(transport.sessionReads().length, reads.length);
    if (!urgent) assert.deepEqual(reads, [[100, true], [900, true]]);
    assert.deepEqual(failures, []);
  });
}

test('B31 a queued old-route timer cannot dispatch on the new route', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 100000 });
  const { model, repo } = client(route('old'));
  model.event(JSON.stringify({ type: 'sessions_list', revision: 'obsolete' }));
  const fresh = route('fresh');
  repo.replaceTransport(fresh);
  t.mock.timers.tick(100);
  await drain();
  assert.deepEqual(fresh.paths, []);
});

test('B31 an urgent interaction advances a throttled background refresh without subsequent deferral', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 100000 });
  const { model } = client(route('live'));
  const reads = [], pending = [];
  const refresh = model.refresh.bind(model);
  model.refresh = background => {
    reads.push([Date.now() - 100000, background]);
    const job = refresh(background);
    pending.push(job);
    return job;
  };
  const push = type => model.event(JSON.stringify({ type, revision: 'changed' }));
  push('sessions_list');
  t.mock.timers.tick(100);
  await drain();
  await Promise.all(pending);
  push('sessions_list');
  t.mock.timers.tick(50);
  push('interactions');
  t.mock.timers.tick(50);
  push('interactions');
  push('sessions_list');
  t.mock.timers.tick(50);
  await drain();
  await Promise.all(pending);
  assert.deepEqual(reads, [[100, true], [250, false]]);
});

test('B31 a closed repository never advances its revision from an outstanding page', async () => {
  const blocked = Promise.withResolvers();
  const { repo } = client(route('old', () => blocked.promise));
  const read = Promise.allSettled([repo.sessions(true)]);
  repo.close();
  blocked.resolve(page('obsolete'));
  await read;
  assert.equal(repo.sessionListRevision, '');
});

test('B31 an old hello awaiting its roster cannot suppress the replacement hello or its pushes', async () => {
  const blocked = Promise.withResolvers();
  const { model, repo, failures } = client(route('old', path => path === '/api/v1/assistant' ? blocked.promise : undefined));
  const hello = () => model.hydrateSessionListAfterHello(model.connectionGeneration(), model.scope());
  const previous = hello();
  assert.equal(model.sessionStore.isHydratingSessionList(), true);
  const fresh = route('fresh');
  repo.replaceTransport(fresh);
  model.sessionStore.resetRefreshThrottles();
  const staleGateOpen = model.sessionStore.isHydratingSessionList();
  const next = hello();
  await drain();
  const started = fresh.sessionReads().length;
  blocked.resolve(assistant('old'));
  await Promise.all([previous, next]);
  assert.deepEqual([staleGateOpen, started, model.sessions[0]?.id, failures], [false, 1, 'fresh', []]);
});

test('B31 the aggregate directory does not join a retired pass or let it release a successor', async () => {
  const first = Promise.withResolvers(), second = Promise.withResolvers();
  const old = route('old', path => path === '/api/v1/assistant' ? first.promise : undefined);
  const fresh = route('fresh', path => path === '/api/v1/assistant' ? second.promise : undefined);
  const { model, repo, failures } = client(old, false);
  const previous = model.refreshDirectory();
  await drain();
  assert.equal(old.sessionReads().length, 1);
  repo.replaceTransport(fresh);
  const next = Promise.all([model.refreshDirectory(), model.refreshDirectory()]);
  await drain();
  first.resolve(assistant('old'));
  await previous;
  const during = [fresh.sessionReads().length, model.directoryLoading, model.directoryReady];
  second.resolve(assistant('fresh'));
  await next;
  assert.deepEqual(during, [1, true, false]);
  assert.deepEqual(model.directorySessions.map(row => row.id), ['fresh']);
  assert.deepEqual([model.directoryLoading, model.directoryReady, failures], [false, true, []]);
});

test('B31 a retired manager roster cannot change the default manager after handoff', async () => {
  const first = Promise.withResolvers();
  const old = route('old', () => first.promise);
  const fresh = route('fresh', () => ({ managers: [{ id: 'work' }], default: 'work' }));
  const { model, repo } = client(old);
  const previous = model.refreshManagerRoster();
  repo.replaceTransport(fresh);
  await model.refreshManagerRoster();
  first.resolve({ managers: [{ id: 'retired' }], default: 'retired' });
  await previous;
  assert.deepEqual([model.rosterDefaultId, model.managers.map(row => row.id)], ['work', ['work']]);
});

test('B31 a late assistant reply from a closed route cannot replace the current chat total', async () => {
  const blocked = Promise.withResolvers();
  const { model, repo } = client(route('old', path => path === '/api/v1/assistant' ? blocked.promise : undefined), false);
  model.event(JSON.stringify({ type: 'assistant_settings', manager: 'work', sidebar: { unarchived_chat_count: 7 } }));
  assert.equal(model.allChatsTotal(), '7');
  const read = model.refresh();
  await drain();
  repo.close();
  blocked.resolve({ manager: 'work', sidebar: { unarchived_chat_count: 12 } });
  await read;
  assert.equal(model.allChatsTotal(), '7');
});

test('B31 history release cannot replay a background push captured on an old route', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 100000 });
  const old = route('old'), fresh = route('fresh');
  const { model, repo } = client(old);
  model.transcript = {
    readingHistory: true,
    holdHistoryRendering() { return () => { this.readingHistory = false; }; }
  };
  const release = model.holdHistoryRendering();
  model.event(JSON.stringify({ type: 'sessions_list', revision: 'old' }));
  t.mock.timers.tick(100);
  await drain();
  assert.equal(model.sessionStore.heldRefresh, true);
  assert.deepEqual(old.paths, []);
  repo.replaceTransport(fresh);
  release();
  t.mock.timers.tick(100);
  await drain();
  assert.deepEqual(fresh.paths, []);
});

test('B31 a burst while a roster is in flight queues a single trailing refresh with urgent priority', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 100000 });
  const first = Promise.withResolvers();
  const transport = route('live', path => path === '/api/v1/assistant' ? first.promise : undefined);
  const { model, failures } = client(transport);
  const initial = model.refresh();
  const calls = [], work = [];
  const refresh = model.refresh.bind(model);
  model.refresh = background => {
    calls.push(background);
    const job = refresh(background);
    work.push(job);
    return job;
  };
  for (const type of ['sessions_list', 'interactions', 'interactions', 'sessions_list']) {
    model.event(JSON.stringify({ type, revision: 'changed' }));
    t.mock.timers.tick(100);
    await drain();
  }
  assert.equal(transport.sessionReads().length, 1);
  first.resolve(assistant('live'));
  await initial;
  await drain();
  await Promise.all(work);
  assert.deepEqual(calls, [false]);
  assert.deepEqual([transport.sessionReads().length, failures], [2, []]);
});

function details(title, state) {
  return { machine_id: 'desk', session_id: 'chat', manager: 'work', title, state, queued: [title + ' queued'] };
}

function detailPage(...sessions) {
  return { sessions, revision: 'detail', total: sessions.length, remove: [], has_more: false };
}

function seedDetail(model, row = details('initial', 'working')) {
  model.selected = ResourceRow.from(row, 'session');
  model.selected.group = model.profile.id;
  model.sessions = [model.selected];
  model.publishDirectory();
}

// Accept the historical stub only in race tests, so both revisions reach the
// same delivery barrier. The independent wire tests below enforce the Go API.
function detailRoute(gate) {
  return route('stub', async path => {
    const row = await gate.promise;
    return path === '/api/v1/sessions/desk/chat' ? { session: row } : detailPage(row);
  });
}

function detailClient() {
  const first = Promise.withResolvers();
  const old = detailRoute(first);
  const { model, repo, failures } = client(old, false);
  model.features = ['sessions_lookup'];
  seedDetail(model);
  const pending = model.refreshSessionDetail();
  assert.equal(old.paths.length, 1);
  return { model, repo, failures, first, old, pending };
}

function assertDetails(model, title, state) {
  const rows = [model.selected, model.sessions[0], model.directorySessions[0]];
  assert.deepEqual(rows.map(row => [row.title, row.state, row.data().queued]),
    rows.map(() => [title, state, [title + ' queued']]));
}

test('B31 detail an obsolete detail cannot overwrite a replacement roster or its projected queue', async () => {
  const { model, repo, failures, first, pending } = detailClient();
  repo.replaceTransport(route('fresh', path => path === '/api/v1/sessions' ?
    { sessions: [details('new', 'unread')] } : undefined));
  await model.refresh();
  assert.deepEqual(failures, []);
  assertDetails(model, 'new', 'unread');
  first.resolve(details('old', 'idle'));
  const landed = await pending;
  assertDetails(model, 'new', 'unread');
  assert.equal(landed, false);
});

test('B31 detail handoff admits a new detail immediately and old completion cannot release its slot', async () => {
  const { model, repo, first, old, pending } = detailClient();
  assert.equal(await model.refreshSessionDetail(), false);
  assert.equal(old.paths.length, 1);
  const second = Promise.withResolvers();
  const fresh = detailRoute(second);
  repo.replaceTransport(fresh);
  const successor = model.refreshSessionDetail();
  const admits = fresh.paths.length;
  first.resolve(details('old', 'idle'));
  const stale = await pending;
  const duplicate = model.refreshSessionDetail();
  second.resolve(details('new', 'unread'));
  assert.deepEqual([admits, stale, await successor, await duplicate, fresh.paths.length], [1, false, true, false, 1]);
  assertDetails(model, 'new', 'unread');
});

test('B31 detail close invalidates the outstanding read before replacing the transport object', async () => {
  const { model, repo, first, pending } = detailClient();
  repo.close();
  first.resolve(details('old', 'idle'));
  const landed = await pending;
  assertDetails(model, 'initial', 'working');
  assert.equal(landed, false);
});

for (const id of ['chat', 'old/session@child?exact&+']) {
  test('B31 detail reads a full Go sessions_lookup page by exact machine and session for ' + id, async () => {
    const row = { ...details('full', 'working'), session_id: id, context_breakdown: { input: 99 } };
    const paths = [];
    const transport = {
      async request(path, method) {
        paths.push([path, method]);
        if (!path.startsWith('/api/v1/sessions?')) throw new HttpFailure(405, 'method_not_allowed');
        return JSON.stringify(detailPage(row));
      }
    };
    const { model, repo } = client(transport);
    model.features = ['sessions_list', 'sessions_lookup'];
    seedDetail(model, { ...details('summary', 'idle'), session_id: id });
    const loaded = await model.refreshSessionDetail();
    assert.equal(paths.length, 1);
    const [path, method] = paths[0];
    assert.equal(method, 'GET');
    assert.equal(path.split('?')[0], '/api/v1/sessions');
    const query = new URLSearchParams(path.split('?')[1]);
    assert.deepEqual([query.get('summary'), query.get('machine_id'), query.get('session_id')], ['0', 'desk', id]);
    assert.equal(loaded, true);
    assertDetails(model, 'full', 'working');
    assert.equal(model.selected.data().context_breakdown.input, 99);
    assert.equal(repo.sessionListRevision, '', 'one detail must never become the complete roster checkpoint');
  });
}

test('B31 detail exact lookup refuses mismatched machine, session, manager, partial pages and legacy singleton stubs', async () => {
  const row = details('wrong', 'idle');
  const replies = [
    detailPage({ ...row, machine_id: 'elsewhere' }), detailPage({ ...row, session_id: 'other' }),
    detailPage({ ...row, manager: 'other' }), detailPage({ ...row, waiting: false }),
    detailPage(row, row), { ...detailPage(row), has_more: true, next_cursor: 'more' },
    { ...detailPage(row), remove: ['foreign'] }, { session: row }
  ];
  const transport = route('wrong', () => replies.shift());
  const { model } = client(transport);
  model.features = ['sessions_lookup'];
  seedDetail(model);
  for (const _ of replies.slice()) {
    assert.equal(await model.refreshSessionDetail(), false);
    assertDetails(model, 'initial', 'working');
  }
  assert.equal(replies.length, 0);
});

test('B31 detail legacy search follows machine cursors, retries a renamed title and never matches by title alone', async () => {
  const transport = route('legacy', path => {
    if (!path.startsWith('/api/v1/sessions?')) throw new HttpFailure(405, 'method_not_allowed');
    const query = new URLSearchParams(path.split('?')[1]);
    if (query.has('q')) return detailPage({ ...details('initial', 'wrong'), session_id: 'duplicate-title' });
    if (!query.has('cursor')) return {
      ...detailPage({ ...details('wrong', 'wrong'), machine_id: 'other' }),
      total: 2, has_more: true, next_cursor: 'after/a+b'
    };
    return { ...detailPage(details('renamed', 'unread')), total: 2 };
  });
  const { model } = client(transport);
  seedDetail(model);
  assert.equal(await model.refreshSessionDetail(), true);
  assertDetails(model, 'renamed', 'unread');
  const reads = transport.paths.map(path => new URLSearchParams(path.split('?')[1]));
  assert.deepEqual(reads.map(query => [query.get('q'), query.get('cursor')]),
    [['initial', null], [null, null], [null, 'after/a+b']]);
  for (const query of reads) {
    assert.deepEqual([query.get('machine_id'), query.get('limit'), query.get('summary'), query.get('session_id')],
      ['desk', '50', '0', null]);
  }
});

test('B31 detail a cycling legacy cursor stops before a repeated read and publishes nothing', async () => {
  const transport = route('legacy', () => ({ ...detailPage(), has_more: true, next_cursor: 'loop' }));
  const { model } = client(transport);
  seedDetail(model);
  assert.equal(await model.refreshSessionDetail(), false);
  assert.equal(transport.paths.length, 2);
  assertDetails(model, 'initial', 'working');
});

for (const phase of ['lookup', 'info', 'archive', 'fallback']) {
  test('B31 detail a retired ' + phase + ' may neither resolve a deep link nor continue on another route', async () => {
    const blocked = Promise.withResolvers();
    const old = route('old', path => {
      if (path.includes('?summary=')) return phase === 'lookup' ? blocked.promise : { sessions: [] };
      if (path.endsWith('/info')) {
        if (phase === 'archive') throw new HttpFailure(404, 'not_found');
        return blocked.promise;
      }
      if (path.includes('/archived?')) return blocked.promise;
    });
    const { model, repo } = client(old);
    model.features = ['sessions_lookup', 'agent_session_archives'];
    const pending = model.resolveSessionByIds('desk', 'deadbeef', true);
    await drain();
    assert.equal(old.paths.length, phase === 'lookup' ? 1 : phase === 'archive' ? 3 : 2);
    const fresh = route('fresh');
    repo.replaceTransport(fresh);
    const row = { session_id: phase === 'archive' ? 'deadbeef-long' : 'deadbeef', machine_id: 'desk', archived: true };
    if (phase === 'fallback') blocked.reject(new HttpFailure(404, 'not_found'));
    else if (phase === 'info') blocked.resolve(row);
    else blocked.resolve(detailPage(row));
    const resolved = await pending;
    assert.deepEqual([resolved?.id, fresh.paths], [undefined, []]);
  });
}

test('B31 detail an archived info reply cannot redirect a link to another machine or session', async () => {
  const transport = route('legacy', path => path.endsWith('/info') ?
    { session_id: 'other', machine_id: 'other', archived: true } : detailPage());
  const { model } = client(transport);
  model.features = ['sessions_lookup', 'agent_session_archives'];
  const row = await model.resolveSessionByIds('desk', 'deadbeef', true);
  assert.equal(row?.id, undefined);
});

for (const os of ['linux', 'macos']) {
  test('B31 detail a ' + os + ' machine read cannot join or cache a response from the retired route', async () => {
    const blocked = Promise.withResolvers();
    const old = route('old', () => blocked.promise);
    const { model, repo } = client(old);
    const machine = ResourceRow.from({ id: 'desk', os }, 'machine');
    const previous = Promise.all([model.prefetchComputerStatus(machine), model.prefetchComputerStatus(machine)]);
    assert.equal(old.paths.length, 1);
    const fresh = route('fresh', () => ({ owner: 'new' }));
    repo.replaceTransport(fresh);
    const successor = model.prefetchComputerStatus(machine);
    await drain();
    const started = fresh.paths.length;
    blocked.resolve({ owner: 'old' });
    assert.deepEqual([started, await previous, await successor, model.cachedComputerStatus(machine)],
      [1, [undefined, undefined], { owner: 'new' }, { owner: 'new' }]);
  });
}

test('B31 detail a superseded machine status cannot overwrite a later forced read', async () => {
  const blocked = Promise.withResolvers();
  let calls = 0;
  const { model } = client(route('live', () => ++calls === 1 ? blocked.promise : { owner: 'new' }));
  const machine = ResourceRow.from({ id: 'desk', os: 'linux' }, 'machine');
  const previous = model.prefetchComputerStatus(machine);
  const latest = await model.prefetchComputerStatus(machine, true);
  assert.deepEqual(latest, { owner: 'new' });
  blocked.resolve({ owner: 'old' });
  assert.deepEqual([await previous, model.cachedComputerStatus(machine)], [undefined, latest]);
});

test('B31 detail explicit machine cache invalidation also retires the pending response', async () => {
  const blocked = Promise.withResolvers();
  const { model } = client(route('live', () => blocked.promise));
  const machine = ResourceRow.from({ id: 'desk', os: 'linux' }, 'machine');
  const previous = model.prefetchComputerStatus(machine);
  model.invalidateComputerStatus(machine.id);
  blocked.resolve({ owner: 'old' });
  assert.deepEqual([await previous, model.cachedComputerStatus(machine)], [undefined, undefined]);
});

test('B31 detail a stale detail GET on the same transport cannot overwrite a newer roster refresh', async () => {
  const blocked = Promise.withResolvers();
  let rosterState = 'unread';
  const transport = route('same', path => {
    if (path.startsWith('/api/v1/sessions?')) return blocked.promise;
    if (path === '/api/v1/sessions') {
      return {
        sessions: [{
          ...details('new', rosterState),
          capabilities: { read: true, send: false },
          updated_at: '2026-12-19T06:00:05Z'
        }]
      };
    }
    return undefined;
  });
  const { model, failures } = client(transport, false);
  model.features = ['sessions_lookup'];
  seedDetail(model, { ...details('initial', 'working'), capabilities: { read: true, send: true }, updated_at: '2026-12-19T06:00:01Z' });
  const pending = model.refreshSessionDetail();
  assert.equal(transport.paths.length, 1);
  await model.refresh();
  assert.deepEqual(failures, []);
  assertDetails(model, 'new', 'unread');
  assert.equal(model.selected.data().capabilities.send, false);
  blocked.resolve(detailPage({
    ...details('old', 'idle'),
    capabilities: { read: true, send: true },
    updated_at: '2026-12-19T06:00:01Z'
  }));
  const landed = await pending;
  assert.equal(landed, false, 'stale detail started before a newer same-transport refresh must be dropped');
  assertDetails(model, 'new', 'unread');
  assert.equal(model.selected.data().capabilities.send, false);
});

function handoffRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (s + 0x6D2B79F5) >>> 0;
    let r = Math.imul(s ^ (s >>> 15), 1 | s);
    r = (r + Math.imul(r ^ (r >>> 7), 61 | r)) ^ r;
    return ((r ^ (r >>> 14)) >>> 0) / 4294967296;
  };
}

test('B31 64-seed transport handoff, stale epoch rejection and manual read-policy concurrency model', async () => {
  const coverage = {
    staleRosterDropped: 0,
    staleDetailDropped: 0,
    sameTransportStaleDetailDropped: 0,
    staleManagerDropped: 0,
    staleFailureIgnored: 0,
    manualSuppressed: 0,
    currentApplied: 0
  };

  for (let seed = 1; seed <= 64; seed++) {
    const rng = handoffRng(seed * 5381 + 7);
    let currentEpoch = 0;
    let sameTransportRev = 0;
    let manualRead = false;
    let seenPosts = 0;
    let seenFrames = 0;
    const inflight = []; // { epoch, rev, kind, gate }

    const makeTransport = epoch => ({
      close() {},
      send(frame) {
        if (JSON.parse(frame).type === 'seen') seenFrames++;
        return true;
      },
      async request(path, method) {
        if (path.endsWith('/seen') && method === 'POST') {
          seenPosts++;
          return JSON.stringify({ ok: true, recorded: true });
        }
        if (path === '/api/v1/read-settings') {
          return JSON.stringify({ manual: manualRead, can_write: true });
        }
        const gate = Promise.withResolvers();
        let kind = 'other';
        if (path.startsWith('/api/v1/sessions?')) kind = 'detail';
        else if (path.startsWith('/api/v1/sessions')) kind = 'roster';
        else if (path === '/api/v1/assistant') kind = 'assistant';
        else if (path === '/api/v1/managers') kind = 'managers';
        const rev = (kind === 'roster' || kind === 'detail') ? ++sameTransportRev : sameTransportRev;
        inflight.push({ epoch, rev, kind, gate });
        return JSON.stringify(await gate.promise);
      }
    });

    const { model, repo, failures } = client(makeTransport(0), false);
    model.features = ['sessions_lookup'];
    model.chatVisible = true;
    seedDetail(model, { ...details('e0-r0', 'unread'), unread: true, updated_at: '2026-12-19T06:00:00.000000001Z' });
    let appliedEpoch = 0;
    let appliedRosterOrder = 0;
    let appliedManagerEpoch = 0;
    const jobs = [];

    const assertStateInvariants = (stepLabel, req) => {
      for (const candidate of [model.selected, model.sessions[0]]) {
        const m = /^e(\d+)-r(\d+)$/.exec(candidate?.title || '');
        if (!m) continue;
        const obsEpoch = Number(m[1]);
        const obsOrder = obsEpoch * 1000 + Number(m[2]);
        assert.ok(obsEpoch >= appliedEpoch,
          `seed ${seed} ${stepLabel}: stale epoch rolled back title from e${appliedEpoch} to ${candidate.title}`);
        if (obsEpoch > appliedEpoch) {
          appliedEpoch = obsEpoch;
          appliedRosterOrder = 0;
        }
        if (req.kind === 'detail') {
          assert.ok(obsOrder >= appliedRosterOrder,
            `seed ${seed} ${stepLabel}: stale detail ${candidate.title} rolled back newer roster order ${appliedRosterOrder}`);
        } else if (req.kind === 'roster' && req.epoch === currentEpoch && obsOrder > appliedRosterOrder) {
          appliedRosterOrder = obsOrder;
        }
      }
      const mgrMatch = /^mgr-(\d+)$/.exec(model.rosterDefaultId || '');
      if (mgrMatch) {
        const observed = Number(mgrMatch[1]);
        assert.ok(observed >= appliedManagerEpoch,
          `seed ${seed} ${stepLabel}: stale manager roster rolled back default from mgr-${appliedManagerEpoch} to mgr-${observed}`);
        if (observed > appliedManagerEpoch) appliedManagerEpoch = observed;
      }
      assert.deepEqual(failures, [], `seed ${seed} ${stepLabel}: retired transport failure leaked into model.failure`);
    };

    const replyFor = (kind, epoch, rev) => {
      const order = epoch * 1000 + rev;
      const stamp = `2026-12-19T06:00:${String(Math.floor(order / 1000) % 60).padStart(2, '0')}.${String((order % 1000) + 1).padStart(9, '0')}Z`;
      if (kind === 'roster') return { sessions: [{ ...details(`e${epoch}-r${rev}`, 'unread'), unread: true, updated_at: stamp }] };
      if (kind === 'detail') return detailPage({ ...details(`e${epoch}-r${rev}`, 'working'), updated_at: stamp });
      if (kind === 'assistant') return assistant(`e${epoch}-r${rev}`);
      if (kind === 'managers') return { managers: [{ id: 'mgr-' + epoch }], default: 'mgr-' + epoch };
      return {};
    };

    for (let step = 0; step < 22; step++) {
      const roll = rng();
      if (roll < 0.22) {
        jobs.push(model.refresh());
      } else if (roll < 0.40) {
        jobs.push(model.refreshSessionDetail());
      } else if (roll < 0.50) {
        jobs.push(model.refreshManagerRoster());
      } else if (roll < 0.62) {
        // Advance transport epoch
        currentEpoch++;
        repo.replaceTransport(makeTransport(currentEpoch));
      } else if (roll < 0.86 && inflight.length > 0) {
        // Settle an arbitrary in-flight request (stale or current!) out of order.
        // Bias toward settling a newer same-transport roster BEFORE an older same-transport detail.
        let idx = Math.floor(rng() * inflight.length);
        const newerRosterIdx = inflight.findIndex(r => r.epoch === currentEpoch && r.kind === 'roster');
        const olderDetailIdx = inflight.findIndex(r => r.epoch === currentEpoch && r.kind === 'detail');
        if (newerRosterIdx >= 0 && olderDetailIdx >= 0 && inflight[olderDetailIdx].rev < inflight[newerRosterIdx].rev && rng() < 0.6) {
          idx = newerRosterIdx;
        }
        const req = inflight.splice(idx, 1)[0];
        const stale = req.epoch < currentEpoch;
        const reqOrder = req.epoch * 1000 + req.rev;
        const sameTransportStaleDetail = !stale && req.kind === 'detail' && reqOrder < appliedRosterOrder;
        if (stale && rng() < 0.35) {
          req.gate.reject(new Error('retired_transport_' + req.epoch));
          coverage.staleFailureIgnored++;
        } else {
          req.gate.resolve(replyFor(req.kind, req.epoch, req.rev));
          if (stale) {
            if (req.kind === 'roster' || req.kind === 'assistant') coverage.staleRosterDropped++;
            else if (req.kind === 'detail') coverage.staleDetailDropped++;
            else if (req.kind === 'managers') coverage.staleManagerDropped++;
          } else if (sameTransportStaleDetail) {
            coverage.sameTransportStaleDetailDropped++;
          } else {
            coverage.currentApplied++;
          }
        }
        await drain();
        assertStateInvariants(`step=${step}`, req);
      } else {
        // Toggle read_settings manual policy and exercise automatic seen suppression
        manualRead = !manualRead;
        model.event(JSON.stringify({ type: 'read_settings', manual: manualRead }));
        if (manualRead && model.selected) {
          const beforePosts = seenPosts, beforeFrames = seenFrames;
          model.markSessionSeenOnOpen(model.selected);
          await model.acknowledgeVisibleSession(model.selected);
          assert.deepEqual([seenPosts, seenFrames], [beforePosts, beforeFrames],
            `seed ${seed} step ${step}: manual read policy must suppress automatic /seen writes`);
          coverage.manualSuppressed++;
        }
      }
    }

    // Drain all remaining in-flight responses in random order, still checking monotonicity.
    while (inflight.length > 0) {
      const req = inflight.splice(Math.floor(rng() * inflight.length), 1)[0];
      const stale = req.epoch < currentEpoch;
      const reqOrder = req.epoch * 1000 + req.rev;
      if (!stale && req.kind === 'detail' && reqOrder < appliedRosterOrder) {
        coverage.sameTransportStaleDetailDropped++;
      }
      req.gate.resolve(replyFor(req.kind, req.epoch, req.rev));
      await drain();
      assertStateInvariants('drain', req);
    }
    await Promise.allSettled(jobs);
    await drain();

    assert.equal(model.busy, false, `seed ${seed}: model.busy stuck true after quiescence`);
    assert.equal(model.directoryLoading, false, `seed ${seed}: directoryLoading stuck true after quiescence`);
    assert.deepEqual(failures, [], `seed ${seed}: unexpected model.failure`);
    model.clearPendingSeen();
    stopClientTimers(model);
  }

  for (const [metric, count] of Object.entries(coverage)) {
    assert.ok(count > 0, `anti-vacuity: expected ${metric} > 0 across 64 seeds, got ${count}`);
  }
});
