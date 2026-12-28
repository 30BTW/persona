import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { InboxWorkspace } = await import('../entry/src/main/ets/models/InboxWorkspace.ets');
const clientModel = testFixture(ClientModel, stopClientTimers);
const workspace = testFixture(InboxWorkspace, ws => ws.close());

test('B04 two LocalStore handles on the same database share one live compose draft, another database stays isolated', async t => {
  const open = localStoreDatabase(t);
  const pane = async name => {
    const local = await open(name);
    const client = clientModel(local);
    const repo = { call: async path => path.startsWith('/api/v1/mail/accounts')
      ? { accounts: [{ id: 'inbox-account' }] } : { items: [], sources: [], filters: {} } };
    client.repo = () => repo;
    client.mailModuleAllowed = () => true;
    client.connected = true; client.generation = 1;
    client.profile.id = 'inbox-profile';
    client.profile.manager = 'work';
    const editor = workspace();
    await editor.open(client);
    await editor.openMailCompose();
    assert.equal(editor.mailComposeAccount, 'inbox-account');
    return editor;
  };
  const first = await pane('shared.db'), second = await pane('shared.db'), isolated = await pane('isolated.db');
  first.setMailComposeField('text', 'First window');
  await first.composeWrite;
  assert.equal(first.mailComposeText, 'First window');
  assert.equal(second.mailComposeText, 'First window');
  assert.equal(isolated.mailComposeText, '');
  second.setMailComposeField('text', 'Second window');
  await second.composeWrite;
  assert.equal(first.mailComposeText, 'Second window');
  assert.equal(isolated.mailComposeText, '');
});

test('P1 shared draft keeps persisting via surviving LocalStore handle after originating handle closes and across sheet reopen', async t => {
  const open = localStoreDatabase(t);
  const openPane = async name => {
    const local = await open(name);
    const client = clientModel(local);
    const repo = { call: async path => path.startsWith('/api/v1/mail/accounts')
      ? { accounts: [{ id: 'inbox-account' }] } : { items: [], sources: [], filters: {} } };
    client.repo = () => repo;
    client.mailModuleAllowed = () => true;
    client.connected = true; client.generation = 1;
    client.profile.id = 'inbox-profile';
    client.profile.manager = 'work';
    const editor = workspace();
    await editor.open(client);
    await editor.openMailCompose();
    return { local, client, editor };
  };
  const first = await openPane('shared-close.db'), second = await openPane('shared-close.db');
  first.editor.setMailComposeField('text', 'Initial shared draft');
  await first.editor.composeWrite;
  assert.equal(second.editor.mailComposeText, 'Initial shared draft');

  // Close the originating window AND its LocalStore handle while second stays open.
  await first.editor.close();
  await first.local.close();

  // Surviving window edits and persists cleanly through its open handle.
  second.editor.setMailComposeField('text', 'Edited after first handle closed');
  await second.editor.composeWrite;
  assert.equal(second.editor.mailComposeError, '');
  const key = 'inbox:mail-compose:' + JSON.stringify(['inbox-profile', 'work', 'inbox-account']);
  assert.equal(JSON.parse(await second.client.loadView(key)).text, 'Edited after first handle closed');

  // Closing and reopening the sheet on the surviving window still persists cleanly.
  second.editor.closeMailCompose();
  await second.editor.openMailCompose();
  assert.equal(second.editor.mailComposeText, 'Edited after first handle closed');
  second.editor.setMailComposeField('text', 'Edited after sheet reopen');
  await second.editor.composeWrite;
  assert.equal(second.editor.mailComposeError, '');
  assert.equal(JSON.parse(await second.client.loadView(key)).text, 'Edited after sheet reopen');

  // Full session close retires the in-memory store; reopening cold-loads from SQLite.
  await second.editor.close();
  await second.local.close();
  const cold = await openPane('shared-close.db');
  assert.equal(cold.editor.mailComposeText, 'Edited after sheet reopen');

  // Purging the hub retires the live store immediately.
  await cold.local.purgeHub('inbox-profile');
  cold.editor.setMailComposeField('text', 'After forget');
  await cold.editor.composeWrite;
  assert.notEqual(cold.editor.mailComposeError, '');
});
