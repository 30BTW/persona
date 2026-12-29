import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier.startsWith('./') && !specifier.endsWith('.ts') && !specifier.endsWith('.mjs') && context.parentURL?.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return nextResolve(specifier, context);
  }
});

const { HubDictationSession } = await import('../entry/src/main/ets/core/HubDictationSession.ts');

function makeRng(seed) {
  let state = seed >>> 0;
  return () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state / 0x100000000;
  };
}

test('HubDictationSession.stop fails closed and resolves waiters when socket.sendText throws synchronously', async () => {
  let onTextCb;
  let closeCount = 0;
  let changedCount = 0;
  const socket = {
    async connect(onText, _onClosed) {
      onTextCb = onText;
    },
    sendText(payload) {
      if (payload.includes('"stop"')) {
        throw new Error('socket_broken_pipe');
      }
      return true;
    },
    sendBinary() { return true; },
    close() { closeCount++; }
  };

  const session = new HubDictationSession(socket, () => { changedCount++; });
  session.open(5_000);
  await Promise.resolve();
  onTextCb(JSON.stringify({ type: 'ready' }));
  assert.equal(session.state(), 'live');

  // Must NOT throw synchronously or hang in 'stopping'; must resolve false, transition to 'failed', and close socket
  const finished = await session.stop(5_000);
  assert.equal(finished, false);
  assert.equal(session.state(), 'failed');
  assert.equal(session.failure(), 'closed');
  assert.equal(session.isWorking(), false);
  assert.equal(closeCount, 1);
  assert.ok(changedCount >= 2);
  // Follow-up stop() must resolve immediately to false instead of hanging forever
  assert.equal(await session.stop(5_000), false);
});

test('HubDictationSession.open fails closed and clears readyTimer when socket.connect throws synchronously', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  let closeCount = 0;
  const socket = {
    connect() {
      throw new Error('ws_create_failed');
    },
    sendText() { return true; },
    sendBinary() { return true; },
    close() { closeCount++; }
  };

  const session = new HubDictationSession(socket);
  assert.doesNotThrow(() => session.open(5_000));
  assert.equal(session.state(), 'failed');
  assert.equal(session.failure(), 'closed');
  assert.equal(session.isWorking(), false);
  assert.equal(closeCount, 1);
  // Advancing past readyWaitMs must not overwrite failure reason with 'timeout'
  t.mock.timers.tick(6_000);
  assert.equal(session.failure(), 'closed');
});

test('seeded interleaving: synchronous throws across connect/sendText/sendBinary never wedge HubDictationSession', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  for (let seed = 1; seed <= 64; seed++) {
    const rng = makeRng(seed);
    const failAt = Math.floor(rng() * 4); // 0=connect throw, 1=start throw, 2=binary throw, 3=stop throw
    let onTextCb;
    let onClosedCb;
    let closedCalls = 0;
    const socket = {
      connect(onText, onClosed) {
        onTextCb = onText;
        onClosedCb = onClosed;
        if (failAt === 0) throw new Error('sync_connect_fail');
        return Promise.resolve();
      },
      sendText(payload) {
        if (failAt === 1 && payload.includes('"start"')) throw new Error('sync_start_fail');
        if (failAt === 3 && payload.includes('"stop"')) throw new Error('sync_stop_fail');
        return true;
      },
      sendBinary() {
        if (failAt === 2) throw new Error('sync_bin_fail');
        return true;
      },
      close() { closedCalls++; }
    };

    const session = new HubDictationSession(socket);
    session.open(2_000);
    await Promise.resolve();
    if (session.state() === 'connecting' && onTextCb) {
      onTextCb(JSON.stringify({ type: 'ready' }));
    }
    if (session.state() === 'live') {
      session.pushAudio(new Uint8Array(640).fill(7));
    }
    const stopPromise = session.stop(2_000);
    if (rng() < 0.3 && onClosedCb) onClosedCb();
    t.mock.timers.tick(3_000);
    const res = await stopPromise;
    assert.equal(res, false, `seed=${seed} failAt=${failAt} must resolve false`);
    assert.equal(session.state(), 'failed', `seed=${seed} failAt=${failAt} must terminate in failed`);
    assert.equal(session.isWorking(), false, `seed=${seed} failAt=${failAt} must not stay working`);
    assert.equal(closedCalls, 1, `seed=${seed} failAt=${failAt} must close socket exactly once`);
  }
});
