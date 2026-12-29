import { localStoreDatabase } from './local-store-sqlite.mjs';
import { stopClientTimers, testFixture } from './test-resources.mjs';
const { ClientModel } = await import('../../entry/src/main/ets/models/ClientModel.ets');
const { HubRepository } = await import('../../entry/src/main/ets/models/HubRepository.ets');
const { InboxWorkspace } = await import('../../entry/src/main/ets/models/InboxWorkspace.ets');
const { ResourceRow } = await import('../../entry/src/main/ets/models/Wire.ets');
const clientModel = testFixture(ClientModel, stopClientTimers);
const inbox = testFixture(InboxWorkspace, workspace => workspace.close());
export const inboxItem = (id, version = 'v1') => ({
  id, version, title: 'Topic ' + id, manager: 'work', kind: 'dm', source: 'lark', account: 'primary'
});
export const asRow = item => ResourceRow.from(item, 'inbox');

// Real client leases, SQLite transactions and HubRepository admission. Only
// the native transport is replaced by the test's controlled receipts.
export async function inboxResultHost(t, items, respond) {
  const local = await localStoreDatabase(t)('inbox-result.db');
  const client = clientModel(local), calls = [];
  client.connected = true;
  client.generation = 1;
  client.profile.id = 'inbox-profile';
  client.profile.manager = 'work';
  client.features = ['messaging'];
  client.mailModuleAllowed = () => true;
  const transport = {
    close() {},
    async request(path, method, request, op) {
      const [route, query] = path.split('?');
      const call = { route, method, body: request ? JSON.parse(request) : {}, op, query: new URLSearchParams(query) };
      calls.push(call);
      const response = await respond(call);
      if (response !== undefined) return JSON.stringify(response);
      if (route === '/api/v1/inbox') return JSON.stringify({ items });
      if (route === '/api/v1/messaging') return JSON.stringify({ sources: [{ id: 'im', capabilities: ['accounts', 'threads'] }] });
      if (route.endsWith('/me')) return '{"account":"primary","user_id":"me"}';
      if (route.endsWith('/status')) return '{"configured":true,"connected":true,"signed_in":true}';
      if (route.endsWith('/accounts')) return '{"account":"primary","accounts":[{"id":"primary"}]}';
      if (route.endsWith('/messages')) return '{"account":"primary","messages":[]}';
      const item = items.find(row => route === '/api/v1/inbox/' + row.id);
      return JSON.stringify(item || {});
    }
  };
  const repo = new HubRepository({ hubId: client.profile.id, managerId: 'work' }, local, () => {}, 'work', transport);
  client.repository = repo;
  return {
    client, repo, calls, local, inbox,
    posts: () => calls.filter(call => call.method === 'POST'),
    async open(item) {
      const workspace = inbox();
      await workspace.open(client, item && asRow(item));
      return workspace;
    }
  };
}
