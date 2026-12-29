// Creating a to-do from the resource page and from shared or selected text (#34278). Runs the real
// ClientModel, controller, repository and write journal against a synthetic transport.
import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure } = await import('client-boundary:../platform/HubTransport');
const createClient = testFixture(ClientModel, stopClientTimers);

const ITEMS = '/api/v1/modules/personal-todos/items', LEGACY = '/api/v1/todos';

function failure(status, code, rawBody) {
  return Object.assign(new HttpFailure(status, code), { rawBody });
}
const routeAbsent = () => failure(404, 'http_error', '404 page not found\n');

function fixture({ features = [], roster, post = () => ({ item: { id: 'p-1' } }), list } = {}) {
  const model = createClient();
  model.profile = new HubProfile('hub', 'Hub', 'https://example.com/');
  model.profile.manager = 'work';
  model.rosterDefaultId = 'work';
  model.connected = true;
  model.features = features;
  model.managers = (roster ?? []).map(row => ResourceRow.from(row, 'manager'));
  const posts = [];
  const transport = {
    async request(path, method, body, op) {
      if (method === 'GET') { await list?.(); return JSON.stringify(path.includes('/managers') ? { managers: [] } : { todos: [], items: [], tasks: [] }); }
      posts.push({ path, method, body: JSON.parse(body), op });
      return JSON.stringify(await post(path));
    },
    close() {}
  };
  model.repository = new HubRepository({ hubId: 'hub', managerId: 'work' }, model.local, () => {}, 'work', transport);
  return { model, posts };
}

const newRow = () => { const row = new ResourceRow('', 'Buy milk', 'todo'); row.manager = 'work'; return row; };
const entries = {
  resource: model => model.saveResource(newRow(), 'Buy milk', 'Two bottles'),
  text: model => model.createTodoFromText('Buy milk')
};
const on = ['modules', 'module.personal-todos'];

for (const [name, create] of Object.entries(entries)) {
  test(`${name}: a personal item goes to the module and never to /todos or /tasks`, async () => {
    for (const options of [{ features: on }, { roster: [{ id: 'work', module_features: on }] }]) {
      const { model, posts } = fixture(options);
      assert.equal(await create(model), true);
      assert.deepEqual(posts.map(call => call.path), [ITEMS]);
      assert.equal(posts[0].body.title, 'Buy milk');
    }
  });

  test(`${name}: a switched-off module sends nothing and shows the reason`, async () => {
    for (const options of [
      { features: ['modules'] },
      // The target manager's own list wins over the hub's.
      { features: on, roster: [{ id: 'work', module_features: ['modules', 'module.health'] }] }
    ]) {
      const { model, posts } = fixture(options);
      assert.equal(await create(model), false);
      assert.deepEqual(posts, []);
      assert.equal(model.error, 'personal_todos_module_off');
    }
  });

  test(`${name}: unknown capabilities verify the module route instead of guessing /todos`, async () => {
    for (const options of [
      {},
      // An existing target entry without module_features is unknown even if hub features say "modules".
      { features: ['modules'], roster: [{ id: 'work' }] },
      // A non-default target with no roster declaration is unknown for the same reason.
      { roster: [{ id: 'other' }] }
    ]) {
      const { model, posts } = fixture({ ...options, post: () => ({ item: { id: 'p-1' } }) });
      assert.equal(await create(model), true);
      assert.deepEqual(posts.map(call => call.path), [ITEMS]);
    }
  });

  test(`${name}: an older server without the module route falls back to /todos with the same operation`, async () => {
    for (const options of [{}, { features: ['modules'], roster: [{ id: 'work' }] }]) {
      const { model, posts } = fixture({
        ...options,
        post: path => {
          if (path === ITEMS) throw routeAbsent();
          return { todo: { id: 't-1' } };
        }
      });
      assert.equal(await create(model), true);
      assert.deepEqual(posts.map(call => call.path), [ITEMS, LEGACY]);
      assert.ok(posts[0].op);
      assert.equal(posts[0].op, posts[1].op);
    }
  });

  test(`${name}: an absent module route falls back once with the same operation`, async () => {
    const { model, posts } = fixture({ features: on, post: path => {
      if (path === ITEMS) throw routeAbsent();
      return { todo: { id: 't-1' } };
    } });
    assert.equal(await create(model), true);
    assert.deepEqual(posts.map(call => call.path), [ITEMS, LEGACY]);
    assert.ok(posts[0].op);
    assert.equal(posts[0].op, posts[1].op);
    assert.deepEqual(posts[0].body, posts[1].body);
  });

  test(`${name}: a fallback that also fails is not tried again`, async () => {
    const { model, posts } = fixture({ features: on, post: () => { throw routeAbsent(); } });
    assert.equal(await create(model), false);
    assert.deepEqual(posts.map(call => call.path), [ITEMS, LEGACY]);
  });

  test(`${name}: a business refusal never falls back`, async () => {
    for (const [status, code] of [[404, 'not_found'], [403, 'forbidden'], [422, 'invalid_title'], [500, 'internal']]) {
      const { model, posts } = fixture({ features: on, post: () => {
        throw failure(status, code, JSON.stringify({ code, error: 'refused by the handler' }));
      } });
      assert.equal(await create(model), false);
      assert.deepEqual(posts.map(call => call.path), [ITEMS]);
    }
  });

  test(`${name}: a second tap during the request creates one item`, async () => {
    const pending = Promise.withResolvers();
    const { model, posts } = fixture({ features: on, post: () => pending.promise });
    const first = create(model), second = create(model);
    assert.equal(await second, false);
    pending.resolve({ item: { id: 'p-1' } });
    assert.equal(await first, true);
    assert.deepEqual(posts.map(call => call.path), [ITEMS]);
    // The guard ends with the create: the same title can be added again on purpose.
    assert.equal(await create(model), true);
    assert.equal(posts.length, 2);
  });
}

test('resource: a tap while the list is re-read after the create does not create again', async () => {
  const reading = Promise.withResolvers(), started = Promise.withResolvers();
  const { model, posts } = fixture({ features: on, list: () => { started.resolve(); return reading.promise; } });
  const first = entries.resource(model);
  await started.promise;
  assert.equal(posts.length, 1);
  const second = entries.resource(model);
  reading.resolve();
  assert.deepEqual(await Promise.all([first, second]), [true, false]);
  assert.equal(posts.length, 1);
});

test('the repository no longer creates to-dos on its own', async () => {
  const { model, posts } = fixture({ features: on });
  await assert.rejects(() => model.repository.save(newRow(), 'Buy milk', ''), /unsupported/);
  assert.deepEqual(posts, []);
});
