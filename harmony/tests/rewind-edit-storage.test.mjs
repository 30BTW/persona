import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import './support/client-model-host.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers } from './support/test-resources.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/SessionRevision.ets')) {
      if (specifier === '../platform/HubTransport') return {url:'client-boundary:' + specifier, shortCircuit:true};
      if (specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { SessionRevision } = await import('../entry/src/main/ets/models/SessionRevision.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

test('B06: a competing window writing after the last read prevents the first rewind POST', async t => {
  const model = new ClientModel();
  t.after(() => stopClientTimers(model));
  model.profile = new HubProfile('test');
  model.profile.manager = 'personal';
  model.connected = true;
  model.selected = ResourceRow.from({
    id:'s1', session_id:'s1', machine_id:'m1', manager:'personal', status:'idle',
    agent:'claude', assistant:true, capabilities:{read:true,send:true,rewind:true,edit_in_place:true}
  }, 'session');
  model.sessions = [model.selected];
  model.canSend = () => true;
  const calls = [];
  model.repository = {
    async call(path) {
      calls.push(path);
      return {history:'h2',branch_group_id:'new'};
    }
  };
  const revision = new SessionRevision();
  t.after(() => revision.hide());
  revision.open(model, model.selected, [{id:'u1#0',seq:1,role:'user',kind:'text',text:'old'}], true, 'h1');
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(revision.beginEdit('u1#0'), true);
  revision.updateEditText('local edit');
  const db = model.local;
  const write = db.put.bind(db), batch = db.updateRecords.bind(db);
  let winner = '';
  function race(key) {
    // An independent process cannot join a JavaScript queue. It commits at
    // the storage boundary, between the old read and SQLite's conditional write.
    if (winner || !key.includes('inline-edit:')) return;
    winner = key;
    db.data.set(key, 'other window');
  }
  db.put = async (key, ...args) => { race(key); return write(key, ...args); };
  db.updateRecords = async (key, ...args) => { race(key); return batch(key, ...args); };
  assert.equal(await revision.submitEdit(), false);
  assert.deepEqual(calls, []);
  assert.equal(db.data.get(winner), 'other window');
  assert.equal(revision.editState, 'editing');
  assert.equal(revision.editText, 'local edit');
});
