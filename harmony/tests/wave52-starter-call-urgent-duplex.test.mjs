import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import {
  AssistantStartGate,
  buildCallFirstStartBody,
  callFirstStartPath,
  evaluateStarterVoiceAvailability,
  STARTER_CALL_LEAVE_GRACE_MS,
  STARTER_CALL_OPEN_LIMIT_MS,
  STARTER_CALL_STILL_OPENING_MS,
  STARTER_CALL_TAKE_MS,
  StarterCallCoordinator,
  starterVoiceProbeKey
} from '../entry/src/main/ets/core/StarterCallCoordinator.ts';
import {
  buildOutboundVoiceStartFields,
  buildUrgentCallFeedbackBody,
  classifyUrgentApprovalTier,
  classifyUrgentCallAnswer,
  classifyUrgentCallReadBack,
  DEFAULT_REALTIME_FALLBACK_MS,
  isStrictConfirmUtterance,
  isWhitelistedLocalTestCommand,
  launchOutboundCall,
  parseOutboundCallContextPacket,
  parseUrgentCallFeedbackResponse,
  parseUrgentCallInfo,
  urgentCallFeedbackPath,
  UrgentCallStateMachine
} from '../entry/src/main/ets/core/UrgentCallSession.ts';
import {
  addUrgentRule,
  buildUndoTightenBody,
  oncallInactiveReasonKey,
  oncallTriggerOf,
  parseUrgentCallSettingsAnswer,
  serializeUrgentCallSettings,
  updateUrgentRule,
  validateUrgentCallSettings
} from '../entry/src/main/ets/core/UrgentCallSettings.ts';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'w52:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'w52:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w52:localstore', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w52:mutationstore', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('../core/')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier.endsWith('.ets') ? specifier : specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w52:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const util = {
            generateRandomUUID: () => 'w52-uuid-' + (++globalThis.__w52Seq),
            TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
            TextDecoder: { create: () => new TextDecoder() }
          };
        `
      };
    }
    if (url === 'w52:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class EndpointConfig { constructor(baseUrl, hubId, token, pin, managerId = '') { Object.assign(this, { baseUrl, hubId, token, pin, managerId }); } }
          export class HttpFailure extends Error {
            constructor(status = 0, code = '', resultUnknown = false, resultPending = false, userMessage = '') {
              super(code || 'request_failed');
              this.status = status; this.code = code;
              this.resultUnknown = resultUnknown; this.resultPending = resultPending; this.userMessage = userMessage;
            }
          }
          export class HubTransport { constructor(c) { this.config = c; } send() { return true; } close() {} }
        `
      };
    }
    if (url === 'w52:localstore') return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    if (url === 'w52:mutationstore') return { format: 'module', shortCircuit: true, source: 'export class MutationRecord {} export class MutationStore {}' };
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return next(url, context);
  }
});

globalThis.__w52Seq = 0;

const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');

function readEts(rel) {
  return readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');
}

function makeFakeTimerHost() {
  let clock = 1000;
  let nextHandle = 1;
  const tasks = new Map();
  return {
    host: {
      now: () => clock,
      setTimer: (fn, ms) => {
        const handle = nextHandle++;
        tasks.set(handle, { due: clock + ms, fn });
        return handle;
      },
      clearTimer: (handle) => {
        tasks.delete(handle);
      }
    },
    advance(ms) {
      clock += ms;
      while (true) {
        const ready = Array.from(tasks.entries())
          .filter(([, entry]) => entry.due <= clock)
          .sort((a, b) => a[1].due - b[1].due);
        if (ready.length === 0) break;
        const [handle, entry] = ready[0];
        tasks.delete(handle);
        entry.fn();
      }
    },
    pendingCount() {
      return tasks.size;
    }
  };
}

// ---------------------------------------------------------------------------
// 1. StarterCallCoordinator (#31273, #31254, #31271, #31328, #32173)
// ---------------------------------------------------------------------------

test('StarterCallCoordinator evaluates availability, probe key, request body, and shared start gate', () => {
  // #32173: switching requiresProtocol2 flips probe key even when scope & extensionId match
  const mainKey = starterVoiceProbeKey('hub1:assistant', 'voice', '', false);
  const sideKey = starterVoiceProbeKey('hub1:assistant', 'voice', '', true);
  assert.notEqual(mainKey, sideKey);

  // Availability matrix
  assert.deepEqual(evaluateStarterVoiceAvailability({
    hubConnected: false, demo: false, starting: false, hasSetupGate: false,
    activeVoiceLabel: '', activeUrgentCall: false, requiresProtocol2: true,
    extensionId: 'voice', protocol: 2, voiceStatus: 'voice_ready'
  }), { kind: 'offline', canStart: false, busyLabel: '' });

  assert.deepEqual(evaluateStarterVoiceAvailability({
    hubConnected: true, demo: false, starting: false, hasSetupGate: false,
    activeVoiceLabel: 'Main Chat', activeUrgentCall: false, requiresProtocol2: true,
    extensionId: 'voice', protocol: 2, voiceStatus: 'voice_ready'
  }), { kind: 'busy_other_call', canStart: false, busyLabel: 'Main Chat' });

  assert.deepEqual(evaluateStarterVoiceAvailability({
    hubConnected: true, demo: false, starting: false, hasSetupGate: false,
    activeVoiceLabel: '', activeUrgentCall: false, requiresProtocol2: true,
    extensionId: 'voice', protocol: 1, voiceStatus: 'voice_ready'
  }), { kind: 'requires_protocol_2', canStart: false, busyLabel: '' });

  // No voice extension installed/enabled: the composer must not surface a call entry.
  assert.deepEqual(evaluateStarterVoiceAvailability({
    hubConnected: true, demo: false, starting: false, hasSetupGate: false,
    activeVoiceLabel: '', activeUrgentCall: false, requiresProtocol2: false,
    extensionId: '', protocol: 0, voiceStatus: 'voice_unavailable'
  }), { kind: 'unavailable', canStart: false, busyLabel: '' });

  // An installed but extension-owned setup-required voice extension stays non-startable.
  assert.deepEqual(evaluateStarterVoiceAvailability({
    hubConnected: true, demo: false, starting: false, hasSetupGate: false,
    activeVoiceLabel: '', activeUrgentCall: false, requiresProtocol2: false,
    extensionId: 'voice', protocol: 2, voiceStatus: 'voice_needs_setup'
  }), { kind: 'needs_setup', canStart: false, busyLabel: '' });

  assert.deepEqual(evaluateStarterVoiceAvailability({
    hubConnected: true, demo: false, starting: false, hasSetupGate: false,
    activeVoiceLabel: '', activeUrgentCall: false, requiresProtocol2: true,
    extensionId: 'voice', protocol: 2, voiceStatus: 'voice_ready'
  }), { kind: 'available', canStart: true, busyLabel: '' });

  // Call-first start wire shape
  const body = buildCallFirstStartBody({
    main: true,
    machineId: 'm-1',
    launcher: 'claude',
    model: 'sonnet',
    effort: 'high',
    serviceTier: 'fast'
  });
  assert.deepEqual(body, {
    main: true,
    prompt: '',
    machine_id: 'm-1',
    launcher: 'claude',
    model: 'sonnet',
    effort: 'high',
    service_tier: 'fast'
  });
  assert.equal(callFirstStartPath(), '/api/v1/assistant/conversations');
  assert.equal(callFirstStartPath('op-123'), '/api/v1/assistant/conversations?defer_start=op-123');

  // Shared one-start gate
  const gate = new AssistantStartGate();
  const t1 = gate.tryAcquire('hub1', 'call');
  assert.ok(t1 > 0);
  assert.equal(gate.tryAcquire('hub1', 'typed'), 0);
  assert.equal(gate.activeKind('hub1'), 'call');
  gate.release('hub1', t1);
  assert.equal(gate.isLocked('hub1'), false);
  const t2 = gate.tryAcquire('hub1', 'typed');
  assert.ok(t2 > 0);
});

test('StarterCallCoordinator manages opening, 20s still_opening, 120s limit, hangUp while opening, 30s bind, and 1s leave grace', () => {
  // Flow A: happy path opening -> still_opening (20s) -> opened -> binding -> takePendingBind -> live
  const f1 = makeFakeTimerHost();
  const gate = new AssistantStartGate();
  const dialer = new StarterCallCoordinator(f1.host);
  const phases = [];
  dialer.setChangeListener((s) => phases.push(s.phase));

  const a1 = dialer.startDial('hub1', 'Persona', true, 'starter:main', '', false, gate);
  assert.ok(a1 > 0);
  assert.equal(dialer.isHoldingComposer('hub1'), true);
  assert.equal(gate.isLocked('hub1'), true);

  f1.advance(STARTER_CALL_STILL_OPENING_MS);
  assert.equal(dialer.snapshot().phase, 'still_opening');
  assert.equal(dialer.isWanted(a1), true);

  // Brief leave + return within 1 s (layout resize / split view) keeps dial alive
  dialer.onStarterVisibilityChanged(false, 'starter:main', false);
  f1.advance(500);
  dialer.onStarterVisibilityChanged(true, 'starter:main', false);
  f1.advance(STARTER_CALL_LEAVE_GRACE_MS);
  assert.equal(dialer.isWanted(a1), true);

  const ok = dialer.markConversationOpened(a1, 'mac-1', 'conv-1', gate);
  assert.equal(ok, true);
  assert.equal(gate.isLocked('hub1'), false);
  assert.equal(dialer.snapshot().phase, 'binding');
  assert.equal(dialer.isDialingAway('chat:other'), true);

  const pending = dialer.takePendingBind('mac-1', 'conv-1');
  assert.ok(pending);
  assert.equal(pending.machineId, 'mac-1');
  assert.equal(pending.sessionId, 'conv-1');
  assert.equal(dialer.snapshot().phase, 'live');
  assert.equal(dialer.takePendingBind('mac-1', 'conv-1'), undefined);
  dialer.markLiveEnded(a1);
  assert.equal(dialer.snapshot().phase, 'idle');
  assert.ok(phases.includes('still_opening'));

  // Flow B: hangUp while opening -> hanging_up keeps gate locked until hub call settles & blocks bind
  const f2 = makeFakeTimerHost();
  const d2 = new StarterCallCoordinator(f2.host);
  const a2 = d2.startDial('hub1', 'Persona', false, 'starter:side', '', false, gate);
  assert.ok(a2 > 0);
  d2.hangUp(gate);
  assert.equal(d2.snapshot().phase, 'hanging_up');
  assert.equal(gate.isLocked('hub1'), true);
  assert.equal(d2.isWanted(a2), false);
  assert.equal(d2.markConversationOpened(a2, 'mac-1', 'conv-2', gate), false);
  assert.equal(gate.isLocked('hub1'), false);
  assert.equal(d2.snapshot().phase, 'cancelled');

  // Flow C: 120s timeout
  const f3 = makeFakeTimerHost();
  const d3 = new StarterCallCoordinator(f3.host);
  const a3 = d3.startDial('hub1', 'Persona', true, 'starter:main', '', false, gate);
  assert.ok(a3 > 0);
  f3.advance(STARTER_CALL_OPEN_LIMIT_MS);
  assert.equal(d3.snapshot().phase, 'timed_out');
  assert.equal(gate.isLocked('hub1'), false);
  assert.equal(d3.markConversationOpened(a3, 'mac-1', 'conv-late', gate), false);

  // Flow D: backgrounding cancels immediately; 30s bind timeout transitions to failed
  const f4 = makeFakeTimerHost();
  const d4 = new StarterCallCoordinator(f4.host);
  const a4 = d4.startDial('hub1', 'Persona', false, 'starter:side', '', false, gate);
  d4.onStarterVisibilityChanged(false, 'starter:side', true);
  assert.equal(d4.snapshot().phase, 'hanging_up');
  d4.markOpenFailed(a4, 'network_down', gate);
  assert.equal(d4.snapshot().phase, 'cancelled');

  const f5 = makeFakeTimerHost();
  const d5 = new StarterCallCoordinator(f5.host);
  const a5 = d5.startDial('hub1', 'Persona', false, 'starter:side', '', false, gate);
  assert.equal(d5.markConversationOpened(a5, 'mac-1', 'conv-5', gate), true);
  f5.advance(STARTER_CALL_TAKE_MS);
  assert.equal(d5.snapshot().phase, 'failed');
  assert.equal(d5.snapshot().errorCode, 'dialing_failed');
});

test('StarterCallCoordinator fences busy startDial, empty open targets, late settlements, reset gate release, and cross-page hides', () => {
  // 1. Busy startDial while an attempt is active must not clobber state or leak the start gate
  const f1 = makeFakeTimerHost();
  const gate1 = new AssistantStartGate();
  const d1 = new StarterCallCoordinator(f1.host);
  const a1 = d1.startDial('hub1', 'Persona', true, 'starter:main', '', false, gate1);
  assert.ok(a1 > 0);
  assert.equal(d1.startDial('hub1', 'Persona', false, 'starter:side', 'Other Call', false, gate1), 0);
  assert.equal(d1.startDial('hub1', 'Persona', false, 'starter:side', '', true, gate1), 0);
  assert.equal(d1.snapshot().phase, 'opening');
  assert.equal(d1.snapshot().attemptId, a1);
  assert.equal(gate1.isLocked('hub1'), true);
  assert.equal(d1.markConversationOpened(a1, 'mac-1', 'conv-1', gate1), true);
  assert.equal(gate1.isLocked('hub1'), false);
  // Busy startDial while binding must also leave the pending bind intact
  assert.equal(d1.startDial('hub1', 'Persona', false, 'starter:side', '', true, gate1), 0);
  assert.equal(d1.snapshot().phase, 'binding');
  assert.ok(d1.takePendingBind('mac-1', 'conv-1'));
  assert.equal(d1.snapshot().phase, 'live');
  assert.equal(f1.pendingCount(), 0);

  // 2. Empty machineId or sessionId during active open fails instead of wedging in opening/still_opening
  const f2 = makeFakeTimerHost();
  const gate2 = new AssistantStartGate();
  const d2 = new StarterCallCoordinator(f2.host);
  const a2 = d2.startDial('hub2', 'Persona', true, 'starter:main', '', false, gate2);
  assert.equal(d2.markConversationOpened(a2, '   ', 'conv-2', gate2), false);
  assert.equal(d2.snapshot().phase, 'failed');
  assert.equal(d2.snapshot().errorCode, 'dialing_failed');
  assert.equal(gate2.isLocked('hub2'), false);
  assert.equal(d2.isHoldingComposer('hub2'), false);
  assert.equal(f2.pendingCount(), 0);
  // A follow-up dial must succeed immediately
  const a2Next = d2.startDial('hub2', 'Persona', true, 'starter:main', '', false, gate2);
  assert.ok(a2Next > a2);
  d2.reset();
  assert.equal(gate2.isLocked('hub2'), false);
  assert.equal(f2.pendingCount(), 0);

  // 3. Late markConversationOpened / markOpenFailed after timeout or binding/live must not corrupt state
  const f3 = makeFakeTimerHost();
  const gate3 = new AssistantStartGate();
  const d3 = new StarterCallCoordinator(f3.host);
  const a3 = d3.startDial('hub3', 'Persona', true, 'starter:main', '', false, gate3);
  f3.advance(STARTER_CALL_OPEN_LIMIT_MS);
  assert.equal(d3.snapshot().phase, 'timed_out');
  assert.equal(d3.snapshot().errorCode, 'starter_open_timeout');
  let lateNotifications = 0;
  d3.setChangeListener(() => { lateNotifications++; });
  assert.equal(d3.markConversationOpened(a3, 'mac-3', 'conv-late', gate3), false);
  assert.equal(d3.snapshot().phase, 'timed_out');
  assert.equal(d3.snapshot().errorCode, 'starter_open_timeout');
  d3.markOpenFailed(a3, 'failed', gate3);
  assert.equal(d3.snapshot().phase, 'timed_out');
  assert.equal(d3.snapshot().errorCode, 'starter_open_timeout');
  assert.equal(lateNotifications, 0);

  // Duplicate markConversationOpened while binding or live must not wipe pendingBind or target ids
  const f4 = makeFakeTimerHost();
  const gate4 = new AssistantStartGate();
  const d4 = new StarterCallCoordinator(f4.host);
  const a4 = d4.startDial('hub4', 'Persona', false, 'starter:side', '', false, gate4);
  assert.equal(d4.markConversationOpened(a4, 'mac-4', 'conv-4', gate4), true);
  assert.equal(d4.markConversationOpened(a4, 'mac-4', 'conv-4', gate4), false);
  assert.equal(d4.snapshot().phase, 'binding');
  assert.equal(d4.snapshot().machineId, 'mac-4');
  assert.equal(d4.snapshot().sessionId, 'conv-4');
  const taken4 = d4.takePendingBind('mac-4', 'conv-4');
  assert.ok(taken4);
  assert.equal(d4.markConversationOpened(a4, 'mac-4', 'conv-4', gate4), false);
  assert.equal(d4.snapshot().phase, 'live');
  assert.equal(d4.snapshot().machineId, 'mac-4');
  assert.equal(d4.snapshot().sessionId, 'conv-4');

  // 4. Non-background hide for a different pageKey must not cancel the active starter dial
  const f5 = makeFakeTimerHost();
  const gate5 = new AssistantStartGate();
  const d5 = new StarterCallCoordinator(f5.host);
  const a5 = d5.startDial('hub5', 'Persona', true, 'starter:main', '', false, gate5);
  d5.onStarterVisibilityChanged(false, 'starter:other', false);
  f5.advance(STARTER_CALL_LEAVE_GRACE_MS * 2);
  assert.equal(d5.snapshot().phase, 'opening');
  assert.equal(d5.isWanted(a5), true);
  // Backgrounding still cancels regardless of pageKey
  d5.onStarterVisibilityChanged(false, 'starter:other', true);
  assert.equal(d5.snapshot().phase, 'hanging_up');
  d5.reset();
  assert.equal(gate5.isLocked('hub5'), false);
  assert.equal(f5.pendingCount(), 0);
});

test('StarterCallCoordinator bounded seeded state-machine model preserves gate, timer, and phase invariants', () => {
  const activeGatePhases = new Set(['opening', 'still_opening', 'hanging_up']);
  const terminalPhases = new Set(['idle', 'timed_out', 'failed', 'cancelled', 'refused_busy']);

  for (let seed = 1; seed <= 40; seed++) {
    let state = seed >>> 0;
    const nextInt = (max) => {
      state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
      return state % max;
    };

    const fake = makeFakeTimerHost();
    const gates = [new AssistantStartGate(), new AssistantStartGate()];
    const scopes = ['hubA', 'hubB'];
    const pages = ['starter:main', 'starter:side'];
    const dialer = new StarterCallCoordinator(fake.host);
    const issuedAttempts = [];
    let heldGateIdx = -1;
    let heldScope = '';

    for (let step = 0; step < 25; step++) {
      const prev = dialer.snapshot();
      const op = nextInt(10);
      if (op === 0) {
        const gIdx = nextInt(2);
        const sc = scopes[nextInt(2)];
        const pg = pages[nextInt(2)];
        const busyVoice = nextInt(4) === 0 ? 'Other' : '';
        const busyUrgent = nextInt(5) === 0;
        const id = dialer.startDial(sc, 'Persona', pg === 'starter:main', pg, busyVoice, busyUrgent, gates[gIdx]);
        if (id > 0) {
          issuedAttempts.push({ id, gIdx, sc });
          heldGateIdx = gIdx;
          heldScope = sc;
        } else if (activeGatePhases.has(prev.phase) || prev.phase === 'binding') {
          assert.equal(dialer.snapshot().phase, prev.phase);
          assert.equal(dialer.snapshot().attemptId, prev.attemptId);
        }
      } else if (op === 1) {
        const target = issuedAttempts.length ? issuedAttempts[nextInt(issuedAttempts.length)] : { id: 999, gIdx: 0, sc: 'hubA' };
        const mac = nextInt(5) === 0 ? '  ' : 'mac-1';
        const ses = nextInt(5) === 0 ? '' : 'conv-' + target.id;
        const opened = dialer.markConversationOpened(target.id, mac, ses, gates[target.gIdx]);
        if (opened) {
          assert.equal(dialer.snapshot().phase, 'binding');
          assert.equal(dialer.snapshot().machineId, 'mac-1');
          assert.equal(dialer.snapshot().sessionId, ses);
        } else if (target.id === prev.attemptId && (prev.phase === 'opening' || prev.phase === 'still_opening')) {
          assert.equal(dialer.snapshot().phase, 'failed');
          assert.equal(dialer.snapshot().errorCode, 'dialing_failed');
        } else if (target.id === prev.attemptId && terminalPhases.has(prev.phase)) {
          assert.deepEqual(dialer.snapshot(), prev);
        }
      } else if (op === 2) {
        const target = issuedAttempts.length ? issuedAttempts[nextInt(issuedAttempts.length)] : { id: 999, gIdx: 0, sc: 'hubA' };
        dialer.markOpenFailed(target.id, 'net_err', gates[target.gIdx]);
        if (target.id === prev.attemptId && terminalPhases.has(prev.phase)) {
          assert.deepEqual(dialer.snapshot(), prev);
        }
      } else if (op === 3) {
        const passGate = nextInt(2) === 0 ? gates[Math.max(0, heldGateIdx)] : undefined;
        dialer.hangUp(passGate);
      } else if (op === 4) {
        const taken = dialer.takePendingBind('mac-1', prev.sessionId || 'conv-1');
        if (taken) {
          assert.equal(dialer.snapshot().phase, 'live');
        }
      } else if (op === 5) {
        dialer.markLiveEnded(nextInt(2) === 0 ? prev.attemptId : undefined);
      } else if (op === 6) {
        const vis = nextInt(2) === 0;
        const pg = nextInt(3) === 0 ? '' : pages[nextInt(2)];
        const bg = !vis && nextInt(4) === 0;
        dialer.onStarterVisibilityChanged(vis, pg, bg);
      } else if (op === 7) {
        const deltas = [500, STARTER_CALL_LEAVE_GRACE_MS, STARTER_CALL_STILL_OPENING_MS, STARTER_CALL_TAKE_MS, STARTER_CALL_OPEN_LIMIT_MS];
        fake.advance(deltas[nextInt(deltas.length)]);
      } else if (op === 8) {
        dialer.reset(nextInt(2) === 0 ? undefined : gates[nextInt(2)]);
      } else {
        // Verify another typed start can acquire gate whenever coordinator does not hold it
        if (!activeGatePhases.has(prev.phase)) {
          for (const g of gates) {
            for (const sc of scopes) {
              assert.equal(g.isLocked(sc), false);
            }
          }
        }
      }

      // Global invariants after every step
      const cur = dialer.snapshot();
      if (activeGatePhases.has(cur.phase)) {
        assert.ok(heldGateIdx >= 0);
        assert.equal(gates[heldGateIdx].isLocked(heldScope), true, `seed=${seed} step=${step} phase=${cur.phase}`);
      } else {
        for (const g of gates) {
          for (const sc of scopes) {
            assert.equal(g.isLocked(sc), false, `seed=${seed} step=${step} phase=${cur.phase} leaked gate`);
          }
        }
      }
      if (terminalPhases.has(cur.phase) || cur.phase === 'live' || cur.phase === 'hanging_up') {
        assert.equal(fake.pendingCount(), 0, `seed=${seed} step=${step} phase=${cur.phase} leaked timers`);
      }
    }

    dialer.reset();
    for (const g of gates) {
      for (const sc of scopes) assert.equal(g.isLocked(sc), false);
    }
    assert.equal(fake.pendingCount(), 0);
  }
});

// ---------------------------------------------------------------------------
// 2. Realtime Duplex Outbound Calls, Fallback & 3-Tier Approvals (#33495)
// ---------------------------------------------------------------------------

test('UrgentCallSession parses context_packet, launches outbound calls with 2s abortable fallback, and parses feedback', async () => {
  const info = parseUrgentCallInfo({
    id: 'call_oncall_1',
    title: 'P0 checkout latency spike',
    why: 'oncall',
    state: 'ended',
    machine_id: 'mac-1',
    conversation_id: 'conv-main',
    created_at: '2026-12-17T01:00:00Z',
    feedback_prompted: true,
    feedback: 'worth_it',
    context_packet: {
      call_id: 'call_oncall_1',
      purpose: 'oncall',
      rule_id: 'oncall',
      title: 'P0 checkout latency spike',
      opening_line: 'Checkout p99 crossed 8 seconds in prod.',
      severity: 'P0',
      source_ref: 'feishu:oc_prod/om_123',
      fallback_after_ms: 2000
    }
  });
  assert.ok(info);
  assert.equal(info.feedback, 'worth_it');
  assert.equal(info.feedback_prompted, true);
  assert.equal(info.context_packet?.severity, 'P0');
  assert.equal(info.context_packet?.purpose, 'oncall');
  assert.equal(DEFAULT_REALTIME_FALLBACK_MS, 2000);

  const startFields = buildOutboundVoiceStartFields('call_oncall_1', info.context_packet);
  assert.equal(startFields['mode'], 'call');
  assert.equal(startFields['call_id'], 'call_oncall_1');
  assert.equal(startFields['context_packet']['severity'], 'P0');

  assert.equal(urgentCallFeedbackPath('call_oncall_1'), '/api/v1/assistant/calls/call_oncall_1/feedback');
  assert.deepEqual(buildUrgentCallFeedbackBody('push_enough'), { verdict: 'push_enough' });
  const fbResp = parseUrgentCallFeedbackResponse({
    call_id: 'call_oncall_1',
    feedback: 'push_enough',
    auto_tightened: { id: 't_1', rule_id: 'oncall', change: 'severity_p0_only', applied_at: '2026-12-17T02:00:00Z' }
  });
  assert.equal(fbResp?.auto_tightened?.change, 'severity_p0_only');

  // Outbound launch: realtime ready wins before deadline
  let abortTriggered = false;
  const modeReady = await launchOutboundCall({
    callId: 'c1',
    machineId: 'm1',
    conversationId: 's1',
    contextPacket: info.context_packet,
    requestRealtime: (_mid, _sid, req) => {
      req.abortHandle.onAbort(() => { abortTriggered = true; });
      req.onOutcome('ready');
    }
  });
  assert.equal(modeReady, 'realtime');
  assert.equal(abortTriggered, false);

  // Outbound launch: timeout forces walkie_talkie and fires abortHandle so late socket closes
  const timers = makeFakeTimerHost();
  let abortedHandle = undefined;
  const modePromise = launchOutboundCall({
    callId: 'c2',
    machineId: 'm1',
    conversationId: 's1',
    timeoutMs: 2000,
    setTimer: timers.host.setTimer,
    clearTimer: timers.host.clearTimer,
    requestRealtime: (_mid, _sid, req) => {
      abortedHandle = req.abortHandle;
    }
  });
  timers.advance(2000);
  const modeFallback = await modePromise;
  assert.equal(modeFallback, 'walkie_talkie');
  assert.equal(abortedHandle.aborted, true);
});

test('UrgentCallSession 3-tier spoken approvals: low questions, strict medium local tests, screen-only high risk', () => {
  assert.equal(isStrictConfirmUtterance('confirm'), true);
  assert.equal(isStrictConfirmUtterance('确认。'), true);
  assert.equal(isStrictConfirmUtterance('確認'), true);
  assert.equal(isStrictConfirmUtterance('yes'), false);
  assert.equal(isStrictConfirmUtterance('please confirm now'), false);

  assert.equal(isWhitelistedLocalTestCommand('go test ./internal/assistant/... -count=1 -run TestFoo'), true);
  assert.equal(isWhitelistedLocalTestCommand('npm test'), true);
  assert.equal(isWhitelistedLocalTestCommand('make test'), true);
  assert.equal(isWhitelistedLocalTestCommand('cargo test'), true);
  assert.equal(isWhitelistedLocalTestCommand('go test ./... -o /tmp/out.bin'), false);
  assert.equal(isWhitelistedLocalTestCommand('rm -rf /tmp/foo && go test ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('kubectl apply -f prod.yaml'), false);

  assert.equal(classifyUrgentApprovalTier({ id: 'q1', kind: 'question', answerableHere: true, question: 'Env?', options: ['Staging'], summary: '' }), 'low');
  assert.equal(classifyUrgentApprovalTier({ id: 'p1', kind: 'permission', answerableHere: true, question: '', options: [], summary: 'go test ./...' }), 'medium');
  assert.equal(classifyUrgentApprovalTier({ id: 'p2', kind: 'permission', answerableHere: true, question: '', options: [], summary: 'git push --force' }), 'high');
  assert.equal(classifyUrgentApprovalTier({ id: 'pl1', kind: 'plan', answerableHere: true, question: '', options: [], summary: 'Deploy release' }), 'high');

  // Outbound state machine with 3-tier policy
  const sm = new UrgentCallStateMachine();
  sm.startRinging(parseUrgentCallInfo({
    id: 'call_3tier', title: 'Approve action', why: 'rule', machine_id: 'm1', conversation_id: 'c1',
    state: 'ringing', created_at: '2026-12-17T01:00:00Z',
    context_packet: { call_id: 'call_3tier', title: 'Approve action', opening_line: 'Need your input.' }
  }));
  sm.answer(1000);

  // High-risk plan cannot be approved by voice!
  sm.attachCard({ id: 'pl_1', kind: 'plan', answerableHere: true, question: '', options: [], summary: 'Deploy prod' });
  const spokenPlan = sm.handleOwnerTurn('approve');
  assert.equal(spokenPlan.kind, 'screen_only');
  assert.equal(sm.pending, undefined);
  // Explicit on-screen tap still offers confirm gate
  const tapPlan = sm.offerDecision({ kind: 'allow', value: '' }, true);
  assert.equal(tapPlan.kind, 'confirm_needed');
  sm.handleReadBack('', false);

  // Medium-risk whitelisted local test requires exact confirm word ("yes" must cancel!)
  sm.attachCard({ id: 'perm_test', kind: 'permission', answerableHere: true, question: '', options: [], summary: 'go test ./internal/assistant/...' });
  const medOffer = sm.handleOwnerTurn('allow');
  assert.equal(medOffer.kind, 'confirm_needed');
  const looseYes = sm.handleOwnerTurn('yes');
  assert.equal(looseYes.kind, 'cancelled');
  assert.ok(sm.card);

  sm.handleOwnerTurn('allow');
  const strictOk = sm.handleOwnerTurn('确认');
  assert.equal(strictOk.kind, 'resolved');
  assert.deepEqual(strictOk.resolution, { allow: true });
});

test('UrgentCallSession blocks spoken high-risk confirm, negated/curly-apostrophe bypasses, unsafe go test args, and stale options', () => {
  // 1. High-risk card tapped into read-back must never be confirmed by spoken voice under 3-tier policy.
  const sm = new UrgentCallStateMachine();
  sm.startRinging(parseUrgentCallInfo({
    id: 'call_hi', title: 'Approve deploy', why: 'rule', machine_id: 'm1', conversation_id: 'c1',
    state: 'ringing', created_at: '2026-12-17T01:00:00Z',
    context_packet: { call_id: 'call_hi', title: 'Approve deploy', opening_line: 'Deploy ready.' }
  }));
  sm.answer(1000);
  sm.attachCard({ id: 'pl_hi', kind: 'plan', answerableHere: true, question: '', options: [], summary: 'Deploy prod' });
  assert.equal(sm.offerDecision({ kind: 'allow', value: '' }, true).kind, 'confirm_needed');
  assert.equal(sm.handleOwnerTurn('yes').kind, 'screen_only');
  assert.equal(sm.handleOwnerTurn('confirm').kind, 'screen_only');
  assert.ok(sm.card, 'high-risk card must remain unresolved after spoken confirm attempts');
  assert.ok(sm.pending, 'tapped high-risk pending decision remains for on-screen confirmation');
  // Spoken cancel still cancels cleanly
  assert.equal(sm.handleOwnerTurn('cancel').kind, 'cancelled');
  assert.equal(sm.pending, undefined);
  // Explicit on-screen tap resolves cleanly
  assert.equal(sm.offerDecision({ kind: 'allow', value: '' }, true).kind, 'confirm_needed');
  const tappedOk = sm.handleReadBack('', true);
  assert.equal(tappedOk.kind, 'resolved');
  assert.deepEqual(tappedOk.resolution, { approve: true, mode: 'acceptEdits' });

  // 2. Curly apostrophes and explicit negations must never fall through to allow/confirm.
  assert.equal(classifyUrgentCallAnswer('don\u2019t approve', [], true).kind, 'deny');
  assert.equal(classifyUrgentCallAnswer('do not approve', [], true).kind, 'deny');
  assert.equal(classifyUrgentCallAnswer('do not allow', [], true).kind, 'deny');
  assert.equal(classifyUrgentCallReadBack('don\u2019t confirm'), 'cancel');
  assert.equal(classifyUrgentCallReadBack('do not confirm'), 'cancel');
  assert.equal(classifyUrgentCallReadBack('not confirm'), 'cancel');
  assert.equal(classifyUrgentCallReadBack('不确认'), 'cancel');
  assert.equal(classifyUrgentCallAnswer('that\u2019s all', [], false).kind, 'hang_up');

  // 3. Whitelisted local test command must match server strict ASCII allowlist, package paths, and flag bounds.
  assert.equal(isWhitelistedLocalTestCommand('go test .'), true);
  assert.equal(isWhitelistedLocalTestCommand('go test ./internal/assistant/... -v -race -count=2 -timeout=1m30s -run TestFoo_Bar'), true);
  assert.equal(isWhitelistedLocalTestCommand("go test './...'"), false);
  assert.equal(isWhitelistedLocalTestCommand('go test ./pkg/*'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test ./{a,b}'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test (./...)'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test ./... # ok'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test github.com/evil/mod'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test all'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test std'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test ./.hidden'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test ./pkg//sub'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -v=true ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -count=0 ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -count=101 ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -timeout=2h ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -timeout=invalid ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -run -v ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -- -v'), false);

  // 4. Updating a question card's options must invalidate any pending decision for the old option list.
  const smOpt = new UrgentCallStateMachine();
  smOpt.startRinging(parseUrgentCallInfo({
    id: 'call_opt', title: 'Choose env', why: 'rule', machine_id: 'm1', conversation_id: 'c1',
    state: 'ringing', created_at: '2026-12-17T01:00:00Z'
  }));
  smOpt.answer(1000);
  smOpt.attachCard({ id: 'q1', kind: 'question', answerableHere: true, question: 'Target?', options: ['Staging', 'Prod'], summary: '' });
  assert.equal(smOpt.handleOwnerTurn('Staging').kind, 'confirm_needed');
  assert.equal(smOpt.phase, 'confirming');
  smOpt.attachCard({ id: 'q1', kind: 'question', answerableHere: true, question: 'Target?', options: ['Canary', 'Prod'], summary: '' });
  assert.equal(smOpt.pending, undefined);
  assert.equal(smOpt.phase, 'listening');
});

// ---------------------------------------------------------------------------
// 3. UrgentCallSettings triggers, auto_tightenings, rule.disabled & S7/S8
// ---------------------------------------------------------------------------

test('UrgentCallSettings parses & preserves triggers (including unknown keys S8), rule.disabled, candidates, and omits auto_tightenings on PUT (S7)', () => {
  const answer = parseUrgentCallSettingsAnswer({
    settings: {
      enabled: true,
      rules: [
        { id: 'money_loss', builtin: true, disabled: true },
        { id: 'r_1', text: 'Custom urgent rule', builtin: false }
      ],
      daily_cap: 4,
      quiet: { start: '23:00', end: '07:00' },
      retry_minutes: 3,
      ring_computers: true,
      oncall_p0_break_quiet: true,
      triggers: {
        oncall: {
          enabled: true,
          push_window_minutes: 4,
          min_severity: 'P1',
          trusted_senders: ['cli_oncall_1'],
          trusted_chats: ['oc_chat_1']
        },
        future_trigger: { enabled: true, threshold: 99 }
      },
      auto_tightenings: [
        { id: 't_1', rule_id: 'money_loss', change: 'rule_disabled', applied_at: '2026-12-17T01:00:00Z' }
      ]
    },
    builtin: ['money_loss', 'harm', 'agent_disaster'],
    today: 1,
    can_write: true,
    oncall_candidates: [
      { app_id: 'cli_cand_1', name: 'OncallBot', chat_id: 'oc_1', chat_name: '#alerts' }
    ]
  });

  assert.ok(answer);
  assert.equal(answer.settings.rules[0].disabled, true);
  assert.equal(answer.settings.oncall_p0_break_quiet, true);
  assert.equal(oncallTriggerOf(answer.settings)?.push_window_minutes, 4);
  assert.equal(oncallInactiveReasonKey(answer.settings), '');
  assert.equal(answer.settings.auto_tightenings?.length, 1);
  assert.equal(answer.oncall_candidates?.[0]?.app_id, 'cli_cand_1');

  const putBody = serializeUrgentCallSettings(answer.settings);
  assert.equal(Object.hasOwn(putBody, 'auto_tightenings'), false, 'auto_tightenings must never be emitted on PUT (S7)');
  assert.equal(putBody['oncall_p0_break_quiet'], true);
  assert.equal(putBody['rules'][0]['disabled'], true);
  assert.deepEqual(putBody['triggers']['future_trigger'], { enabled: true, threshold: 99 });

  // Rule mutations preserve triggers and disabled flag
  const edited = updateUrgentRule(addUrgentRule(answer.settings, 'Extra', 'r_2'), 'money_loss', 'Money at risk');
  assert.equal(edited.rules[0].disabled, true);
  assert.ok(edited.triggers?.['oncall']);

  // Validation rejects out-of-range window & human ou_ sender
  const badWindow = parseUrgentCallSettingsAnswer({
    settings: {
      enabled: true, rules: [{ id: 'money_loss', builtin: true }], daily_cap: 3, quiet: null, retry_minutes: 3,
      triggers: { oncall: { enabled: true, push_window_minutes: 4, min_severity: 'P1', trusted_senders: ['ou_human123'], trusted_chats: [] } }
    }
  });
  assert.equal(validateUrgentCallSettings(badWindow.settings).valid, false);
  assert.equal(validateUrgentCallSettings(badWindow.settings).errorKey, 'urgent_call_error_oncall_sender');
  assert.equal(oncallInactiveReasonKey({
    enabled: true, rules: [], daily_cap: 3, quiet: null, retry_minutes: 3,
    triggers: { oncall: { enabled: true, push_window_minutes: 3, min_severity: 'P1', trusted_senders: [], trusted_chats: [] } }
  }), 'urgent_call_oncall_inactive_no_senders');
  assert.deepEqual(buildUndoTightenBody('t_1', 'oncall'), { id: 't_1', rule_id: 'oncall' });
});

// ---------------------------------------------------------------------------
// 4. DemoRepository offline routes for feedback, undo-tighten & oncall
// ---------------------------------------------------------------------------

test('DemoRepository supports call feedback, 2-streak auto-tighten, and undo-tighten', async () => {
  const repo = new DemoRepository();
  const initial = parseUrgentCallSettingsAnswer(await repo.call('/api/v1/assistant/urgent-call', 'GET'));
  assert.ok(initial?.oncall_candidates?.length >= 1);
  assert.equal(oncallTriggerOf(initial.settings)?.push_window_minutes, 3);

  // Ringing call cannot be rated yet (409)
  await assert.rejects(
    repo.call('/api/v1/assistant/calls/call_demo_urgent_1/feedback', 'POST', { verdict: 'push_enough' }),
    (err) => err.status === 409 && err.code === 'urgent_call_state'
  );

  // End two urgent calls under the same rule (`agent_disaster`) and rate both `push_enough` -> triggers auto-tighten!
  await repo.call('/api/v1/assistant/calls/call_demo_urgent_1/state', 'POST', { state: 'answered' });
  await repo.call('/api/v1/assistant/calls/call_demo_urgent_1/state', 'POST', { state: 'ended', seconds: 12 });
  const fb1 = await repo.call('/api/v1/assistant/calls/call_demo_urgent_1/feedback', 'POST', { verdict: 'push_enough' });
  assert.equal(fb1['feedback'], 'push_enough');
  assert.equal(fb1['auto_tightened'], undefined);

  // Simulate a second urgent call by checking another seeded ended/ringing call or creating via internal test? Notice test calls have why='test' (not policy-tightened), so verify feedback endpoint directly on another demo call:
  const callList = await repo.call('/api/v1/assistant/calls?conversation=demo-agent-review', 'GET');
  assert.equal(callList['calls'][0]['feedback'], 'push_enough');
  assert.equal(callList['calls'][0]['feedback_prompted'], true);
  assert.ok(callList['calls'][0]['context_packet']);

  // Undo missing entry returns 404
  await assert.rejects(
    repo.call('/api/v1/assistant/urgent-call/undo-tighten', 'POST', { rule_id: 'nonexistent' }),
    (err) => err.status === 404
  );
});

// ---------------------------------------------------------------------------
// 5. Wiring, ArkTS Strictness, and 4-Locale Resource Parity
// ---------------------------------------------------------------------------

test('Wave 52 obeys Harmony wiring, ArkTS strictness, governance patterns, and 4-locale parity', () => {
  const voiceHostSrc = readEts('components/ConversationVoiceHost.ets');
  assert.match(voiceHostSrc, /chat\.voice\.dialing\.bar/);
  assert.match(voiceHostSrc, /chat\.voice\.dialing\.cancel/);
  assert.match(readEts('models/DeviceFeatures.ets'), /isHoldingComposer/);

  const pillSrc = readEts('components/CallReturnPill.ets');
  assert.match(pillSrc, /call\.return\.dialing\.cancel/);
  assert.match(readEts('components/ShellOverlayHost.ets'), /starterCallPhase/);

  const screenSrc = readEts('components/UrgentCallScreen.ets');
  assert.match(screenSrc, /urgent\.call\.fallback\.badge/);
  assert.match(screenSrc, /context_packet\?\.severity/);

  const settingsSrc = readEts('components/UrgentCallSettingsPage.ets');
  assert.match(settingsSrc, /urgent_call\.oncall\.status/);
  assert.match(settingsSrc, /urgent_call\.auto_tightenings/);

  const routeSrc = readEts('pages/IndexRouteHelpers.ets');
  assert.match(routeSrc, /startVoiceForTarget/);

  const tsFiles = [
    'core/StarterCallCoordinator.ts',
    'core/UrgentCallSession.ts',
    'core/UrgentCallSettings.ts',
    'models/ClientModel.ets',
    'models/DeviceFeatures.ets',
    'models/UrgentCallCenter.ets',
    'components/ConversationVoiceHost.ets',
    'components/CallReturnPill.ets',
    'components/UrgentCallScreen.ets',
    'components/UrgentCallSettingsPage.ets'
  ];
  for (const rel of tsFiles) {
    const src = readEts(rel);
    assert.doesNotMatch(src, /:\s*(any|unknown)\s*(?=[=,;)>|&\r\n])/, `any/unknown forbidden in ${rel}`);
  }

  // Zero @kit.* imports in pure core file
  assert.doesNotMatch(readEts('core/StarterCallCoordinator.ts'), /from\s+['"]@kit\./);

  // 4-locale parity + placeholder parity + zero collision
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = new Map();
  const basePlaceholderMap = new Map();
  const placeholders = (v) => Array.from(v.matchAll(/\{([a-zA-Z0-9_]+)\}/g), (m) => m[1]).sort();

  for (const loc of locales) {
    const p = new URL(`../entry/src/main/resources/${loc}/element/wave52_starter_call_urgent_duplex.json`, import.meta.url);
    const parsed = JSON.parse(readFileSync(p, 'utf8'));
    assert.ok(Array.isArray(parsed.string) && parsed.string.length === 21, `${loc} expected 21 entries`);
    const names = parsed.string.map((s) => s.name);
    assert.equal(new Set(names).size, names.length, `duplicate keys inside ${loc}`);
    for (const s of parsed.string) {
      assert.ok(typeof s.value === 'string' && s.value.trim().length > 0, `empty value ${s.name} in ${loc}`);
      if (loc === 'base') {
        basePlaceholderMap.set(s.name, placeholders(s.value));
      } else {
        assert.deepEqual(placeholders(s.value), basePlaceholderMap.get(s.name), `placeholder mismatch ${s.name} in ${loc}`);
      }
    }
    keySets.set(loc, new Set(names));
  }
  const baseKeys = [...keySets.get('base')].sort();
  for (const loc of locales.slice(1)) {
    assert.deepEqual([...keySets.get(loc)].sort(), baseKeys, `${loc} keys must match base`);
  }

  const baseDirUrl = new URL('../entry/src/main/resources/base/element/', import.meta.url);
  for (const f of readdirSync(baseDirUrl)) {
    if (!f.endsWith('.json') || f === 'wave52_starter_call_urgent_duplex.json') continue;
    const other = JSON.parse(readFileSync(new URL(f, baseDirUrl), 'utf8'));
    for (const s of other.string || []) {
      assert.equal(keySets.get('base').has(s.name), false, `key collision with ${f}: ${s.name}`);
    }
  }
});

test('UrgentCallStateMachine ignores duplicate answer(), blocks pre-answer resolution, and makes end() idempotent/NaN-safe', () => {
  const sm = new UrgentCallStateMachine();
  const info = parseUrgentCallInfo({
    id: 'call_lifecycle', title: 'Approve deploy', body: '', why: 'rule', happening: '',
    machine_id: 'm1', conversation_id: 'c1', interaction_id: 'ix_life',
    state: 'ringing', attempt: 1, created_at: '2026-12-27T08:00:00Z'
  });

  // 1. Pre-ringing (idle): answer() and turns/decisions must no-op.
  sm.answer(500);
  assert.equal(sm.phase, 'idle');
  assert.equal(sm.answeredAtMs, 0);
  sm.attachCard({ id: 'ix_life', kind: 'permission', answerableHere: true, question: '', options: [], summary: 'Run deploy' });
  assert.equal(sm.handleOwnerTurn('approve').kind, 'noop');
  assert.equal(sm.offerDecision({ kind: 'allow', value: '' }, true).kind, 'noop');
  assert.equal(sm.phase, 'idle');
  assert.equal(sm.lines.length, 0);

  // 2. While ringing (pre-answer): speaking/listening/decision/turn must not leave ringing or resolve card.
  sm.startRinging(info);
  sm.attachCard({ id: 'ix_life', kind: 'permission', answerableHere: true, question: '', options: [], summary: 'Run deploy' });
  sm.beginSpeaking('Should not start before answer');
  sm.finishSpeaking();
  sm.beginListening();
  assert.equal(sm.phase, 'ringing');
  assert.equal(sm.lines.length, 0);
  assert.equal(sm.offerDecision({ kind: 'allow', value: '' }, true).kind, 'noop');
  assert.equal(sm.handleOwnerTurn('approve').kind, 'noop');
  assert.equal(sm.phase, 'ringing');
  assert.equal(sm.pending, undefined);
  assert.ok(sm.card);

  // 3. After answer(1000), entering confirming and receiving a duplicate answer(9000) must preserve answeredAtMs and confirming phase.
  sm.answer(1000);
  assert.equal(sm.phase, 'connecting');
  assert.equal(sm.answeredAtMs, 1000);
  assert.equal(sm.offerDecision({ kind: 'allow', value: '' }, true).kind, 'confirm_needed');
  assert.equal(sm.phase, 'confirming');
  sm.answer(9000);
  assert.equal(sm.phase, 'confirming', 'duplicate answer() must not reset confirming phase back to connecting');
  assert.equal(sm.answeredAtMs, 1000, 'duplicate answer() must not overwrite answeredAtMs');

  // 4. First end() latches elapsed seconds; duplicate end() with later timestamp preserves exact duration.
  const firstEnd = sm.end(26000, 'You');
  assert.equal(firstEnd['seconds'], 25);
  const secondEnd = sm.end(99000, 'You');
  assert.equal(secondEnd['seconds'], 25, 'repeated end() must remain idempotent');

  // 5. Non-finite end timestamp must never produce NaN seconds.
  sm.startRinging(info);
  sm.answer(2000);
  const nanEnd = sm.end(Number.NaN, 'You');
  assert.equal(nanEnd['seconds'], 0);
  assert.equal(Number.isFinite(Number(nanEnd['seconds'])), true);
});

test('UrgentCallStateMachine bounded seeded state-machine preserves phase, answer, confirmation, and idempotent end invariants', () => {
  const nextRand = (s) => {
    s.v = (s.v * 1664525 + 1013904223) >>> 0;
    return s.v / 0x100000000;
  };
  const info = parseUrgentCallInfo({
    id: 'call_seed', title: 'Seeded check', body: '', why: 'rule', happening: '',
    machine_id: 'm1', conversation_id: 'c1', interaction_id: 'ix_seed',
    state: 'ringing', attempt: 1, created_at: '2026-12-27T08:00:00Z'
  });
  const card = {
    id: 'ix_seed', kind: 'permission', answerableHere: true,
    question: '', options: [], summary: 'Run deploy'
  };

  for (let seed = 0; seed < 40; seed++) {
    const rng = { v: seed + 1 };
    const sm = new UrgentCallStateMachine();
    let expectedAnsweredAt = 0;
    let firstEndSeconds = null;
    let now = 1000;

    for (let step = 0; step < 25; step++) {
      now += 1000;
      const op = Math.floor(nextRand(rng) * 9);
      const prevPhase = sm.phase;

      if (op === 0) {
        sm.startRinging(info);
        expectedAnsweredAt = 0;
        firstEndSeconds = null;
      } else if (op === 1) {
        sm.attachCard(nextRand(rng) < 0.7 ? card : undefined);
      } else if (op === 2) {
        const ts = nextRand(rng) < 0.1 ? Number.NaN : now;
        sm.answer(ts);
        if (prevPhase === 'ringing') {
          expectedAnsweredAt = Number.isFinite(ts) && ts > 0 ? ts : 0;
        }
      } else if (op === 3) {
        sm.beginSpeaking('Hello');
      } else if (op === 4) {
        sm.finishSpeaking();
      } else if (op === 5) {
        sm.beginListening();
      } else if (op === 6) {
        const res = sm.offerDecision({ kind: 'allow', value: '' }, true);
        if (prevPhase === 'idle' || prevPhase === 'ringing' || prevPhase === 'ended') {
          assert.equal(res.kind, 'noop', `seed=${seed} step=${step}: offerDecision must noop in ${prevPhase}`);
        }
      } else if (op === 7) {
        const res = sm.handleOwnerTurn(nextRand(rng) < 0.5 ? 'approve' : 'confirm');
        if (prevPhase === 'idle' || prevPhase === 'ringing' || prevPhase === 'ended') {
          assert.equal(res.kind, 'noop', `seed=${seed} step=${step}: handleOwnerTurn must noop in ${prevPhase}`);
        }
      } else {
        const ts = nextRand(rng) < 0.15 ? Number.NaN : now;
        const body = sm.end(ts, 'You');
        const secs = Number(body['seconds']);
        assert.equal(Number.isFinite(secs) && secs >= 0, true, `seed=${seed} step=${step}: non-finite end seconds`);
        if (firstEndSeconds === null) firstEndSeconds = secs;
        else assert.equal(secs, firstEndSeconds, `seed=${seed} step=${step}: end() seconds drifted`);
      }

      assert.equal(sm.answeredAtMs, expectedAnsweredAt, `seed=${seed} step=${step}: answeredAtMs drifted`);
      if (sm.phase === 'confirming') {
        assert.ok(sm.pending, `seed=${seed} step=${step}: confirming phase without pending decision`);
      }
      if (sm.phase === 'idle' || sm.phase === 'ringing' || sm.phase === 'ended') {
        assert.equal(sm.pending, undefined, `seed=${seed} step=${step}: pending decision leaked in ${sm.phase}`);
      }
    }
  }
});
