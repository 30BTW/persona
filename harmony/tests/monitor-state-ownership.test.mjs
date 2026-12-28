import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { testFixture, stopClientTimers } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { ResourceRow, HubProfile, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { reconcileJsonProjection } = await import('../entry/src/main/ets/core/JsonProjection.ts');
const { observeClientConnection } = await import('../entry/src/main/ets/models/ClientConnectionObserver.ets');
const { buildAddTodoDecisionPayload, todoDecisionsPostPath, todoDecisionPatchPath } =
  await import('../entry/src/main/ets/core/TodoDecisions.ts');
const createClient = testFixture(ClientModel, stopClientTimers);
const source = path => readFileSync(new URL('../entry/src/main/ets/' + path + '.ets', import.meta.url), 'utf8');
const owners = new Map([
  ['ClientModel', source('models/ClientModel')], ['NativeEnvironment', source('platform/NativeEnvironment')],
  ['ComputerScreen', source('models/ComputerScreen')], ['ScreenVideoLink', source('models/ScreenVideoLink')]
]);

// Exercise production callbacks and selectors. Model the subset of paths supported by the SDK
// checker: a local state property, or a chain through concrete traced fields. A warning is not
// proof that the device drops that event; the actual release build is a separate gate.
function member(text, name) {
  const declaration = new RegExp('^  (?:private )?(?:async )?(?:get )?' + name + '\\(', 'm').exec(text);
  assert.ok(declaration, 'missing member ' + name);
  const start = declaration.index;
  const opening = text.indexOf('{', start);
  const newline = text.indexOf('\n', opening);
  const end = text.slice(opening, newline).trimEnd().endsWith('}') ? newline : text.indexOf('\n  }', opening) + 4;
  return text.slice(start, end);
}

function subject(text, names, state) {
  const members = [...new Set(names)].map(name => member(text, name));
  const bindings = {
    Wire, reconcileJsonProjection, observeClientConnection, buildAddTodoDecisionPayload, todoDecisionsPostPath,
    todoDecisionPatchPath, Haptics: { success() {}, error() {} }, toastCenter: { success() {}, error() {} },
    tr: key => key, setInterval: () => 1, clearInterval() {}
  };
  const Subject = new Function(...Object.keys(bindings), 'return ' +
    stripTypeScriptTypes('class Subject {\n' + members.join('\n') + '\n}'))(...Object.values(bindings));
  return Object.assign(new Subject(), state);
}

function bind(component, callback, state, helpers = []) {
  const file = component === 'ExtensionImage' ? 'ExtensionView' : component;
  const text = source('components/' + file).split('struct ' + component + ' {')[1].split('\n}')[0] + '\n';
  const watch = new RegExp('@Monitor\\(([^)]*)\\)\\s+(?:private )?' + callback + '\\(').exec(text);
  assert.ok(watch, component + '.' + callback);
  const paths = Array.from(watch[1].matchAll(/['"]([^'"]+)['"]/g), match => match[1]);
  const unresolved = [];
  const getters = [];
  for (const path of paths) {
    let owner = text;
    for (const part of path.split('.')) {
      const getter = new RegExp('@Computed\\s+(?:private )?get ' + part + '\\(').test(owner);
      if (getter) {
        if (owner === text) getters.push(part);
        continue;
      }
      const field = new RegExp('@(?:Param|Local|Trace)\\s+(?:private )?' + part + '\\??:\\s*(\\w+)').exec(owner);
      if (!field) { unresolved.push(path); break; }
      owner = owners.get(field[1]) || '';
    }
  }
  const target = subject(text.replace(/@Monitor\([^)]*\)\s*|@Computed\s+/g, ''), [callback, ...helpers, ...getters], state);
  function read() {
    // Give even warned paths a chance to run. This catches identity bugs independently
    // of how the SDK chooses to handle unsupported paths at runtime.
    return paths.map(path => path.split('.').reduce((o, p) => o?.[p], target));
  }
  let last = read();
  return {
    target,
    update() {
      const current = read();
      const changed = current.some((value, i) => !Object.is(value, last[i]));
      last = current;
      if (changed) target[callback]();
    },
    verify() { assert.deepEqual(unresolved, [], component + '.' + callback + ' must use declared state'); }
  };
}

function owner() {
  const model = createClient();
  model.profile = new HubProfile('hub');
  model.profile.manager = 'group';
  model.connected = true;
  return model;
}

test('R01 Monitor extension projection follows the same presenter as revision and version advance independently', () => {
  const model = { presentationKey: 'page', revision: 1, viewVersion: 3, view: { title: 'A' } };
  const view = bind('ExtensionView', 'viewChanged', {
    model, presentedView: { title: 'A' }, projectionOwner: model, projectionScope: 'page',
    syncToolbar() {}, syncControls() {}, settleControlFlights() {}
  }, ['syncProjection']);
  for (const field of ['revision', 'viewVersion']) {
    model.view = { title: field };
    model[field]++;
    view.update();
    assert.equal(view.target.presentedView.title, field);
  }
  view.verify();
});

test('R01 Monitor a busy transition and a later error both settle extension controls', () => {
  const model = { busy: false, error: '' };
  const control = { queue: { inFlight: () => true }, observedBusy: false };
  const events = [];
  const view = bind('ExtensionView', 'actionStateChanged', {
    model, controlFlights: new Map([['field', control]]),
    settleControlFlights() { events.push([this.model.busy, this.model.error]); }
  });
  model.busy = true; view.update();
  model.error = 'failed'; view.update();
  assert.equal(control.observedBusy, true);
  assert.deepEqual(events, [[true, ''], [true, 'failed']]);
  view.verify();
});

test('R01 Monitor new line results invalidate only their owning window', () => {
  const a = bind('ExtensionView', 'lineResultsChanged', { model: { lineResultRevision: 1 }, lineResultsRevision: 1 });
  const b = bind('ExtensionView', 'lineResultsChanged', { model: { lineResultRevision: 1 }, lineResultsRevision: 1 });
  a.target.model.lineResultRevision++;
  a.update(); b.update();
  assert.deepEqual([a.target.lineResultsRevision, b.target.lineResultsRevision], [2, 1]);
  a.verify();
});

test('R01 Monitor retained image responds to either source field and changes owner even for identical file paths', () => {
  const src = { path: 'a', url: '' };
  const view = bind('ExtensionImage', 'sourceChanged', {
    ui: {}, source: src, visible: false, active: true, generation: 0, failed: false
  }, ['aboutToAppear', 'sourceIdentity', 'reset', 'releaseImage']);
  const c = view.target;
  c.aboutToAppear();
  for (const key of ['path', 'url', 'owner']) {
    let released = 0;
    c.pixels = { release() { released++; } };
    if (key === 'owner') c.ui = {};
    else reconcileJsonProjection(src, { ...src, [key]: 'next-' + key });
    view.update();
    assert.equal(released, 1, key + ' retained stale pixels');
    view.update();
    assert.equal(released, 1);
  }
  view.verify();
});

test('R01 Monitor an in-place HTML change reaches the running card and a new presenter reloads the same item', () => {
  const model = { revision: 1, viewVersion: 3 };
  const item = { key: 'same', html: 'old' };
  const morphs = [];
  let reloads = 0;
  const view = bind('AssistantHTMLCard', 'sourceChanged', {
    item, model, componentKey: 'same', renderedOwner: model, renderedKey: 'same',
    instanceNonce: 'local', loadedHtmlSource: 'old', actionState: { dismiss() {} },
    resetWebControllers() { this.instanceNonce = ''; this.loadedHtmlSource = ''; },
    isExecuting: () => true, syncBudget() {}, activeController() {}, loadIntoController() { reloads++; },
    pushStreamingMorph(html, finalized) { morphs.push([html, finalized]); }
  }, ['htmlSource']);
  for (const field of ['revision', 'viewVersion']) {
    reconcileJsonProjection(item, { ...item, html: field, streaming: true });
    model[field]++;
    view.update();
  }
  assert.deepEqual(morphs, [['revision', false], ['viewVersion', false]]);
  view.target.model = { ...model };
  reconcileJsonProjection(item, { ...item, html: 'other owner' });
  view.update();
  assert.equal(reloads, 1);
  assert.equal(morphs.length, 2, 'never morph a new owner into the previous web document');
  view.verify();
});

test('R01 Monitor screen viewport tracks both video dimensions without a showing transition', () => {
  const screen = subject(owners.get('ComputerScreen'), ['displayAspect'], { videoShowing: true, videoLink: { width: 640, height: 480 } });
  const ratios = [];
  const page = bind('ComputerScreenPage', 'videoDisplayChanged', {
    screen, frameAreaWidth: 900, frameAreaHeight: 600, syncLoadingOverlay() {},
    viewport: { layout(_w, _h, ratio) { ratios.push(ratio); } }
  });
  screen.videoLink.width = 1280; page.update();
  screen.videoLink.height = 720; page.update();
  assert.deepEqual(ratios, [1280 / 480, 1280 / 720]);
  page.verify();
});

test('R01 Monitor a Reduce Motion change alone retunes an already visible loader', () => {
  const env = subject(owners.get('NativeEnvironment'), ['reduceMotion'], { observedMotion: false, foreground: true });
  const modes = [];
  const page = bind('ComputerScreenPage', 'loadingStateChanged', {
    screen: { phase: 'connecting', isLive: () => false, holdVideo() {} }, env,
    syncLoadingOverlay() { modes.push(this.env.reduceMotion); }
  });
  env.observedMotion = true; page.update();
  env.observedMotion = false; page.update();
  assert.deepEqual(modes, [true, false]);
  page.verify();
});

test('R01 Monitor a roster omission publishes a read-only snapshot without mutating the other window', async () => {
  const model = owner();
  model.repository = { transport: {}, sessions: async () => [], machines: async () => [], call: async () => ({}) };
  const shared = new ResourceRow('s', 'session', 'session');
  shared.machine = 'm'; shared.session = 's'; shared.group = model.profile.id; shared.manager = model.profile.manager;
  shared.raw = '{"read_only":false}'; shared.state = 'working';
  model.selected = shared;
  await model.refresh();
  assert.notEqual(model.selected, shared, 'must publish a new ResourceRow snapshot instead of mutating shared row');
  assert.equal(model.selected.data().read_only, true);
  assert.equal(model.selected.state, 'unknown');
  assert.equal(shared.data().read_only, false, 'snapshot belonging to another window was rewritten');
  assert.equal(shared.state, 'working');
});

test('R01 Monitor an auto-chat generation change retires busy rows and Undo for the unchanged profile', () => {
  const model = owner();
  const page = bind('AutoConversationsSheet', 'onModelReset', {
    model, busyKeys: ['one'], initialFilter: 'working', actions: { bind() {}, close() {} },
    connectionRevision: 0, scopeEpoch: 0, syncItemsDataSource() {}, clearArchiveUndoToast() { this.closed = true; }
  }, ['aboutToAppear', 'aboutToDisappear']);
  const c = page.target;
  c.aboutToAppear();
  model.advanceConnection();
  page.update();
  assert.deepEqual([page.target.filter, page.target.busyKeys, page.target.closed], ['all', [], true]);
  c.model = owner(); page.update();
  c.filter = 'mine'; model.advanceConnection(); page.update();
  assert.equal(c.filter, 'mine', 'previous model cannot reset the new sheet');
  c.model.advanceConnection(); page.update();
  assert.equal(c.filter, 'all');
  c.aboutToDisappear();
  c.filter = 'working'; c.model.advanceConnection(); page.update();
  assert.equal(c.filter, 'working', 'dismissed sheet cannot be reset');
  page.verify();
});

test('R01 Monitor same-ID todo snapshots reload for a new revision and reset on a manager switch', () => {
  const model = owner();
  let calls = 0;
  const page = bind('TodoDecisionsSection', 'todoChanged', {
    model, todo: { id: 'same', manager: 'first', updatedAt: 'v1' }, mounted: true, loadSerial: 0, saveSerial: 0, visit: 0, async load() { calls++; }
  }, ['todoKey', 'syncTodo']);
  const c = page.target;
  c.syncTodo();
  c.sheetOpen = true;
  c.todo = { ...c.todo, updatedAt: 'v2' }; page.update();
  assert.equal(calls, 2);
  assert.equal(c.sheetOpen, true);
  c.todo = { ...c.todo, manager: 'second' }; page.update();
  assert.equal(calls, 3);
  assert.equal(c.sheetOpen, false);
  c.sheetOpen = true;
  c.model = owner(); page.update();
  assert.equal(calls, 4, 'a different model with matching manager and todo must invalidate the old owner');
  assert.equal(c.sheetOpen, false);
  page.verify();
});

for (const action of ['submitDecision', 'markSupersedes']) {
  test('R01 Monitor ' + action + ' cannot finish in a new editor after A to B to A', async () => {
    const model = owner();
    const write = Promise.withResolvers();
    let calls = 0, changed = 0;
    model.repository = { call: () => { calls++; return write.promise; } };
    const page = bind('TodoDecisionsSection', 'todoChanged', {
      model, todo: { id: 'a', manager: 'first', updatedAt: 'v1' }, mounted: true, visit: 0, loadSerial: 0, saveSerial: 0,
      async load() {}, onChanged() { changed++; }
    }, ['todoKey', 'managerQuery', 'syncTodo', action]);
    const c = page.target;
    c.syncTodo();
    c.sheetOpen = true;
    c.questionDraft = 'A?'; c.choiceDraft = 'Yes'; c.reasonDraft = 'First';
    const pending = c[action]({ id: 'r1' }, 'r2');
    assert.equal(calls, 1);
    for (const id of ['b', 'a']) { c.todo = { ...c.todo, id }; page.update(); }
    c.sheetOpen = true; c.saving = true;
    write.resolve({});
    await pending;
    assert.deepEqual([c.sheetOpen, c.saving, changed], [true, true, 0]);
  });
}

test('R01 Monitor browser login closes a result on either account or manager replacement', () => {
  for (const key of ['id', 'manager']) {
    const model = owner();
    const scope = model.scope();
    const page = bind('BrowserLogin', 'ownerChanged', {
      model, active: true, scanning: false, sheetOpen: true,
      result: { samePairing: m => m.scope() === scope, dismiss() {} }
    }, ['closeSheet']);
    model.profile = model.profile.clone();
    model.profile[key] = 'other';
    page.update();
    assert.equal(page.target.sheetOpen, false, key);
    page.verify();
  }
});

test('R01 Monitor review resets the editor after a profile replacement even with a matching document ID', () => {
  const model = owner();
  const page = bind('ReviewCenterPage', 'syncReviewStore', {
    model, snapshotOwner: model, snapshotScope: model.scope(), snapshotPairing: model.pairingRevision(),
    snapshotDemo: model.demo, snapshotOnShow: 'document', store: { ownsDetailPage: () => false },
    selectEditor(id) { this.snapshotOnShow = id; }
  }, ['sameEditorOwner']);
  model.profile = model.profile.clone('other');
  page.update();
  assert.equal(page.target.snapshotOnShow, '');
  page.verify();
});
