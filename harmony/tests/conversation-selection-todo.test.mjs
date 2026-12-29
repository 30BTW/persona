import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const createClient = testFixture(ClientModel, stopClientTimers);
const component = name => readFileSync(new URL('../entry/src/main/ets/components/' + name + '.ets', import.meta.url), 'utf8');
const compile = (body, bindings) => new Function(...Object.keys(bindings),
  'return ' + stripTypeScriptTypes('(function () {\n' + body + '\n})()', { mode: 'transform' }))(...Object.values(bindings));
const method = (text, name) => {
  const start = text.search(new RegExp('^  (?:private )?(?:async )?' + name + '\\(', 'm'));
  const end = text.indexOf('\n  }', start);
  assert.ok(start > 0 && end > start, name);
  return text.slice(start, end + 4);
};
const effects = () => {
  const toasts = [];
  const haptics = [];
  return {
    toasts, haptics, tr: key => key,
    Haptics: { success: () => haptics.push('success'), error: () => haptics.push('error'), tap() {}, impactMedium() {} },
    toastCenter: { success: (text, _label, action) => toasts.push({ text, action }), error: text => toasts.push({ text }) }
  };
};

function conversation() {
  const model = createClient();
  const requests = [];
  const nlp = Promise.withResolvers();
  const response = Promise.withResolvers();
  const dispatched = Promise.withResolvers();
  const repoFor = id => ({
    async call(path, method, body, _operation, admit) {
      if (method !== 'POST') return {};
      assert.equal(admit(), true);
      requests.push({ id, path, body });
      dispatched.resolve();
      return response.promise;
    },
    todos: async () => []
  });
  const bindings = effects();
  const raw = component('ConversationControllers');
  const start = raw.indexOf('export async function runConversationCreateTodoFromSelection(');
  const end = raw.indexOf('\n}', start);
  assert.ok(start > 0 && end > start);
  const Conversation = compile(raw.slice(start, end + 2).replace(/^export /, '') +
    '\nreturn class Conversation {\n' + method(component('Conversation'), 'createTodoFromSelection') + '\n}',
  { ...bindings, NativeNlpEntities: { extractTodoPrefill: () => nlp.promise } });
  model.connected = true;
  model.ready = true;
  model.profile = new HubProfile('A');
  model.profile.manager = 'one';
  model.repository = repoFor('A');
  model.features = ['module.personal-todos'];
  model.selected = new ResourceRow('c', 'Original chat', 'session');
  const view = Object.assign(new Conversation(), { model, active: true, mounted: true });
  return { model, view, requests, nlp, response, dispatched, repoFor, ...bindings };
}

for (const change of ['hub', 'chat', 'same chat revisited', 'transport', 'other model', 'hidden', 'unmounted']) {
  test('R29 selection cancels before creating a todo after NLP outlives its ' + change, async () => {
    const { model, view, nlp, response, repoFor, requests, toasts, haptics } = conversation();
    const create = view.createTodoFromSelection('first');
    if (change === 'hub') {
      model.profile = new HubProfile('B');
      model.repository = repoFor('B');
      model.selected = new ResourceRow('d', 'Other chat', 'session');
      model.generation++;
    } else if (change === 'chat') model.selected = new ResourceRow('d', 'Other chat', 'session');
    else if (change === 'same chat revisited') model.selectionGeneration += 2;
    else if (change === 'transport') model.repository = repoFor('other');
    else if (change === 'other model') view.model = createClient();
    else if (change === 'hidden') view.active = false;
    else view.mounted = false;
    nlp.resolve({ source: 'fallback' });
    response.resolve({});
    await create;
    assert.deepEqual(requests, []);
    assert.deepEqual(toasts, []);
    assert.deepEqual(haptics, []);
  });
}

test('R29 a row refresh keeps the original title, and a late write cannot report success on another chat', async () => {
  const { model, view, nlp, response, dispatched, requests, toasts, haptics } = conversation();
  const pending = view.createTodoFromSelection('first');
  model.selected = new ResourceRow('c', 'Renamed chat', 'session');
  nlp.resolve({ source: 'native_nlp', dueAt: '', dueDate: '2026-12-30', location: '' });
  await Promise.race([dispatched.promise, pending]);
  model.selected = new ResourceRow('d', 'Other chat', 'session');
  response.resolve({});
  await pending;
  assert.deepEqual(requests, [{
    id: 'A', path: '/api/v1/modules/personal-todos/items',
    body: { title: 'first', notes: 'Original chat', due_date: '2026-12-30' }
  }]);
  assert.deepEqual([toasts, haptics], [[], []]);
});

test('R29 a late acknowledgement stays silent after the active conversation changes', async () => {
  const { model, view, nlp, response, dispatched, requests, toasts, haptics } = conversation();
  nlp.resolve({ source: 'fallback' });
  const pending = view.createTodoFromSelection('first');
  await Promise.race([dispatched.promise, pending]);
  assert.equal(requests.length, 1);
  model.selected = new ResourceRow('other', 'Other', 'session');
  response.resolve({});
  await pending;
  assert.deepEqual([toasts, haptics], [[], []]);
});

test('R29 transport disposal during extraction cannot reject the UI callback or emit a write', async () => {
  const { model, view, nlp, requests, haptics } = conversation();
  const pending = view.createTodoFromSelection('first');
  model.repository = undefined;
  nlp.resolve({ source: 'fallback' });
  await assert.doesNotReject(pending);
  assert.deepEqual(requests, []);
  assert.equal(haptics.includes('success'), false);
});

test('R29 the active selection still creates one todo with visible feedback', async () => {
  const { view, nlp, response, requests, toasts, haptics } = conversation();
  nlp.resolve({ source: 'fallback' });
  response.resolve({});
  await view.createTodoFromSelection('first');
  assert.deepEqual(requests.map(row => [row.id, row.body]), [['A', { title: 'first', notes: 'Original chat' }]]);
  assert.deepEqual([toasts.map(item => item.text), haptics], [['todo_created_toast'], ['success']]);
});
