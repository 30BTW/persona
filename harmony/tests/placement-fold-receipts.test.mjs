import './support/client-model-host.mjs';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers, waitForRequest } from './support/test-resources.mjs';

// Keep the actual placement reader, wire decoder, patch builder and ClientModel callbacks.
registerHooks({
  resolve(id, context, next) {
    if (context.parentURL?.endsWith('/ClientModel.ets') &&
        /^\.\.\/core\/(UIPlacement|ConversationPlacements|SecondaryPlacements|TimelinePolicy|BackgroundFold)/.test(id))
      return resolveArkTSImport(id, context.parentURL);
    if (context.parentURL?.includes('/entry/src/main/ets/core/') && id.startsWith('.'))
      return resolveArkTSImport(id, context.parentURL);
    return next(id, context);
  }
});

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const owner = {kind: 'hub_public', hub_scope: 'hub-fold', manager_id: 'personal'};
const region = 'core/message.process-blocks', leaf = 'core/message.background-activity';
const hello = {hub_id: owner.hub_scope, ui_placements_owner: owner,
  features: ['ui_placements_v1', 'ui_placements_entry_presentation_v1', 'ui_placements_resolved_v1']};

function snapshot(visibility, revision) {
  const baseline = [{scope: 'global', region_id: region,
    entries: [{id: leaf, visibility, binding: {hosts: ['harmony']}}]}];
  return {
    layout: {owner, revision, baseline, overrides: []},
    recommendation: {digest: 'catalog', baseline},
    resolved: [{scope: 'harmony:compact', region_id: region, count_rule: 'none',
      entries: [{id: leaf, visibility, source: 'adopted'}]}]
  };
}

function modelFor(t) {
  const model = new ClientModel();
  t.after(() => stopClientTimers(model));
  model.profile.id = owner.hub_scope;
  model.profile.manager = owner.manager_id;
  model.connected = true;
  model.viewerRole = 'full';
  model.mainBackgroundFolded = true;
  model.repository = {call: async () => assert.fail('a managed fold must not fall back to a legacy PUT')};
  return model;
}

async function governed(t) {
  const model = modelFor(t);
  const started = Promise.withResolvers(), release = Promise.withResolvers();
  let current = snapshot('hidden', 'r1');
  const writes = [];
  await model.placementReads.connect(hello, owner.hub_scope, async () => current, async request => {
    writes.push(request);
    started.resolve();
    await release.promise;
    current = snapshot('pinned', 'r2');
    return current;
  });
  assert.equal(model.publicPlacementEditorStatus, 'ready');
  assert.equal(model.backgroundFoldEnabled(), true);
  const before = model.assistantSettingsRevision;
  const pending = model.setBackgroundFolded(false, 'compact');
  await waitForRequest(started.promise, pending);
  assert.equal(writes[0].revision, 'r1');
  assert.equal(writes[0].operations.at(-1).visibility, 'pinned');
  return {model, before, release, pending, writes};
}

for (const status of [409, 503]) {
  test('B43 fold rejects HTTP ' + status + ' and restores the canonical value and revision', async t => {
    const f = await governed(t);
    f.release.reject(Object.assign(new Error('write failed'), {status}));
    const saved = await f.pending;
    assert.equal(f.model.publicPlacementEditorStatus, status === 409 ? 'conflict' : 'unavailable');
    assert.deepEqual([saved, f.model.mainBackgroundFolded, f.model.backgroundFoldEnabled(),
      f.model.assistantSettingsRevision], [false, true, true, f.before]);
  });
}

test('B43 fold keeps a second toggle from claiming an unsubmitted save during a pending PATCH', async t => {
  const f = await governed(t);
  const second = f.model.setBackgroundFolded(true, 'compact');
  f.release.resolve();
  const results = await Promise.all([f.pending, second]);
  assert.deepEqual([f.writes.length, ...results, f.model.mainBackgroundFolded, f.model.backgroundFoldEnabled(),
    f.model.assistantSettingsRevision], [1, true, false, false, false, f.before + 1]);
});

test('B43 fold ignores a late receipt after the placement carrier and the active repository changed', async t => {
  const f = await governed(t);
  f.model.generation++;
  f.model.placementReads.disconnect();
  f.model.profile.id = 'new-profile';
  f.model.repository = {};
  f.model.mainBackgroundFolded = true;
  f.release.resolve();
  const saved = await f.pending;
  assert.deepEqual([saved, f.model.mainBackgroundFolded, f.model.assistantSettingsRevision], [false, true, f.before]);
});

test('B43 fold serializes the legacy PUT too, so an older response cannot undo a newer action', async t => {
  const model = modelFor(t);
  const release = Promise.withResolvers(), writes = [];
  model.repository.call = async (path, method, body) => {
    writes.push([path, method, body.main_background_folded]);
    if (writes.length === 1) await release.promise;
    return body;
  };
  const first = model.setBackgroundFolded(false);
  const second = model.setBackgroundFolded(true);
  release.resolve();
  const results = await Promise.all([first, second]);
  assert.deepEqual([writes, ...results, model.backgroundFoldEnabled()], [
    [['/api/v1/assistant?manager=personal', 'PUT', false]], true, false, false]);
});

test('B43 fold previews the change without mutating canonical settings while a receipt is pending', async t => {
  const f = await governed(t);
  const pendingValues = [f.model.backgroundFoldEnabled(), f.model.mainBackgroundFolded];
  f.release.resolve();
  await f.pending;
  assert.deepEqual(pendingValues, [false, true]);
});

test('B43 fold reconnecting the same carrier cannot confirm the previous connection’s edit', async t => {
  const f = await governed(t);
  await f.model.placementReads.connect(hello, owner.hub_scope, async () => snapshot('hidden', 'new-connection'));
  f.release.resolve();
  const saved = await f.pending;
  assert.deepEqual([saved, f.model.mainBackgroundFolded, f.model.assistantSettingsRevision], [false, true, f.before]);
});

test('B43 fold a temporarily unavailable placement owner must never route a write to the legacy endpoint', async t => {
  const model = modelFor(t), writes = [];
  await model.placementReads.connect(hello, owner.hub_scope, async () => undefined);
  assert.equal(model.publicPlacementEditorStatus, 'unavailable');
  model.repository.call = async (...args) => { writes.push(args[0]); return {main_background_folded: false}; };
  const saved = await model.setBackgroundFolded(false);
  assert.deepEqual([saved, writes, model.backgroundFoldEnabled()], [false, [], true]);
});

test('B43 fold a legacy reply contradicting the requested value cannot confirm a save', async t => {
  const model = modelFor(t);
  model.repository.call = async () => ({main_background_folded: true});
  const before = model.assistantSettingsRevision;
  const saved = await model.setBackgroundFolded(false);
  assert.deepEqual([saved, model.backgroundFoldEnabled(), model.assistantSettingsRevision], [false, true, before]);
});

test('P1 #1 fold reconciles active transcript back to canonical state when placement carrier drops mid-PATCH', async t => {
  const f = await governed(t);
  const foldModes = [];
  f.model.transcript = { setBackgroundFoldMode: (enabled) => { foldModes.push(enabled); } };
  f.model.backgroundFoldAppliedKey = 'false|none';
  // Carrier reconnects/becomes unavailable while PATCH is in flight -> edit.current() turns false.
  await f.model.placementReads.connect(hello, owner.hub_scope, async () => undefined);
  assert.equal(f.model.publicPlacementEditorStatus, 'unavailable');
  f.release.resolve();
  const saved = await f.pending;
  assert.equal(saved, false);
  assert.equal(f.model.backgroundFoldEnabled(), true, 'canonical fold state must stay folded');
  assert.equal(foldModes.at(-1), true, 'active transcript must reconcile back to canonical folded=true after carrier drop');
});

test('P1 #2 legacy reply omitting main_background_folded fails to confirm expand (false) but confirms fold (true)', async t => {
  const model = modelFor(t);
  model.repository.call = async () => ({});
  const before = model.assistantSettingsRevision;
  const expandSaved = await model.setBackgroundFolded(false);
  assert.deepEqual([expandSaved, model.mainBackgroundFolded, model.backgroundFoldEnabled(), model.assistantSettingsRevision],
    [false, true, true, before], 'omitted main_background_folded must NOT confirm expansion (false)');

  model.mainBackgroundFolded = false;
  const beforeFold = model.assistantSettingsRevision;
  const foldSaved = await model.setBackgroundFolded(true);
  assert.deepEqual([foldSaved, model.mainBackgroundFolded, model.backgroundFoldEnabled(), model.assistantSettingsRevision],
    [true, true, true, beforeFold + 1], 'omitted main_background_folded represents default folded=true and confirms fold');
});

for (const status of [404, 405, 501]) {
  test('confirmed legacy placement carrier (HTTP ' + status + ') allows background fold writes via legacy PUT', async t => {
    const model = modelFor(t);
    const writes = [];
    const foldModes = [];
    model.transcript = { setBackgroundFoldMode: (enabled) => { foldModes.push(enabled); } };
    model.repository.call = async (path, method, body) => {
      writes.push([path, method, body.main_background_folded]);
      return { manager: owner.manager_id, main_background_folded: body.main_background_folded };
    };
    await model.placementReads.connect(hello, owner.hub_scope, async () => {
      throw Object.assign(new Error('route absent'), { status });
    });
    assert.equal(model.publicPlacementEditorStatus, 'legacy');
    assert.equal(model.publicPlacementRead, undefined);

    const before = model.assistantSettingsRevision;
    const expanded = await model.setBackgroundFolded(false, 'compact');
    assert.deepEqual([expanded, model.mainBackgroundFolded, model.backgroundFoldEnabled(),
      model.assistantSettingsRevision, foldModes.at(-1)], [true, false, false, before + 1, false]);

    const folded = await model.setBackgroundFolded(true, 'compact');
    assert.deepEqual([folded, model.mainBackgroundFolded, model.backgroundFoldEnabled(),
      model.assistantSettingsRevision, foldModes.at(-1)], [true, true, true, before + 2, true]);

    assert.deepEqual(writes, [
      ['/api/v1/assistant?manager=personal', 'PUT', false],
      ['/api/v1/assistant?manager=personal', 'PUT', true],
    ]);
  });
}

test('rolling downgrade to HTTP 404 clears cached placement snapshot so legacy fold PUT succeeds', async t => {
  const model = modelFor(t);
  const writes = [];
  await model.placementReads.connect(hello, owner.hub_scope, async () => snapshot('pinned', 'r1'));
  assert.equal(model.publicPlacementEditorStatus, 'ready');
  assert.equal(model.backgroundFoldEnabled(), false);

  await model.placementReads.connect(hello, owner.hub_scope, async () => {
    throw Object.assign(new Error('downgraded'), { status: 404 });
  });
  assert.equal(model.publicPlacementEditorStatus, 'legacy');
  assert.equal(model.publicPlacementRead, undefined);
  assert.equal(model.backgroundFoldEnabled(), true);

  model.repository.call = async (path, method, body) => {
    writes.push([path, method, body.main_background_folded]);
    return { manager: owner.manager_id, main_background_folded: body.main_background_folded };
  };
  assert.equal(await model.setBackgroundFolded(false, 'compact'), true);
  assert.deepEqual([writes, model.mainBackgroundFolded, model.backgroundFoldEnabled()], [
    [['/api/v1/assistant?manager=personal', 'PUT', false]], false, false,
  ]);
});

test('rolling downgrade on PATCH HTTP 404 fails closed without replaying, clears stale read, and allows next explicit legacy PUT', async t => {
  const model = modelFor(t);
  const writes = [];
  const foldModes = [];
  model.transcript = { setBackgroundFoldMode: (enabled) => { foldModes.push(enabled); } };
  model.backgroundFoldAppliedKey = 'legacy:1:0';
  await model.placementReads.connect(hello, owner.hub_scope,
    async () => snapshot('hidden', 'r1'),
    async () => { throw Object.assign(new Error('route removed'), { status: 404 }); });
  model.repository.call = async (path, method, body) => {
    writes.push([path, method, body.main_background_folded]);
    return { manager: owner.manager_id, main_background_folded: body.main_background_folded };
  };
  const before = model.assistantSettingsRevision;
  assert.equal(await model.setBackgroundFolded(false, 'compact'), false);
  assert.deepEqual([model.publicPlacementEditorStatus, model.publicPlacementRead, writes,
    model.mainBackgroundFolded, model.backgroundFoldEnabled(), model.assistantSettingsRevision, foldModes.at(-1)],
    ['legacy', undefined, [], true, true, before, true]);

  assert.equal(await model.setBackgroundFolded(false, 'compact'), true);
  assert.deepEqual([writes, model.mainBackgroundFolded, model.backgroundFoldEnabled(),
    model.assistantSettingsRevision, foldModes.at(-1)], [
    [['/api/v1/assistant?manager=personal', 'PUT', false]], false, false, before + 1, false,
  ]);
});

test('offline, unavailable (500/503), disconnected, and refreshing carriers remain fail-closed for fold writes', async t => {
  // 1. Offline carrier (owner advertised without ui_placements_v1 feature).
  {
    const model = modelFor(t);
    const writes = [];
    model.repository.call = async (...args) => { writes.push(args[0]); return { main_background_folded: false }; };
    await model.placementReads.connect({ ...hello, features: [] }, owner.hub_scope, async () => snapshot('hidden', 'r1'));
    assert.equal(model.publicPlacementEditorStatus, 'offline');
    assert.deepEqual([await model.setBackgroundFolded(false), writes, model.backgroundFoldEnabled()], [false, [], true]);
  }

  // 2. Explicitly disconnected placement reader.
  {
    const model = modelFor(t);
    const writes = [];
    model.repository.call = async (...args) => { writes.push(args[0]); return { main_background_folded: false }; };
    model.placementReads.disconnect();
    assert.equal(model.publicPlacementEditorStatus, 'offline');
    assert.deepEqual([await model.setBackgroundFolded(false), writes, model.backgroundFoldEnabled()], [false, [], true]);
  }

  // 3. HTTP 500 and HTTP 503 unavailable carriers.
  for (const status of [500, 503]) {
    const model = modelFor(t);
    const writes = [];
    model.repository.call = async (...args) => { writes.push(args[0]); return { main_background_folded: false }; };
    await model.placementReads.connect(hello, owner.hub_scope, async () => {
      throw Object.assign(new Error('server error'), { status });
    });
    assert.equal(model.publicPlacementEditorStatus, 'unavailable');
    assert.deepEqual([await model.setBackgroundFolded(false), writes, model.backgroundFoldEnabled()], [false, [], true]);
  }

  // 4. Initial GET actively refreshing.
  {
    const model = modelFor(t);
    const writes = [];
    const pendingGet = Promise.withResolvers();
    model.repository.call = async (...args) => { writes.push(args[0]); return { main_background_folded: false }; };
    const connecting = model.placementReads.connect(hello, owner.hub_scope, () => pendingGet.promise);
    assert.equal(model.publicPlacementEditorStatus, 'loading');
    assert.deepEqual([await model.setBackgroundFolded(false), writes, model.backgroundFoldEnabled()], [false, [], true]);
    pendingGet.reject(Object.assign(new Error('not found'), { status: 404 }));
    await connecting;
    assert.equal(model.publicPlacementEditorStatus, 'legacy');
  }

  // 5. Confirmed legacy carrier actively retrying (refreshing).
  {
    const model = modelFor(t);
    const writes = [];
    let attempt = 0;
    const retryGet = Promise.withResolvers();
    model.repository.call = async (...args) => { writes.push(args[0]); return { main_background_folded: false }; };
    await model.placementReads.connect(hello, owner.hub_scope, async () => {
      attempt++;
      if (attempt === 1) throw Object.assign(new Error('not found'), { status: 404 });
      return retryGet.promise;
    });
    assert.equal(model.publicPlacementEditorStatus, 'legacy');
    const retrying = model.placementReads.retry();
    assert.equal(model.publicPlacementEditorStatus, 'loading');
    assert.deepEqual([await model.setBackgroundFolded(false), writes, model.backgroundFoldEnabled()], [false, [], true]);
    retryGet.reject(Object.assign(new Error('unavailable'), { status: 503 }));
    await retrying;
    assert.equal(model.publicPlacementEditorStatus, 'unavailable');
    assert.deepEqual([await model.setBackgroundFolded(false), writes, model.backgroundFoldEnabled()], [false, [], true]);
  }
});

test('confirmed legacy fold write interrupted by carrier drop, disconnect, owner switch, or retry aborts without stale preview', async t => {
  async function startLegacyPut(status, getImpl) {
    const model = modelFor(t);
    const started = Promise.withResolvers();
    const release = Promise.withResolvers();
    const foldModes = [];
    model.transcript = { setBackgroundFoldMode: (enabled) => { foldModes.push(enabled); } };
    model.backgroundFoldAppliedKey = 'legacy:1:0';
    model.repository.call = async () => {
      started.resolve();
      await release.promise;
      return { manager: owner.manager_id, main_background_folded: false };
    };
    await model.placementReads.connect(hello, owner.hub_scope, getImpl ?? (async () => {
      throw Object.assign(new Error('legacy'), { status });
    }));
    assert.equal(model.publicPlacementEditorStatus, 'legacy');
    const before = model.assistantSettingsRevision;
    const pending = model.setBackgroundFolded(false, 'compact');
    await waitForRequest(started.promise, pending);
    assert.equal(model.backgroundFoldEnabled(), false, 'preview reflects pending toggle while PUT is in flight');
    assert.equal(foldModes.at(-1), false);
    return { model, before, release, pending, foldModes };
  }

  // A. Carrier goes offline mid-PUT -> abort and reconcile transcript back to canonical folded=true.
  {
    const f = await startLegacyPut(404);
    await f.model.placementReads.setCarrierAvailable(owner.manager_id, false);
    assert.equal(f.model.publicPlacementEditorStatus, 'offline');
    f.release.resolve();
    assert.equal(await f.pending, false);
    assert.deepEqual([f.model.mainBackgroundFolded, f.model.backgroundFoldEnabled(),
      f.model.assistantSettingsRevision, f.foldModes.at(-1)], [true, true, f.before, true]);
  }

  // B. Real disconnect (connected=false before placementReads.disconnect()) mid-PUT -> abort and reconcile transcript.
  {
    const f = await startLegacyPut(405);
    f.model.connected = false;
    f.model.placementReads.disconnect();
    f.release.resolve();
    assert.equal(await f.pending, false);
    assert.deepEqual([f.model.mainBackgroundFolded, f.model.backgroundFoldEnabled(),
      f.model.assistantSettingsRevision, f.foldModes.at(-1)], [true, true, f.before, true]);
  }

  // C. Owner switches mid-PUT -> abort without mutating canonical state.
  {
    const f = await startLegacyPut(501);
    const otherOwner = { ...owner, manager_id: 'other-manager' };
    await f.model.placementReads.connect({ ...hello, ui_placements_owner: otherOwner }, owner.hub_scope, async () => {
      throw Object.assign(new Error('legacy'), { status: 404 });
    });
    f.release.resolve();
    assert.equal(await f.pending, false);
    assert.deepEqual([f.model.mainBackgroundFolded, f.model.backgroundFoldEnabled(),
      f.model.assistantSettingsRevision, f.foldModes.at(-1)], [true, true, f.before, true]);
  }

  // D. Carrier upgrades via retry() mid-PUT -> abort legacy PUT and reconcile transcript back to governed state.
  {
    let attempt = 0;
    const f = await startLegacyPut(404, async () => {
      attempt++;
      if (attempt === 1) throw Object.assign(new Error('legacy'), { status: 404 });
      return snapshot('hidden', 'upgraded-r1');
    });
    await f.model.placementReads.retry();
    assert.equal(f.model.publicPlacementEditorStatus, 'ready');
    f.release.resolve();
    assert.equal(await f.pending, false);
    assert.deepEqual([f.model.mainBackgroundFolded, f.model.backgroundFoldEnabled(),
      f.model.assistantSettingsRevision, f.foldModes.at(-1)], [true, true, f.before, true]);
  }
});

test('invalidation queued during a PATCH that returns 404 triggers reprobe and blocks writes until reprobe finishes', async t => {
  const model = modelFor(t);
  const patchStarted = Promise.withResolvers();
  const patchReject = Promise.withResolvers();
  const reprobeStarted = Promise.withResolvers();
  const reprobeResolve = Promise.withResolvers();
  const legacyWrites = [];
  let gets = 0;

  model.repository.call = async (...args) => {
    legacyWrites.push(args[0]);
    return { manager: owner.manager_id, main_background_folded: false };
  };

  await model.placementReads.connect(
    hello,
    owner.hub_scope,
    async () => {
      gets++;
      if (gets === 1) return snapshot('hidden', 'r1');
      reprobeStarted.resolve();
      return reprobeResolve.promise;
    },
    async () => {
      patchStarted.resolve();
      await patchReject.promise;
      throw Object.assign(new Error('route removed'), { status: 404 });
    },
  );

  const pendingPatch = model.setBackgroundFolded(false, 'compact');
  await waitForRequest(patchStarted.promise, pendingPatch);

  // Queue an invalidation while PATCH is in flight.
  await model.placementReads.invalidate({ type: 'ui_placements_changed', owner, revision: 'r2' });

  // PATCH rejects with 404 -> must reprobe instead of exposing confirmed legacy write access.
  patchReject.resolve();
  await waitForRequest(reprobeStarted.promise, pendingPatch);

  assert.equal(gets, 2, 'queued invalidation must trigger a reprobe GET after PATCH 404');
  assert.equal(model.publicPlacementEditorStatus, 'loading');
  assert.equal(model.placementReads.captureWriteOwner(model.publicPlacementRead), undefined,
    'captureWriteOwner must reject while reprobe is in flight');
  assert.equal(await model.setBackgroundFolded(false, 'compact'), false,
    'legacy PUT must stay blocked while reprobe is in flight');
  assert.deepEqual(legacyWrites, []);

  // Reprobe completes with upgraded snapshot -> writes resume on governed path, never legacy PUT.
  reprobeResolve.resolve(snapshot('hidden', 'r2'));
  assert.equal(await pendingPatch, false);
  assert.equal(model.publicPlacementEditorStatus, 'ready');
  assert.equal(model.publicPlacementRead?.layout.revision, 'r2');
  assert.ok(model.placementReads.captureWriteOwner(model.publicPlacementRead),
    'governed write owner is ready after reprobe settles');
  assert.deepEqual(legacyWrites, []);
});

test('real disconnect (connected=false before placementReads.disconnect()) mid-PATCH reconciles transcript preview', async t => {
  const f = await governed(t);
  const foldModes = [];
  f.model.transcript = { setBackgroundFoldMode: (enabled) => { foldModes.push(enabled); } };
  f.model.backgroundFoldAppliedKey = 'legacy:0:0';
  f.model.connected = false;
  f.model.placementReads.disconnect();
  f.release.resolve();
  assert.equal(await f.pending, false);
  assert.equal(f.model.backgroundFoldEnabled(), true);
  assert.equal(foldModes.at(-1), true, 'open transcript must reconcile back to canonical folded=true even after connected=false');
});
