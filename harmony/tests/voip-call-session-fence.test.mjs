import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

let reportIncomingImpl = async () => 0;
let createAvSessionImpl = null;
let createPixelMapImpl = null;
let uiEventListener = null;
const voipStateChanges = [];
const audioChanges = [];
const createdSessions = [];
const createdPixelMaps = [];

function makeMockSession(id) {
  const s = {
    id,
    activated: false,
    deactivated: false,
    destroyed: false,
    states: [],
    handlers: {},
    on(event, callback) { this.handlers[event] = callback; },
    async setCallMetadata(meta) { this.name = meta.name; },
    async setAVCallState(st) { this.states.push(st); },
    async activate() { this.activated = true; },
    async deactivate() { this.deactivated = true; },
    async destroy() { this.destroyed = true; }
  };
  createdSessions.push(s);
  return s;
}

function makeMockPixelMap(id) {
  const pm = {
    id,
    released: false,
    async release() { this.released = true; }
  };
  createdPixelMaps.push(pm);
  return pm;
}

globalThis.canIUse = () => true;

globalThis.__voipTestHooks = {
  reset() {
    reportIncomingImpl = async () => 0;
    createAvSessionImpl = async () => makeMockSession(createdSessions.length + 1);
    createPixelMapImpl = async () => makeMockPixelMap(createdPixelMaps.length + 1);
    uiEventListener = null;
    voipStateChanges.length = 0;
    audioChanges.length = 0;
    createdSessions.length = 0;
    createdPixelMaps.length = 0;
  },
  setReportIncoming(fn) { reportIncomingImpl = fn; },
  setCreateAvSession(fn) { createAvSessionImpl = fn; },
  setCreatePixelMap(fn) { createPixelMapImpl = fn; },
  makeMockSession,
  makeMockPixelMap,
  voipStateChanges,
  createdSessions,
  createdPixelMaps,
  reportIncomingCall: (attr) => reportIncomingImpl(attr),
  reportCallStateChange: async (callId, state) => { voipStateChanges.push({ callId, state }); },
  reportCallAudioEventChange: async (callId, event) => { audioChanges.push({ callId, event }); },
  on(_ev, cb) { uiEventListener = cb; },
  off(_ev, cb) { if (uiEventListener === cb) uiEventListener = null; },
  emitUiEvent(info) { if (uiEventListener) uiEventListener(info); },
  createAVSession: (...args) => createAvSessionImpl(...args),
  createPixelMap: (...args) => createPixelMapImpl(...args)
};

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.AVSessionKit', `export const avSession = {
    CallState: { CALL_STATE_IDLE: 0, CALL_STATE_INCOMING: 1, CALL_STATE_ACTIVE: 2, CALL_STATE_HOLDING: 3 },
    createAVSession: (...args) => globalThis.__voipTestHooks.createAVSession(...args)
  };`],
  ['@kit.CallServiceKit', `export const voipCall = {
    VoipCallType: { VOIP_CALL_VOICE: 0 },
    VoipCallState: { VOIP_CALL_STATE_RINGING: 1, VOIP_CALL_STATE_ANSWERED: 2, VOIP_CALL_STATE_ACTIVE: 3, VOIP_CALL_STATE_HOLDING: 4, VOIP_CALL_STATE_DISCONNECTED: 5 },
    ErrorReason: { ERROR_NONE: 0 },
    CallAudioEvent: { AUDIO_EVENT_MUTED: 1, AUDIO_EVENT_UNMUTED: 2, AUDIO_EVENT_SPEAKER_ON: 3, AUDIO_EVENT_SPEAKER_OFF: 4 },
    VoipCallUiEvent: { VOIP_CALL_EVENT_VOICE_ANSWER: 1, VOIP_CALL_EVENT_VIDEO_ANSWER: 2, VOIP_CALL_EVENT_REJECT: 3, VOIP_CALL_EVENT_HANGUP: 4, VOIP_CALL_EVENT_MUTED: 5, VOIP_CALL_EVENT_UNMUTED: 6, VOIP_CALL_EVENT_SPEAKER_ON: 7, VOIP_CALL_EVENT_SPEAKER_OFF: 8 },
    on: (ev, cb) => globalThis.__voipTestHooks.on(ev, cb),
    off: (ev, cb) => globalThis.__voipTestHooks.off(ev, cb),
    reportIncomingCall: (attr) => globalThis.__voipTestHooks.reportIncomingCall(attr),
    reportCallStateChange: (id, st) => globalThis.__voipTestHooks.reportCallStateChange(id, st),
    reportCallAudioEventChange: (id, ev) => globalThis.__voipTestHooks.reportCallAudioEventChange(id, ev)
  };`],
  ['@kit.ImageKit', `export const image = {
    PixelMapFormat: { RGBA_8888: 3 },
    createPixelMap: (...args) => globalThis.__voipTestHooks.createPixelMap(...args)
  };`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'voip-fence-stub:' + specifier, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('voip-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('voip-fence-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativeVoipCallBridge } = await import('../entry/src/main/ets/platform/NativeVoipCall.ets');

test('disconnect during in-flight reportIncomingCall cancels late system call UI and skips AVSession activation', async () => {
  globalThis.__voipTestHooks.reset();
  const bridge = new NativeVoipCallBridge();

  let ringStarted;
  let releaseRing;
  const started = new Promise((r) => { ringStarted = r; });
  const gate = new Promise((r) => { releaseRing = r; });

  globalThis.__voipTestHooks.setReportIncoming(async () => {
    ringStarted();
    await gate;
    return 0; // ERROR_NONE
  });

  const ringPromise = bridge.reportIncomingCall({}, 'call-1', 'Urgent');
  await started;

  // Call ends before CallServiceKit finishes reporting incoming call.
  await bridge.reportCallStateChange('call-1', 'disconnected');

  releaseRing();
  const res = await ringPromise;

  assert.equal(res.systemCallUiShown, false, 'cancelled incoming call must not report systemCallUiShown=true');
  assert.equal(res.avSessionActive, false, 'cancelled incoming call must not activate AVSession');
  assert.equal(bridge.activeSessionCallId(), '', 'cancelled call must not stay active');
  assert.equal(globalThis.__voipTestHooks.createdSessions.length, 0, 'cancelled call must not create AVSession');
  assert.ok(
    globalThis.__voipTestHooks.voipStateChanges.some((c) => c.callId === 'call-1' && c.state === 5),
    'late-acknowledged system call must be disconnected immediately'
  );
  await bridge.cleanup();
});

test('activateVoiceCallSession coalesces concurrent creation and destroys AVSession if deactivated mid-create', async () => {
  globalThis.__voipTestHooks.reset();
  const bridge = new NativeVoipCallBridge();

  let createStarted;
  let releaseCreate;
  const started = new Promise((r) => { createStarted = r; });
  const gate = new Promise((r) => { releaseCreate = r; });

  globalThis.__voipTestHooks.setCreateAvSession(async () => {
    createStarted();
    await gate;
    return globalThis.__voipTestHooks.makeMockSession(globalThis.__voipTestHooks.createdSessions.length + 1);
  });

  const a1 = bridge.activateVoiceCallSession({}, 'Persona', 'active', false, 'call-a');
  await started;
  const a2 = bridge.activateVoiceCallSession({}, 'Persona', 'active', false, 'call-a');

  // Deactivate while AVSession creation is still in flight.
  await bridge.deactivateVoiceCallSession();
  releaseCreate();
  const [ok1, ok2] = await Promise.all([a1, a2]);

  assert.equal(ok1, false);
  assert.equal(ok2, false);
  assert.equal(globalThis.__voipTestHooks.createdSessions.length, 1, 'concurrent activations must coalesce createAVSession');
  assert.equal(globalThis.__voipTestHooks.createdSessions[0].activated, false, 'torn-down AVSession must not activate');
  assert.equal(globalThis.__voipTestHooks.createdSessions[0].destroyed, true, 'torn-down AVSession must be destroyed');
  await bridge.cleanup();
});

test('stale reportCallStateChange(call-1, disconnected) does not tear down active call-2 AVSession', async () => {
  globalThis.__voipTestHooks.reset();
  const bridge = new NativeVoipCallBridge();

  await bridge.reportIncomingCall({}, 'call-2', 'Active Call');
  assert.equal(bridge.activeSessionCallId(), 'call-2');
  assert.equal(globalThis.__voipTestHooks.createdSessions.length, 1);
  assert.equal(globalThis.__voipTestHooks.createdSessions[0].destroyed, false);

  // Late disconnect arrives for an older superseded call-1.
  const ok = await bridge.reportCallStateChange('call-1', 'disconnected');
  assert.equal(ok, false);
  assert.equal(bridge.activeSessionCallId(), 'call-2', 'stale disconnect must not clear active call-2');
  assert.equal(
    globalThis.__voipTestHooks.createdSessions[0].destroyed,
    false,
    'stale disconnect for call-1 must not destroy active call-2 AVSession'
  );
  await bridge.cleanup();
});

test('cleanup during in-flight createPixelMap releases late-created PixelMap', async () => {
  globalThis.__voipTestHooks.reset();
  const bridge = new NativeVoipCallBridge();

  let pmStarted;
  let releasePm;
  const started = new Promise((r) => { pmStarted = r; });
  const gate = new Promise((r) => { releasePm = r; });

  globalThis.__voipTestHooks.setCreatePixelMap(async () => {
    pmStarted();
    await gate;
    return globalThis.__voipTestHooks.makeMockPixelMap(1);
  });

  const ringPromise = bridge.reportIncomingCall({}, 'call-pm', 'Caller');
  await started;
  await bridge.cleanup();
  releasePm();
  await ringPromise;

  assert.equal(globalThis.__voipTestHooks.createdPixelMaps.length, 1);
  assert.equal(
    globalThis.__voipTestHooks.createdPixelMaps[0].released,
    true,
    'PixelMap created across cleanup() must be released immediately'
  );
});

test('a synchronous AVSession creation failure allows a subsequent activation', async () => {
  const hooks = globalThis.__voipTestHooks;
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  let calls = 0;
  hooks.setCreateAvSession(() => {
    if (++calls === 1) throw new Error('creation rejected before returning a promise');
    return Promise.resolve(hooks.makeMockSession(calls));
  });

  assert.equal(await bridge.activateVoiceCallSession({}, 'Persona'), false);
  assert.equal(await bridge.activateVoiceCallSession({}, 'Persona'), true);
  assert.equal(calls, 2);
  await bridge.cleanup();
});

test('a late AVSession creation cannot clear a pending replacement', async () => {
  const hooks = globalThis.__voipTestHooks;
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  const first = Promise.withResolvers();
  const replacement = Promise.withResolvers();
  let calls = 0;
  hooks.setCreateAvSession(() => (++calls === 1 ? first : replacement).promise);
  const old = bridge.activateVoiceCallSession({}, 'Persona');
  await bridge.deactivateVoiceCallSession();
  const current = bridge.activateVoiceCallSession({}, 'Persona');
  const stale = hooks.makeMockSession(1);
  first.resolve(stale);
  assert.equal(await old, false);
  assert.equal(stale.destroyed, true);
  const concurrent = bridge.activateVoiceCallSession({}, 'Persona');
  replacement.resolve(hooks.makeMockSession(2));

  assert.deepEqual(await Promise.all([current, concurrent]), [true, true]);
  assert.equal(calls, 2);
  await bridge.cleanup();
});

test('reportIncomingCall disconnects prior VoIP call and keeps replacement call tearable when CallServiceKit rejects replacement', async () => {
  const hooks = globalThis.__voipTestHooks;
  hooks.reset();
  const bridge = new NativeVoipCallBridge();

  const events = [];
  hooks.setReportIncoming(async (attr) => {
    events.push({ kind: 'incoming', callId: attr.callId });
    return attr.callId === 'call-A' ? 0 : 1; // call-B rejected as busy
  });

  const first = await bridge.reportIncomingCall({}, 'call-A', 'Caller A');
  assert.equal(first.systemCallUiShown, true);
  assert.equal(first.avSessionActive, true);
  assert.equal(bridge.activeSessionCallId(), 'call-A');

  const second = await bridge.reportIncomingCall({}, 'call-B', 'Caller B');
  assert.equal(second.systemCallUiShown, false);
  assert.equal(second.avSessionActive, true);
  assert.equal(bridge.activeSessionCallId(), 'call-B');
  assert.ok(
    hooks.voipStateChanges.some((c) => c.callId === 'call-A' && c.state === 5),
    'prior CallServiceKit call-A must be reported DISCONNECTED before ringing replacement call-B'
  );

  // Hanging up call-B must tear down call-B AVSession instead of rejecting call-B against stale call-A.
  await bridge.reportCallStateChange('call-B', 'disconnected');
  assert.equal(bridge.activeSessionCallId(), '', 'call-B must clear active call on disconnect');
  assert.equal(
    hooks.createdSessions[0].destroyed,
    true,
    'call-B AVSession must be destroyed on disconnect even when CallServiceKit rejected call-B'
  );
  await bridge.cleanup();
});

test('reportCallStateChange and reportAudioEvent follow currentCallId when an in-app session supersedes a prior VoIP call', async () => {
  const hooks = globalThis.__voipTestHooks;
  hooks.reset();
  const bridge = new NativeVoipCallBridge();

  await bridge.reportIncomingCall({}, 'call-A', 'Caller A');
  await bridge.activateVoiceCallSession({}, 'Persona', 'active', false, 'voice-B');
  assert.equal(bridge.activeSessionCallId(), 'voice-B');

  await bridge.reportAudioEvent('voice-B', true);
  assert.equal(bridge.isMuted(), true, 'reportAudioEvent for active currentCallId must update mute state');

  await bridge.reportCallStateChange('voice-B', 'disconnected');
  assert.equal(hooks.createdSessions[0].destroyed, true, 'disconnecting currentCallId must destroy AVSession');
  assert.equal(bridge.isMuted(), false);
  await bridge.cleanup();
  assert.ok(
    hooks.voipStateChanges.some((c) => c.callId === 'call-A' && c.state === 5),
    'cleanup must still disconnect any remaining CallServiceKit call'
  );
});

test('stale VoIP UI mute event for superseded call does not mutate active call mute state', async () => {
  const hooks = globalThis.__voipTestHooks;
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  bridge.setCallbacks({
    onAnswer() {},
    onReject() {},
    onHangUp() {},
    onMuteChanged() {},
    onSpeakerChanged() {}
  });

  await bridge.reportIncomingCall({}, 'call-A', 'Caller A');
  await bridge.reportIncomingCall({}, 'call-B', 'Caller B');
  assert.equal(bridge.activeSessionCallId(), 'call-B');
  assert.equal(bridge.isMuted(), false);

  hooks.emitUiEvent({ callId: 'call-A', voipCallUiEvent: 5 }); // VOIP_CALL_EVENT_MUTED for stale call-A
  assert.equal(bridge.isMuted(), false, 'stale call-A mute UI event must not mute active call-B');

  hooks.emitUiEvent({ callId: 'call-B', voipCallUiEvent: 5 }); // VOIP_CALL_EVENT_MUTED for active call-B
  assert.equal(bridge.isMuted(), true, 'active call-B mute UI event must update mute state');
  await bridge.cleanup();
});

const hooks = globalThis.__voipTestHooks;
const tick = () => new Promise(resolve => setImmediate(resolve));

function pauseRegistration() {
  const started = Promise.withResolvers();
  const result = Promise.withResolvers();
  hooks.setReportIncoming(() => {
    started.resolve();
    return result.promise;
  });
  return { started: started.promise, ...result };
}

test('an in-app call takes ownership during avatar creation or registration, including late failure', async () => {
  for (const phase of ['avatar', 'success', 'failure']) {
    hooks.reset();
    const bridge = new NativeVoipCallBridge();
    const gate = pauseRegistration();
    const avatar = Promise.withResolvers();
    if (phase === 'avatar') hooks.setCreatePixelMap(() => avatar.promise);
    const ring = bridge.reportIncomingCall({}, 'A', 'Old');
    if (phase !== 'avatar') await gate.started;
    await bridge.reportCallStateChange('A', 'active');
    await bridge.reportAudioEvent('A', true, true);
    await bridge.activateVoiceCallSession({}, 'New', 'active', false, 'B');
    const session = createdSessions.at(-1);
    if (phase === 'avatar') avatar.resolve(makeMockPixelMap(1));
    if (phase === 'failure') gate.reject(new Error('busy'));
    else gate.resolve(0);
    const result = await ring;
    assert.equal(result.systemCallUiShown, false, phase);
    assert.equal(result.avSessionActive, false, phase);
    assert.equal(bridge.activeSessionCallId(), 'B', phase);
    assert.equal(session.name, 'New');
    assert.equal(session.destroyed, false);
    assert.deepEqual(session.states, [{ state: 2, muted: false }]);
    assert.deepEqual(voipStateChanges, phase === 'success' ? [{ callId: 'A', state: 5 }] : []);
    assert.deepEqual(audioChanges, []);
    await bridge.cleanup();
  }
});

test('late registration replays the latest answer and audio only to the registered owner', async () => {
  for (const reason of [0, 1]) {
    hooks.reset();
    const bridge = new NativeVoipCallBridge();
    const gate = pauseRegistration();
    const ring = bridge.reportIncomingCall({}, 'A', 'Caller');
    await gate.started;
    await bridge.reportCallStateChange('A', 'active');
    await bridge.reportAudioEvent('A', false, true);
    await bridge.reportAudioEvent('A', true, false);
    assert.deepEqual([voipStateChanges, audioChanges], [[], []]);
    gate.resolve(reason);
    assert.equal((await ring).systemCallUiShown, reason === 0);
    assert.deepEqual(createdSessions[0].states, [{ state: 2, muted: true }]);
    assert.deepEqual(voipStateChanges, reason ? [] : [{ callId: 'A', state: 3 }]);
    assert.deepEqual(audioChanges, reason ? [] : [{ callId: 'A', event: 1 }, { callId: 'A', event: 4 }]);
    await bridge.cleanup();
  }
});

test('late session creation and metadata cannot regress an answered, held or muted call', async () => {
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  const create = Promise.withResolvers();
  const metadata = Promise.withResolvers();
  const started = Promise.withResolvers();
  hooks.setCreateAvSession(() => create.promise);
  const session = makeMockSession(1);
  session.setCallMetadata = async ({ name }) => {
    if (name === 'First') {
      started.resolve();
      await metadata.promise;
    }
    session.name = name;
  };
  const first = bridge.activateVoiceCallSession({}, 'First', 'incoming', false, 'A');
  await bridge.reportCallStateChange('A', 'active');
  create.resolve(session);
  await started.promise;
  const second = bridge.activateVoiceCallSession({}, 'Second', 'active', false, 'A');
  const hold = bridge.reportCallStateChange('A', 'holding');
  const mute = bridge.reportAudioEvent('A', true);
  await tick();
  metadata.resolve();
  await Promise.all([first, second, hold, mute]);
  assert.equal(session.name, 'Second');
  assert.deepEqual(session.states.at(-1), { state: 3, muted: true });
  assert.ok(session.states.every(st => st.state !== 1));
  await bridge.cleanup();
});

test('blocked system and AV writes settle in order, suppressing obsolete speaker events', async t => {
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  await bridge.reportIncomingCall({}, 'A', 'Caller');
  const session = createdSessions[0];
  async function race(target, method, blocked, first, second) {
    const gate = Promise.withResolvers();
    const started = Promise.withResolvers();
    const original = target[method].bind(target);
    const mock = t.mock.method(target, method, async (...args) => {
      if (blocked(...args)) {
        started.resolve();
        await gate.promise;
      }
      return original(...args);
    });
    const a = first();
    await started.promise;
    const b = second();
    await tick();
    gate.resolve();
    await Promise.all([a, b]);
    mock.mock.restore();
  }
  const resume = () => bridge.reportCallStateChange('A', 'active');
  const hold = () => bridge.reportCallStateChange('A', 'holding');
  await race(hooks, 'reportCallStateChange', (_, state) => state === 3, resume, hold);
  assert.deepEqual(voipStateChanges.map(c => c.state), [3, 4]);
  assert.deepEqual(session.states.at(-1), { state: 3, muted: false });
  await race(hooks, 'reportCallAudioEventChange', (_, event) => event === 1,
    () => bridge.reportAudioEvent('A', true, true), () => bridge.reportAudioEvent('A', false, false));
  assert.deepEqual(audioChanges.map(c => c.event), [1, 2, 4]);
  await race(session, 'setAVCallState', st => st.state === 2, resume, hold);
  assert.deepEqual(session.states.at(-1), { state: 3, muted: false });
  await bridge.cleanup();
});

test('the wired voice end hook cannot retire an urgent call awaiting registration', async () => {
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  const source = readFileSync(new URL('../entry/src/main/ets/pages/IndexRouteHelpers.ets', import.meta.url), 'utf8');
  const start = source.indexOf('export function bindIndexDeviceAndUrgentCalls(');
  const body = stripTypeScriptTypes(source.slice(start + 7, source.indexOf('\n}', start) + 2));
  let voice;
  const bind = new Function('nativeVoipCall', 'deviceFeatures', 'urgentCallCenter',
    body + '\nreturn bindIndexDeviceAndUrgentCalls')(bridge, {
    setVoiceCallSessionHooks(value) { voice = value; }
  }, { bind() {} });
  bind({ getHostContext() {} }, { setCallEvents() {} });
  voice.onStart({}, 'Voice', false);
  await tick();
  const gate = pauseRegistration();
  const ring = bridge.reportIncomingCall({}, 'urgent', 'Urgent');
  await gate.started;
  voice.onEnd();
  assert.equal(bridge.activeSessionCallId(), 'urgent');
  gate.resolve(0);
  assert.equal((await ring).avSessionActive, true);
  voice.onEnd();
  await tick();
  assert.equal(createdSessions.at(-1).destroyed, false);
  await bridge.cleanup();
  voice.onStart({}, 'Voice', false);
  await tick();
  voice.onEnd();
  await tick();
  assert.equal(bridge.activeSessionCallId(), '');
  assert.equal(createdSessions.at(-1).destroyed, true);
});

test('retired session and stale UI callbacks cannot answer, reject, mute or end a replacement', async () => {
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  const events = [];
  bridge.setCallbacks({
    onAnswer: id => events.push(['answer', id]),
    onReject: id => events.push(['reject', id]),
    onHangUp: id => events.push(['hangUp', id]),
    onMuteChanged: (id, muted) => events.push(['mute', id, muted]),
    onSpeakerChanged: id => events.push(['speaker', id])
  });
  await bridge.reportIncomingCall({}, 'A', 'First');
  const stale = createdSessions.at(-1).handlers;
  const retiredListener = uiEventListener;
  await bridge.reportIncomingCall({}, 'B', 'Second');
  assert.equal(createdSessions[0].destroyed, true);
  stale.answer();
  stale.hangUp();
  stale.toggleCallMute();
  for (let event = 1; event <= 8; event++) {
    hooks.emitUiEvent({ callId: 'A', voipCallUiEvent: event });
    retiredListener({ callId: 'B', voipCallUiEvent: event });
  }
  assert.deepEqual(events, []);
  assert.equal(bridge.isMuted(), false);
  const live = createdSessions.at(-1).handlers;
  live.answer();
  live.toggleCallMute();
  hooks.emitUiEvent({ callId: 'B', voipCallUiEvent: 6 });
  live.hangUp();
  assert.deepEqual(events, [['answer', 'B'], ['mute', 'B', true], ['mute', 'B', false], ['hangUp', 'B']]);
  await bridge.cleanup();
  live.toggleCallMute();
  await bridge.reportAudioEvent('B', true, true);
  await bridge.reportCallStateChange('B', 'active');
  assert.equal(bridge.currentAvState, 'disconnected');
  assert.equal(bridge.isMuted(), false);
});

test('overlapping incoming calls share one pending avatar and release it on cleanup', async () => {
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  const gate = Promise.withResolvers();
  hooks.setCreatePixelMap(async () => {
    const pm = makeMockPixelMap(createdPixelMaps.length);
    await gate.promise;
    return pm;
  });
  const first = bridge.reportIncomingCall({}, 'A', 'First');
  await tick();
  const second = bridge.reportIncomingCall({}, 'B', 'Second');
  await tick();
  gate.resolve();
  const [a, b] = await Promise.all([first, second]);
  assert.equal(a.systemCallUiShown, false);
  assert.equal(b.systemCallUiShown, true);
  assert.equal(createdPixelMaps.length, 1);
  await bridge.cleanup();
  assert.equal(createdPixelMaps[0].released, true);
});

test('disconnect invalidates the speaker continuation and late cleanup cannot clear the next call', async t => {
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  await bridge.reportIncomingCall({}, 'A', 'Caller');
  const gate = Promise.withResolvers();
  const started = Promise.withResolvers();
  t.mock.method(hooks, 'reportCallAudioEventChange', async (callId, event) => {
    audioChanges.push({ callId, event });
    started.resolve();
    await gate.promise;
  });
  const mute = bridge.reportAudioEvent('A', true, true);
  await started.promise;
  const cleanup = bridge.cleanup();
  await bridge.activateVoiceCallSession({}, 'New', 'active', true, 'B');
  gate.resolve();
  await Promise.all([mute, cleanup]);
  assert.deepEqual(audioChanges, [{ callId: 'A', event: 1 }]);
  assert.equal(bridge.activeSessionCallId(), 'B');
  assert.deepEqual(createdSessions.at(-1).states, [{ state: 2, muted: true }]);
  await bridge.cleanup();
});

test('seeded interleavings converge to the last live state and mute intent', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    hooks.reset();
    let value = seed;
    const random = () => (value = (Math.imul(value, 1664525) + 1013904223) >>> 0);
    const bridge = new NativeVoipCallBridge();
    const gate = pauseRegistration();
    const ops = [bridge.reportIncomingCall({}, 'A', 'Caller')];
    await gate.started;
    let id = 'A', state = 1, muted = false;
    const registerAt = random() % 16;
    const switchAt = random() % 32;
    for (let i = 0; i < 16; i++) {
      if (i === registerAt) gate.resolve(0);
      if (i === switchAt) {
        id = 'B';
        state = 2;
        muted = false;
        ops.push(bridge.activateVoiceCallSession({}, 'New', 'active', false, id));
      }
      const action = random() % 5;
      if (action < 2) {
        state = action + 2;
        ops.push(bridge.reportCallStateChange(id, action ? 'holding' : 'active'));
      } else if (action === 2) {
        muted = !muted;
        ops.push(bridge.reportAudioEvent(id, muted));
      } else if (action === 3) {
        ops.push(bridge.reportCallStateChange('old', 'disconnected'));
      } else {
        await tick();
      }
    }
    await Promise.all(ops);
    assert.equal(bridge.activeSessionCallId(), id, 'seed ' + seed);
    assert.deepEqual(createdSessions.at(-1).states.at(-1), { state, muted }, 'seed ' + seed);
    await bridge.cleanup();
    assert.ok(createdSessions.every(s => s.destroyed), 'seed ' + seed);
  }
});

test('answer and mute during AV creation reach the first AV write without an incoming snapshot', async () => {
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  const gate = Promise.withResolvers();
  hooks.setCreateAvSession(() => gate.promise);
  const start = bridge.activateVoiceCallSession({}, 'Incoming', 'incoming', false, 'A');
  await bridge.reportCallStateChange('A', 'answered');
  await bridge.reportAudioEvent('A', true);
  const session = makeMockSession(1);
  gate.resolve(session);
  assert.equal(await start, true);
  assert.deepEqual(session.states, [{ state: 2, muted: true }]);
  await bridge.cleanup();
});

test('UI or AV mute supersedes a blocked audio write without sending the old speaker event', async t => {
  for (const source of ['UI', 'AV']) {
    hooks.reset();
    const bridge = new NativeVoipCallBridge();
    await bridge.reportIncomingCall({}, 'A', 'Caller');
    const gate = Promise.withResolvers();
    const started = Promise.withResolvers();
    const mock = t.mock.method(hooks, 'reportCallAudioEventChange', async (callId, event) => {
      audioChanges.push({ callId, event });
      started.resolve();
      await gate.promise;
    });
    const pending = bridge.reportAudioEvent('A', false, true);
    await started.promise;
    if (source === 'UI') hooks.emitUiEvent({ callId: 'A', voipCallUiEvent: 5 });
    else createdSessions[0].handlers.toggleCallMute();
    gate.resolve();
    await pending;
    await tick();
    assert.equal(bridge.isMuted(), true);
    assert.equal(createdSessions[0].states.at(-1).muted, true);
    assert.ok(audioChanges.every(c => c.event !== 3));
    mock.mock.restore();
    await bridge.cleanup();
  }
});

test('a rejected registration detaches its UI listener but leaves the in-app fallback usable', async () => {
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  const gate = pauseRegistration();
  const ring = bridge.reportIncomingCall({}, 'A', 'Caller');
  await gate.started;
  const stale = uiEventListener;
  gate.reject(new Error('registration failed'));
  assert.equal((await ring).avSessionActive, true);
  stale({ callId: 'A', voipCallUiEvent: 5 });
  assert.equal(bridge.isMuted(), false);
  assert.equal(uiEventListener, null);
  await bridge.reportCallStateChange('A', 'active');
  assert.deepEqual(createdSessions[0].states.at(-1), { state: 2, muted: false });
  assert.deepEqual(voipStateChanges, []);
  await bridge.cleanup();
});

test('same-call metadata refresh does not cancel queued answer and mute reports', async () => {
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  await bridge.reportIncomingCall({}, 'A', 'First');
  await Promise.all([
    bridge.reportCallStateChange('A', 'active'),
    bridge.reportAudioEvent('A', true),
    bridge.activateVoiceCallSession({}, 'Second', 'active', true, 'A')
  ]);
  assert.deepEqual(voipStateChanges, [{ callId: 'A', state: 3 }]);
  assert.deepEqual(audioChanges, [{ callId: 'A', event: 1 }]);
  assert.equal(createdSessions[0].name, 'Second');
  await bridge.cleanup();
});

async function blockRetirement(t, audio = false) {
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  await bridge.reportIncomingCall({}, 'A', 'First');
  const writing = Promise.withResolvers();
  const releaseWrite = Promise.withResolvers();
  const disconnecting = Promise.withResolvers();
  const releaseDisconnect = Promise.withResolvers();
  const registrations = [];
  hooks.setReportIncoming(async attr => {
    registrations.push(attr.userName);
    return 0;
  });
  const blockWrite = () => {
    writing.resolve();
    return releaseWrite.promise;
  };
  if (audio) t.mock.method(hooks, 'reportCallAudioEventChange', blockWrite);
  t.mock.method(hooks, 'reportCallStateChange', (callId, state) => {
    if (state !== 5) return blockWrite();
    voipStateChanges.push({ callId, state });
    disconnecting.resolve();
    return releaseDisconnect.promise;
  });
  const write = audio ? bridge.reportAudioEvent('A', true) : bridge.reportCallStateChange('A', 'active');
  await writing.promise;
  const ended = bridge.reportCallStateChange('A', 'disconnected');
  async function finish() {
    await tick();
    assert.deepEqual(registrations, [], 'registration overtook the old write');
    releaseWrite.resolve();
    await disconnecting.promise;
    await tick();
    assert.deepEqual(registrations, [], 'registration overtook the disconnect acknowledgement');
    assert.equal(uiEventListener, null, 'old UI events must not reach the waiting owner');
    releaseDisconnect.resolve();
    await write;
    assert.equal(await ended, true);
    assert.deepEqual(voipStateChanges, [{ callId: 'A', state: 5 }]);
  }
  return { bridge, registrations, finish };
}

for (const id of ['A', 'B']) {
  test(`incoming ${id} waits for the blocked write and disconnect of A`, async t => {
    const { bridge, registrations, finish } = await blockRetirement(t, id === 'A');
    const next = bridge.reportIncomingCall({}, id, 'Second');
    await finish();
    assert.equal((await next).systemCallUiShown, true);
    assert.deepEqual(registrations, ['Second']);
    assert.equal(bridge.activeSessionCallId(), id);
    assert.equal(bridge.isMuted(), false);
    await bridge.cleanup();
    assert.deepEqual(voipStateChanges, [{ callId: 'A', state: 5 }, { callId: id, state: 5 }]);
  });
}

test('repeated disconnects cancel a waiting ring without losing the first retirement', async t => {
  const { bridge, registrations, finish } = await blockRetirement(t);
  const pending = bridge.reportIncomingCall({}, 'B', 'Cancelled');
  await tick();
  await bridge.reportCallStateChange('B', 'disconnected');
  assert.equal(await bridge.reportCallStateChange('B', 'disconnected'), false);
  const next = bridge.reportIncomingCall({}, 'A', 'Last');
  await finish();
  assert.equal((await pending).superseded, true);
  assert.equal((await next).systemCallUiShown, true);
  assert.deepEqual(registrations, ['Last']);
  await bridge.cleanup();
});

test('only the latest same-ID waiter registers and activates an AVSession', async t => {
  const { bridge, registrations, finish } = await blockRetirement(t);
  const stale = bridge.reportIncomingCall({}, 'A', 'Stale');
  await tick();
  const latest = bridge.reportIncomingCall({}, 'A', 'Latest');
  await finish();
  assert.equal((await stale).superseded, true);
  assert.equal((await latest).avSessionActive, true);
  assert.deepEqual(registrations, ['Latest']);
  assert.deepEqual(createdSessions.map(s => s.name), ['First', 'Latest']);
  await bridge.cleanup();
});

test('a cancelled registration that succeeds late fences reuse until its disconnect settles', async t => {
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  const gate = pauseRegistration();
  const first = bridge.reportIncomingCall({}, 'A', 'Cancelled');
  await gate.started;
  await bridge.reportCallStateChange('A', 'disconnected');
  const started = Promise.withResolvers();
  const release = Promise.withResolvers();
  t.mock.method(hooks, 'reportCallStateChange', (id, state) => {
    started.resolve({ id, state });
    return release.promise;
  });
  gate.resolve(0);
  assert.deepEqual(await started.promise, { id: 'A', state: 5 });
  const register = t.mock.fn(async () => 0);
  hooks.setReportIncoming(register);
  const next = bridge.reportIncomingCall({}, 'A', 'Next');
  await tick();
  assert.equal(register.mock.callCount(), 0);
  release.resolve();
  assert.equal((await first).superseded, true);
  assert.equal((await next).systemCallUiShown, true);
  assert.equal(register.mock.callCount(), 1);
  await bridge.cleanup();
});
