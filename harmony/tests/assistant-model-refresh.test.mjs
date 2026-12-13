import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['@kit.ArkTS', 'export const util = {generateRandomUUID: () => "example"};'],
  ['./HubRepository', 'export const segment = encodeURIComponent;']
]);
registerHooks({
  resolve(name, context, next) {
    if (stubs.has(name)) return {url: 'data:text/javascript,' + encodeURIComponent(stubs.get(name)), shortCircuit: true};
    if (context.parentURL?.endsWith('.ets') && name.startsWith('.')) return resolveArkTSImport(name, context.parentURL);
    return next(name, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const text = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return {source: stripTypeScriptTypes(text), format: 'module', shortCircuit: true};
  }
});
const {AssistantModelSwitchController} = await import('../entry/src/main/ets/models/AssistantModelSwitch.ets');
const {ResourceRow} = await import('../entry/src/main/ets/models/Wire.ets');
const ui = readFileSync(new URL('../entry/src/main/ets/components/AssistantModelSheet.ets', import.meta.url), 'utf8');
const tick = () => new Promise(resolve => setImmediate(resolve));
function row(id = 'chat', machine = 'box', manager = 'owner') {
  const r = new ResourceRow(id, 'Example', 'conversation');
  Object.assign(r, {session: id, machine, manager, raw: JSON.stringify({launcher: 'claude', model: 'm-1'})});
  return r;
}
function setup() {
  const controller = new AssistantModelSwitchController();
  const requests = [];
  const repo = {label: 'Atlas', fail: '', pause: undefined, writes: 0,
    async call(path, verb = 'GET') {
      requests.push({path, verb});
      if (verb !== 'GET') {
        this.writes++;
        if (this.write) return this.write.promise;
        throw {status: 409, code: 'busy'};
      }
      const models = path.includes('/models?');
      if (path.includes('/segments')) return {enabled: false, epoch: 1};
      const label = this.label;
      const kind = models ? 'models' : 'launchers';
      if (this.pause?.kind === kind) await this.pause.promise;
      if (this.fail === kind) throw {status: 503, code: 'offline'};
      if (models) return {models: Array.from({length: 60}, (_, i) => ({
        id: 'm-' + (i + 1), name: label + ' ' + (i + 1), aliases: ['alias-' + i], efforts: ['low', 'high']
      }))};
      return {launchers: [{name: 'claude', display_name: 'Example', agent: 'claude', source: 'builtin'}]};
    }};
  const client = {connected: true, demo: false, mainId: 'chat', mainMachineId: 'box', sidebarConfig: '{}',
    features: [], gen: 1, account: 'owner', scope() {return this.account;}, connectionGeneration() {return this.gen;},
    repo: () => repo, refresh: async () => {}};
  return {controller, client, repo, requests};
}

test('same-chat live updates after a refused pick do not reload the catalog or erase the error', async () => {
  const {controller: c, client, repo, requests} = setup();
  await c.load(client, row());
  await c.putModelPick(client, row(), 'claude', 'm-8');
  const error = c.error, count = requests.length;
  assert.ok(error);
  for (let n = 0; n < 8; n++) await c.load(client, row());
  assert.equal(requests.length, count);
  assert.equal(c.error, error);
  assert.equal(repo.writes, 1);
});

test('duplicate pushes during initial load and after an initial error wait for explicit retry', async () => {
  const {controller: c, client, repo, requests} = setup();
  const gate = repo.pause = {kind: 'launchers', ...Promise.withResolvers()};
  repo.fail = 'launchers';
  const loading = c.load(client, row());
  const duplicates = [c.load(client, row()), c.load(client, row())];
  assert.equal(c.loading, true);
  gate.resolve();
  await Promise.all([loading, ...duplicates]);
  await c.load(client, row());
  assert.equal(requests.length, 2);
  assert.ok(c.error);
  repo.fail = '';
  await c.load(client, row(), true);
  assert.equal(c.visibleModels.length, 60);
  assert.equal(c.error, '');
  assert.ok(requests.at(-1).path.endsWith('&refresh=1'));
});

for (const failing of ['launchers', 'models']) {
  test('existing rows and effort choices survive a failed ' + failing + ' refresh and recover on retry', async () => {
    const {controller: c, client, requests, repo} = setup();
    await c.load(client, row());
    const rows = c.visibleModels;
    assert.equal(rows[29].name, 'Atlas 30');
    const gate = repo.pause = {kind: failing, ...Promise.withResolvers()};
    repo.fail = failing;
    const load = c.load(client, row(), true);
    await tick();
    assert.equal(c.visibleModels, rows);
    assert.equal(c.loading, true);
    assert.ok(!c.canPickFromCatalog());
    gate.resolve();
    await load;
    assert.equal(c.visibleModels, rows);
    assert.deepEqual(c.activeEffortsForSheet(), ['low', 'high']);
    assert.ok(c.error || c.modelsError);
    assert.ok(!c.canPickFromCatalog());
    const count = requests.length;
    await c.load(client, row());
    assert.equal(requests.length, count);
    repo.fail = '';
    repo.label = 'Updated';
    await c.load(client, row(), true);
    assert.equal(c.visibleModels[29].name, 'Updated 30');
    assert.equal(c.error || c.modelsError, '');
    assert.ok(c.canPickFromCatalog());
    assert.equal(repo.writes, 0);
  });
}

test('disconnect retains a read-only list and reconnect reads once per generation', async () => {
  const {controller: c, client, repo, requests} = setup();
  await c.load(client, row());
  const rows = c.visibleModels;
  client.connected = false;
  await c.load(client, row());
  assert.equal(c.visibleModels, rows);
  assert.ok(!c.canPickFromCatalog());
  const gate = repo.pause = {kind: 'models', ...Promise.withResolvers()};
  client.gen++;
  client.connected = true;
  const again = c.load(client, row());
  await tick();
  assert.equal(c.visibleModels, rows);
  const count = requests.length;
  const pushes = [c.load(client, row()), c.load(client, row())];
  gate.resolve();
  await Promise.all([again, ...pushes]);
  assert.equal(requests.length, count);
  assert.equal(requests.filter(r => r.path.includes('/models?')).length, 2);
  assert.ok(c.canPickFromCatalog());
});

test('a new chat, owner or machine clears stale choices before the first response, including offline', async () => {
  for (const dest of [row('second'), row('chat', 'other'), row('chat', 'box', 'other')]) {
    const {controller: c, client, repo} = setup();
    await c.load(client, row());
    c.confirmSwitchOpen = true;
    client.connected = false;
    await c.load(client, dest);
    assert.deepEqual(c.visibleModels, []);
    assert.deepEqual(c.launchers, []);
    assert.deepEqual(c.aliases, {});
    assert.equal(c.confirmSwitchOpen, false);
    client.connected = true;
    repo.label = 'Birch';
    await c.load(client, dest);
    assert.equal(c.visibleModels[29].name, 'Birch 30');
  }
});

test('a late read cannot replace the new chat or clear a newer in-flight request', async () => {
  const {controller: c, client, repo} = setup();
  const gate = repo.pause = {kind: 'models', ...Promise.withResolvers()};
  const old = c.load(client, row());
  await tick();
  repo.pause = undefined;
  repo.label = 'Birch';
  await c.load(client, row('second'));
  gate.resolve();
  await old;
  assert.equal(c.visibleModels[29].name, 'Birch 30');
  assert.equal(c.loading || c.modelsLoading, false);
});

test('a delayed model pick cannot overwrite a different conversation after a target change', async () => {
  const {controller: c, client, repo} = setup();
  await c.load(client, row());
  const gate = repo.write = Promise.withResolvers();
  const old = c.putModelPick(client, row(), 'claude', 'm-9');
  await c.load(client, row('second'));
  gate.resolve({model_pick: {launcher: 'claude', model: 'm-9'}});
  assert.equal(await old, false);
  assert.equal(c.effectiveSetup.model, 'm-1');
  assert.equal(c.saving, false);
});

test('the sheet observes connectivity and keeps a previously loaded catalog mounted', () => {
  assert.match(ui, /@Monitor\([^)]*'model.connected'/);
  assert.match(ui, /if \(\(this\.controller\.loading \|\| this\.controller\.modelsLoading\) && !this\.controller\.hasModelCatalog\)/);
  assert.match(ui, /this\.controller\.canPickFromCatalog\(\)/);
  assert.match(ui, /this\.controller\.modelsError/);
});

test('an old request finishing during a second model read leaves its loading flags intact', async () => {
  const {controller: c, client, repo} = setup();
  const initial = repo.pause = {kind: 'models', ...Promise.withResolvers()};
  const old = c.load(client, row());
  await tick();
  const second = repo.pause = {kind: 'models', ...Promise.withResolvers()};
  repo.label = 'New';
  const refresh = c.load(client, row(), true);
  await tick();
  initial.resolve();
  await old;
  assert.equal(c.loading && c.modelsLoading, true);
  assert.equal(c.visibleModels.length, 0);
  second.resolve();
  await refresh;
  assert.equal(c.visibleModels[0].name, 'New 1');
  assert.ok(c.canPickFromCatalog());
});

test('a failed or invalidated catalog cannot write, including before a replacement row arrives', async () => {
  for (const cause of ['generation', 'scope', 'disconnect', 'models', 'launchers']) {
    const {controller: c, client, repo} = setup();
    await c.load(client, row());
    if (cause === 'generation') client.gen++;
    else if (cause === 'scope') client.account = 'another';
    else if (cause === 'disconnect') client.connected = false;
    else {
      repo.fail = cause;
      await c.load(client, row(), true);
    }
    assert.equal(c.canPickFromCatalog(), false, cause);
    assert.equal(await c.chooseEffort(client, row(), 'high'), false);
    assert.equal(await c.putModelPick(client, row(), 'claude', 'm-7'), false);
    assert.equal(repo.writes, 0);
  }
});

test('a late launcher failure from a previous scope cannot post an error or keep the cache on reopen', async () => {
  const {controller: c, client, repo, requests} = setup();
  const gate = repo.pause = {kind: 'launchers', ...Promise.withResolvers()};
  repo.fail = 'launchers';
  const first = c.load(client, row());
  client.account = 'another';
  gate.resolve();
  await first;
  assert.equal(c.error, '');
  repo.fail = '';
  await c.load(client, row());
  const count = requests.length;
  assert.ok(c.canPickFromCatalog());
  c.dispose();
  assert.equal(c.hasModelCatalog, false);
  assert.equal(c.sameConversation(client, row()), false);
  repo.label = 'Reopened';
  await c.load(client, row());
  assert.ok(requests.length > count);
  assert.equal(c.visibleModels[0].name, 'Reopened 1');
});

test('a different launcher drops stale aliases and ignores the previous launcher response', async () => {
  const {controller: c, client, repo} = setup();
  await c.load(client, row());
  const gate = repo.pause = {kind: 'models', ...Promise.withResolvers()};
  const old = c.loadModelsForLauncher(client, row(), 'claude');
  repo.pause = undefined;
  repo.label = 'Other';
  const another = c.loadModelsForLauncher(client, row(), 'codex');
  assert.deepEqual(c.visibleModels, []);
  assert.deepEqual(c.aliases, {});
  assert.equal(c.hasModelCatalog, false);
  await another;
  gate.resolve();
  await old;
  assert.equal(c.inspectedLauncher, 'codex');
  assert.equal(c.visibleModels[0].name, 'Other 1');
  assert.equal(c.modelsLoading, false);
});

test('a disconnect during a switch keeps the original operation for manual retry only on this chat', async () => {
  const {controller: c, client, repo} = setup();
  await c.load(client, row());
  const gate = repo.write = Promise.withResolvers();
  c.pendingSwitchTargetLauncher = 'claude';
  const switching = c.submitSwitch(client, row());
  client.connected = false;
  await c.load(client, row());
  assert.ok(c.switchUncertain);
  assert.equal(c.switchPending, false);
  gate.resolve({phase: 'active'});
  assert.equal(await switching, false);
  client.connected = true;
  client.gen++;
  await c.load(client, row());
  assert.equal(c.switchUncertain, true);
  assert.equal(repo.writes, 1);
  await c.load(client, row('new'));
  assert.equal(c.switchUncertain, false);
  assert.equal(await c.submitSwitch(client, row('new'), true), false);
  assert.equal(repo.writes, 1);
});

test('a disconnected switch cannot be retried on a different computer after a failed status read', async () => {
  const {controller: c, client, repo} = setup();
  client.machineName = id => id;
  const call = repo.call.bind(repo);
  let missing = false;
  const attempts = [];
  repo.call = async (path, method, body, op) => {
    if (method === 'POST') attempts.push({machine: body.machine_id, op});
    if (missing && path.includes('/chat/segments?')) throw {status: 503};
    return call(path, method);
  };
  await c.load(client, row());
  c.setTargetMachine('first', client, row());
  await tick();
  await c.chooseModelOrStageSwitch(client, row(), 'claude', 'm-19');
  assert.equal(c.confirmSwitchOpen, true);
  const gate = repo.write = Promise.withResolvers();
  const first = c.submitSwitch(client, row());
  client.connected = false;
  await c.load(client, row());
  gate.reject({status: 403, resultUnknown: false});
  assert.equal(await first, false);
  client.connected = true;
  client.gen++;
  await c.load(client, row());
  assert.ok(c.canRetrySwitch());
  missing = true;
  c.setTargetMachine('second', client, row());
  await tick();
  await c.submitSwitch(client, row(), true);
  assert.deepEqual(attempts.map(x => x.machine), ['first']);
  assert.equal(c.switchUncertain, false);
  assert.equal(c.canRetrySwitch(), false);
  assert.equal(c.pendingSwitchTargetLauncher, '');
  assert.equal(c.pendingSwitchTargetModel, '');
});

test('an uncertain operation reported without the original payload permits status checks only', async () => {
  const {controller: c, client, repo, requests} = setup();
  const call = repo.call.bind(repo);
  let phase = 'in_doubt';
  repo.call = async (path, method) => path.includes('/chat/segments?')
    ? {enabled: true, epoch: 5, switch: {operation_id: 'other-operation', phase}}
    : call(path, method);
  await c.load(client, row());
  assert.ok(c.switchUncertain);
  await c.submitSwitch(client, row(), true);
  assert.equal(repo.writes, 0);
  assert.equal(c.canRetrySwitch(), false);
  phase = 'active';
  await c.load(client, row(), true);
  assert.equal(c.switchUncertain, false);
  assert.ok(requests.every(r => r.verb === 'GET'));
  assert.match(ui, /canRetrySwitch\(\) \? 'retry' : 'check_status'/);
});
