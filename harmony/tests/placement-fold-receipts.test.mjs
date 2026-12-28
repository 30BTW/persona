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
