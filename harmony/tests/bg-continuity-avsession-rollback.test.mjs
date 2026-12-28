import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const hooks = {
  createSessionImpl: null,
  getWantAgentImpl: null,
  startBgImpl: null,
  updateBgImpl: null,
  stopBgImpl: null,
  sessions: [],
  startCalls: 0,
  updateCalls: 0,
  stopCalls: 0,
  wantAgentCalls: 0,
  reset() {
    this.createSessionImpl = null;
    this.getWantAgentImpl = null;
    this.startBgImpl = null;
    this.updateBgImpl = null;
    this.stopBgImpl = null;
    this.sessions.length = 0;
    this.startCalls = 0;
    this.updateCalls = 0;
    this.stopCalls = 0;
    this.wantAgentCalls = 0;
  }
};
globalThis.__bgRollbackHooks = hooks;

const stubs = new Map([
  ['@kit.BackgroundTasksKit', `
    const h = globalThis.__bgRollbackHooks;
    export const backgroundTaskManager = {
      BackgroundMode: { AUDIO_RECORDING: 1, AUDIO_PLAYBACK: 2, VOIP: 3, DATA_TRANSFER: 4 },
      requestSuspendDelay: () => ({ requestId: 1 }),
      cancelSuspendDelay: () => {},
      startBackgroundRunning: async (...args) => {
        h.startCalls++;
        if (h.startBgImpl) return await h.startBgImpl(...args);
      },
      updateBackgroundRunning: async (...args) => {
        h.updateCalls++;
        if (h.updateBgImpl) return await h.updateBgImpl(...args);
      },
      stopBackgroundRunning: async (...args) => {
        h.stopCalls++;
        if (h.stopBgImpl) return await h.stopBgImpl(...args);
      },
      on: () => {},
      off: () => {}
    };
  `],
  ['@kit.AVSessionKit', `
    const h = globalThis.__bgRollbackHooks;
    export const avSession = {
      PlaybackState: { PLAYBACK_STATE_PLAY: 2 },
      createAVSession: async (_ctx, tag, type) => {
        if (h.createSessionImpl) return await h.createSessionImpl(tag, type);
        const s = {
          id: h.sessions.length + 1,
          tag,
          type,
          activated: false,
          destroyed: false,
          async setAVMetadata() {},
          async setAVPlaybackState() {},
          async activate() { this.activated = true; },
          async deactivate() { this.activated = false; },
          async destroy() { this.destroyed = true; }
        };
        h.sessions.push(s);
        return s;
      }
    };
  `],
  ['@kit.AbilityKit', `
    const h = globalThis.__bgRollbackHooks;
    export const bundleManager = {
      BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
      getBundleInfoForSelfSync: () => ({ name: 'com.persona.test' })
    };
    export const wantAgent = {
      OperationType: { START_ABILITY: 1 },
      WantAgentFlags: { UPDATE_PRESENT_FLAG: 1 },
      getWantAgent: async () => {
        h.wantAgentCalls++;
        if (h.getWantAgentImpl) return await h.getWantAgentImpl();
        return { id: 'agent-1' };
      }
    };
  `],
  ['@ohos.wantAgent', 'export {};']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../core/ContinuationState' || specifier === './BundleInfoCache') {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (stubs.has(specifier)) {
      return { url: 'bg-rb-stub:' + specifier, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('bg-rb-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('bg-rb-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativeBackgroundContinuity } = await import('../entry/src/main/ets/platform/NativeBackgroundContinuity.ets');

function deferred() {
  let resolve;
  const promise = new Promise((r) => { resolve = r; });
  return { promise, resolve };
}

test('failed voip acquire while audio_playback is active restores audio AVSession instead of leaving continuous playback without AVSession', async () => {
  hooks.reset();
  const c = new NativeBackgroundContinuity();
  c.initialize({});

  assert.equal(await c.acquireContinuousTask('tts-1', 'audio_playback', 'Read Aloud'), true);
  assert.equal(c.continuousRunning, true);
  assert.equal(c.avSessionActive, true);
  assert.equal(hooks.sessions.length, 1);
  assert.equal(hooks.sessions[0].type, 'audio');

  // Next createAVSession('voice_call') fails after destroying the previous 'audio' session.
  hooks.createSessionImpl = async (tag, type) => {
    if (type === 'voice_call') throw new Error('voip_session_busy');
    const s = {
      id: hooks.sessions.length + 1,
      tag,
      type,
      activated: false,
      destroyed: false,
      async setAVMetadata() {},
      async setAVPlaybackState() {},
      async activate() { this.activated = true; },
      async deactivate() { this.activated = false; },
      async destroy() { this.destroyed = true; }
    };
    hooks.sessions.push(s);
    return s;
  };

  assert.equal(await c.acquireContinuousTask('call-1', 'voip', 'Urgent Call'), false);
  assert.equal(c.continuousRunning, true, 'existing audio_playback continuous task stays running');
  assert.equal(c.hasActiveMode('audio_playback'), true);
  assert.equal(c.hasActiveMode('voip'), false);
  assert.equal(
    c.avSessionActive,
    true,
    'rolling back failed voip acquire must restore the active audio AVSession for remaining audio_playback lease'
  );
  const liveSessions = hooks.sessions.filter((s) => !s.destroyed);
  assert.equal(liveSessions.length, 1);
  assert.equal(liveSessions[0].type, 'audio');
  await c.stopAll();
});

test('failed voip WantAgent while audio_playback is active switches AVSession back from voice_call to audio', async () => {
  hooks.reset();
  const c = new NativeBackgroundContinuity();
  c.initialize({});

  assert.equal(await c.acquireContinuousTask('tts-1', 'audio_playback', 'Read Aloud'), true);

  // Voice call AVSession succeeds, but getWantAgent fails.
  hooks.getWantAgentImpl = async () => { throw new Error('want_agent_failed'); };

  assert.equal(await c.acquireContinuousTask('call-1', 'voip', 'Urgent Call'), false);
  const liveSessions = hooks.sessions.filter((s) => !s.destroyed);
  assert.equal(liveSessions.length, 1);
  assert.equal(
    liveSessions[0].type,
    'audio',
    'rolling back failed voip acquire must restore audio AVSession rather than leaving voice_call active'
  );
  assert.equal(c.avSessionActive, true);
  await c.stopAll();
});

test('failed startBackgroundRunning while audio_playback was active tears down orphaned AVSession when continuousRunning turns false', async () => {
  hooks.reset();
  const c = new NativeBackgroundContinuity();
  c.initialize({});

  assert.equal(await c.acquireContinuousTask('tts-1', 'audio_playback', 'Read Aloud'), true);

  // OS denies both updateBackgroundRunning and startBackgroundRunning -> continuousRunning becomes false.
  hooks.updateBgImpl = async () => { throw new Error('denied'); };
  hooks.startBgImpl = async () => { throw new Error('denied'); };

  assert.equal(await c.acquireContinuousTask('call-1', 'voip', 'Urgent Call'), false);
  assert.equal(c.continuousRunning, false);
  assert.equal(c.avSessionActive, false, 'no AVSession may remain active when continuousRunning is false');
  assert.equal(hooks.sessions.filter((s) => !s.destroyed).length, 0);
  await c.stopAll();
});

test('stopAll() synchronously aborts in-flight and queued-before-stopAll acquires before startBackgroundRunning', async () => {
  hooks.reset();
  const c = new NativeBackgroundContinuity();
  c.initialize({});

  const enteredWantAgent = deferred();
  const releaseWantAgent = deferred();
  hooks.getWantAgentImpl = async () => {
    enteredWantAgent.resolve();
    await releaseWantAgent.promise;
    return { id: 'agent-1' };
  };

  const p1 = c.acquireContinuousTask('tts-1', 'audio_playback', 'Read Aloud');
  const p2 = c.acquireContinuousTask('rec-1', 'audio_recording', 'Recording');
  await enteredWantAgent.promise;

  // EntryAbility.onDestroy() invokes stopAll() while p1 is awaiting getWantAgent and p2 is queued.
  const stopPromise = c.stopAll();
  releaseWantAgent.resolve();

  const [ok1, ok2] = await Promise.all([p1, p2]);
  await stopPromise;

  assert.equal(ok1, false, 'in-flight acquire must abort immediately on stopAll()');
  assert.equal(ok2, false, 'acquire queued before stopAll() must not execute after stopAll()');
  assert.equal(hooks.startCalls, 0, 'startBackgroundRunning must not be invoked after stopAll() began');
  assert.equal(c.continuousRunning, false);
  assert.equal(c.avSessionActive, false);
  assert.equal(hooks.sessions.filter((s) => !s.destroyed).length, 0);
});

test('bounded deterministic seeded interleaving of acquires, failures, releases, and stopAll preserves AVSession and lease invariants', async () => {
  function lcg(seed) {
    let s = seed >>> 0;
    return () => {
      s = (Math.imul(1664525, s) + 1013904223) >>> 0;
      return s / 0x100000000;
    };
  }

  const kinds = ['audio_recording', 'audio_playback', 'voip', 'data_transfer'];
  for (let seed = 1; seed <= 25; seed++) {
    hooks.reset();
    const rand = lcg(seed);
    const c = new NativeBackgroundContinuity();
    c.initialize({});

    hooks.createSessionImpl = async (tag, type) => {
      if (rand() < 0.25) throw new Error('session_err');
      const s = {
        id: hooks.sessions.length + 1,
        tag,
        type,
        activated: false,
        destroyed: false,
        async setAVMetadata() {},
        async setAVPlaybackState() {},
        async activate() { this.activated = true; },
        async deactivate() { this.activated = false; },
        async destroy() { this.destroyed = true; }
      };
      hooks.sessions.push(s);
      return s;
    };
    hooks.getWantAgentImpl = async () => {
      if (rand() < 0.2) throw new Error('want_err');
      return { id: 'agent' };
    };
    hooks.updateBgImpl = async () => {
      if (rand() < 0.25) throw new Error('update_err');
    };
    hooks.startBgImpl = async () => {
      if (rand() < 0.25) throw new Error('start_err');
    };

    const keys = ['k0', 'k1', 'k2'];
    for (let step = 0; step < 25; step++) {
      const op = Math.floor(rand() * 4);
      if (op === 0 || op === 1) {
        const key = keys[Math.floor(rand() * keys.length)];
        const kind = kinds[Math.floor(rand() * kinds.length)];
        await c.acquireContinuousTask(key, kind, 'Title ' + key);
      } else if (op === 2) {
        const key = keys[Math.floor(rand() * keys.length)];
        await c.releaseContinuousTask(key);
      } else {
        await c.stopAll();
      }

      const liveSessions = hooks.sessions.filter((s) => !s.destroyed);
      assert.ok(liveSessions.length <= 1, `seed=${seed} step=${step}: at most 1 live AVSession, got ${liveSessions.length}`);
      if (!c.continuousRunning) {
        assert.equal(c.avSessionActive, false, `seed=${seed} step=${step}: avSessionActive must be false when not running`);
        assert.equal(liveSessions.length, 0, `seed=${seed} step=${step}: 0 live AVSessions when not running`);
      } else {
        const expectedType = c.hasActiveMode('voip')
          ? 'voice_call'
          : c.hasActiveMode('audio_playback')
            ? 'audio'
            : undefined;
        if (expectedType === undefined) {
          assert.equal(c.avSessionActive, false, `seed=${seed} step=${step}: non-audio/voip modes must not hold AVSession`);
          assert.equal(liveSessions.length, 0);
        } else if (liveSessions.length > 0) {
          assert.equal(
            liveSessions[0].type,
            expectedType,
            `seed=${seed} step=${step}: live AVSession type (${liveSessions[0].type}) must match expected (${expectedType})`
          );
        }
      }
    }
    await c.stopAll();
    assert.equal(hooks.sessions.filter((s) => !s.destroyed).length, 0);
  }
});
