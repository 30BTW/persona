import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers } from './support/test-resources.mjs';

// Use the real constructor default as well as an opened parent store. A detached
// default store must never appear writable just because a test adapter uses Map.
registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/ClientModel.ets') && specifier === '../platform/LocalStore') {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { OfflineOutboxQueue } = await import('../entry/src/main/ets/core/OfflineOutboxQueue.ts');

function session(group, manager, id) {
  return Object.assign(new ResourceRow(id, id, 'session'), {
    group, manager, machine: 'computer', session: id, state: 'idle',
    raw: JSON.stringify({ capabilities: { read: true, send: true } })
  });
}

for (const kind of ['side overlay', 'other manager', 'other hub']) {
  test(`B32 ${kind} restores queued text and stages to the shared database under its own target`, async t => {
    const open = localStoreDatabase(t);
    const dbName = 'offline-child.db';
    const primary = new ClientModel(await open(dbName));
    t.after(() => stopClientTimers(primary));
    primary.foreground = false;
    primary.profile = Object.assign(new HubProfile('first'), { manager: 'personal' });
    primary.profiles = [primary.profile, Object.assign(new HubProfile('second'), { manager: 'personal' })];
    const parentRow = session('first', 'personal', 'main');
    assert.equal(await primary.viewFor(parentRow), primary);
    await primary.select(parentRow, false);
    primary.updateDraft('parent text');
    assert.equal(await primary.queueOfflineMessage(primary.draft), true);
    const side = kind === 'side overlay';
    const row = session(kind === 'other hub' ? 'second' : 'first', kind === 'other manager' ? 'work' : 'personal',
      side ? 'side' : 'main');
    const scope = JSON.stringify([row.group, row.manager]);
    const target = JSON.stringify([scope, row.kind, row.machine, row.id]);
    const writer = new OfflineOutboxQueue(await open(dbName));
    await writer.stage(scope, target, 'existing', 'saved text');
    let child;
    if (side) {
      // The overlay opens asynchronously. Wait for the actual selection to finish.
      const select = ClientModel.prototype.select;
      let selected;
      t.mock.method(ClientModel.prototype, 'select', function (...args) {
        selected = select.apply(this, args);
        return selected;
      });
      child = primary.createSideOverlayModel(row);
      await selected;
    } else {
      t.mock.method(ClientModel.prototype, 'selectProfile', async function (profile) {
        this.profile = profile;
        this.connected = true;
      });
      child = await primary.viewFor(row);
      child.connected = false;
      await child.select(row, false);
    }
    t.after(() => stopClientTimers(child));
    assert.equal(child.target(), target);
    assert.equal(child.canCompose(), true);
    const restored = child.offlineQueueItems.map(entry => entry.text);
    await child.setOfflineQueueOptIn(true);
    child.updateDraft('second text');
    const accepted = await child.queueOfflineMessage(child.draft);
    const reopened = new OfflineOutboxQueue(await open(dbName));
    const saved = await reopened.loadChat(scope, target);
    assert.deepEqual((await reopened.loadChat(primary.scope(), primary.target())).items.map(entry => entry.text), ['parent text']);
    assert.deepEqual({ restored, accepted, draft: child.draft, optIn: saved.optIn, queued: saved.items.map(entry => entry.text) },
      { restored: ['saved text'], accepted: true, draft: '', optIn: true, queued: ['saved text', 'second text'] });
  });
}
