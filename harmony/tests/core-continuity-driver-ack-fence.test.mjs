import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (existsSync(base)) return { url: base.href, shortCircuit: true };
      const tsUrl = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(tsUrl)) return { url: tsUrl.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { CoreContinuityDriver } = await import('../entry/src/main/ets/core/CoreContinuityDriver.ts');

function createMockCoreFactory(options = {}) {
  const dispatched = [];
  const patches = new Map();
  let hostRef = null;
  let versionCounter = 0;

  const factory = () => ({
    open(host) {
      hostRef = host;
    },
    dispatch(action) {
      dispatched.push(action);
      if (options.onDispatch) {
        const result = options.onDispatch(action, { host: hostRef, patches });
        if (typeof result === 'boolean') return result;
      }
      if (action.kind === 'ack') {
        const version = ++versionCounter;
        const base = patches.get(action.chat) ?? {
          version,
          ops: [],
          covered: 0,
          history: null,
          has_more: null,
          loaded_once: false,
          verified: false,
          acked: action.seq
        };
        patches.set(action.chat, { ...base, version, acked: action.seq });
        hostRef?.changedChat?.(action.chat, version);
      }
      return true;
    },
    drain(chat) {
      const next = patches.get(chat) ?? null;
      patches.delete(chat);
      return next;
    },
    flush() { return true; },
    close() {}
  });

  return { factory, dispatched, patches, getHost: () => hostRef };
}

test('openChat and resetScope clear stale acked sequence from previous chat scope', async () => {
  const mock = createMockCoreFactory();
  const driver = new CoreContinuityDriver('m1/s1', { clientFactory: mock.factory });

  await driver.openChat(null);
  assert.equal(driver.state().acked, 1);

  await driver.ack();
  assert.equal(driver.state().acked, 2);

  // Opening a new chat without delivering an ack yet must not expose the previous chat's acked seq.
  let observedAckBeforeSecondAck = 'unset';
  const mock2 = createMockCoreFactory({
    onDispatch(action) {
      if (action.kind === 'ack' && action.chat.startsWith('2|')) {
        observedAckBeforeSecondAck = driver2.state().acked;
        return false; // hold ack so we inspect freshly-opened state
      }
      return undefined;
    }
  });
  const driver2 = new CoreContinuityDriver('m1/s1', { clientFactory: mock2.factory });
  await driver2.openChat(null);
  assert.equal(driver2.state().acked, 1);
  await driver2.openChat(null);
  assert.equal(observedAckBeforeSecondAck, null, 'openChatInRust must reset acked to null');

  // resetScope must also reset acked to null.
  driver.resetScope();
  assert.equal(driver.state().acked, null, 'resetScope must reset acked to null');
});

test('onStateChanged receives updated patch.acked and re-entrant openChat inside onStateChanged does not resolve new chat waiters', async () => {
  const observedStates = [];
  let triggerReentrantOpen = false;
  let secondOpenPromise = null;
  let secondOpenResolved = false;

  const mock = createMockCoreFactory({
    onDispatch(action, ctx) {
      if (action.kind === 'ack' && action.chat.startsWith('1|') && action.seq === 2) {
        ctx.patches.set(action.chat, {
          version: 10,
          ops: [{ kind: 'insert', index: 0, id: '1#0', json: '{"id":"1#0","seq":1,"kind":"text","text":"hi"}' }],
          covered: 1,
          history: 'h1',
          has_more: false,
          loaded_once: true,
          verified: true,
          acked: 2
        });
        ctx.host?.changedChat?.(action.chat, 10);
        return true;
      }
      // Hold ack for chat 2 so its waiter remains pending unless erroneously resolved by chat 1's patch.
      if (action.kind === 'ack' && action.chat.startsWith('2|')) {
        return true;
      }
      return undefined;
    }
  });

  const driver = new CoreContinuityDriver('m1/s1', {
    clientFactory: mock.factory,
    callbacks: {
      onStateChanged(state) {
        observedStates.push(state);
        if (triggerReentrantOpen) {
          triggerReentrantOpen = false;
          secondOpenPromise = driver.openChat(null).then(() => { secondOpenResolved = true; });
        }
      }
    }
  });

  await driver.openChat(null);
  triggerReentrantOpen = true;
  await driver.ack(2);

  // The state snapshot delivered to onStateChanged must already reflect patch.acked (2).
  assert.equal(observedStates.at(-1).acked, 2, 'onStateChanged must observe patch.acked');

  // Re-entrant openChat started chat 2 whose ack (seq 3) was never answered; chat 1's patch must not overwrite acked or resolve it.
  await new Promise((resolve) => setTimeout(resolve, 0));
  assert.equal(driver.state().acked, null, 'stale chat 1 patch must not overwrite chat 2 acked after re-entrant openChat');
  assert.equal(secondOpenResolved, false, 'stale chat 1 patch must not resolve chat 2 pending ack waiter');
  assert.ok(secondOpenPromise);

  driver.close();
  await secondOpenPromise;
});

test('re-entrant openChat during submitRustAction does not dispatch ackAction to the closed chat', async () => {
  let triggered = false;
  const mock = createMockCoreFactory({
    onDispatch(action) {
      if (!triggered && action.kind === 'hub_changed') {
        triggered = true;
        // Synchronously switch to a fresh chat scope while hub_changed is being dispatched.
        void driver.openChat(null);
        return true;
      }
      return undefined;
    }
  });

  const driver = new CoreContinuityDriver('m1/s1', { clientFactory: mock.factory });
  await driver.openChat(null);
  const firstChat = driver.activeChat;
  assert.ok(firstChat.startsWith('1|'));

  await driver.hubChanged();

  const closeIdx = mock.dispatched.findIndex((a) => a.kind === 'close_chat' && a.chat === firstChat);
  assert.ok(closeIdx >= 0, 're-entrant openChat should close firstChat');
  const staleAcksAfterClose = mock.dispatched
    .slice(closeIdx + 1)
    .filter((a) => a.kind === 'ack' && a.chat === firstChat);
  assert.deepEqual(staleAcksAfterClose, [], 'must not dispatch ackAction to a closed chat after re-entrant openChat');

  driver.close();
});
