import './support/client-model-host.mjs';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { setImmediate as nextTurn } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';
import {
  FLEET_LIVE_VIEW_ID,
  LIVE_VIEW_BACKGROUND_GRACE_MS,
  buildCustomLiveViewParams,
  buildFleetLiveViewSpec,
  decodeFleetState,
  deriveFleetFromSessions,
  firstActionableFleetItem,
  fleetFingerprint,
  fleetItemActionButtons,
  hideFleetQuickApprove,
  isFleetWorthUpdating,
  sanitizeFleetInteractionId,
  tailorFleetLockDetails
} from '../entry/src/main/ets/core/FleetLiveState.ts';

globalThis.LocalStorage = class FakeLocalStorage extends Map {
  setOrCreate(k, v) {
    this.set(k, v);
  }
};

const kit = {
  LayoutType: { LAYOUT_TYPE_DEFAULT: -1, LAYOUT_TYPE_PROGRESS: 3, LAYOUT_TYPE_PICKUP: 4, LAYOUT_TYPE_CUSTOM: 100 },
  ExtensionType: { EXTENSION_TYPE_CAPSULE_TEXT: 2 },
  LineType: { LINE_TYPE_NORMAL_SOLID_LINE: 1 },
  IndicatorType: { INDICATOR_TYPE_UNDISPLAYED: 0 },
  CapsuleType: { CAPSULE_TYPE_TEXT: 1, CAPSULE_TYPE_TIMER: 2, CAPSULE_TYPE_PROGRESS: 3 },
  LifeCycleMode: { STOP_BY_APP: 0, AUTO_STOP_WHEN_APP_TERMINATE: 1 },
  isLiveViewEnabled: async () => true,
  startLiveView(view) { return this.submit('start', view); },
  updateLiveView(view) { return this.submit('update', view); },
  stopLiveView(view) { return this.submit('stop', view); },
  submit: async () => ({ resultCode: 0 })
};
globalThis.__fleetAllowBlockedKit = kit;

const stubs = new Map([
  ['@kit.AbilityKit', "export const common = {}, bundleManager = { BundleFlag: {}, getBundleInfoForSelfSync: () => ({ name: 'test.persona' }) }, wantAgent = { OperationType: {}, WantAgentFlags: {}, getWantAgent: async (info) => info.wants[0] };"],
  ['@kit.LiveViewKit', 'export class LiveViewCardExtensionAbility {} export const liveViewManager = globalThis.__fleetAllowBlockedKit;'],
  ['@ohos.wantAgent', 'export {};'],
  ['../design/Strings', 'export const Strings = { bind() {} }; export const tr = (k) => k;']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: 'fleet-ab-stub:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/platform/') ||
      context.parentURL?.includes('/entry/src/main/ets/liveview/')) {
      if (specifier.startsWith('.')) {
        const resolved = resolveArkTSImport(specifier, context.parentURL);
        if (resolved) return resolved;
        for (const ext of ['.ets', '.ts']) {
          const candidate = new URL(specifier + ext, context.parentURL);
          if (existsSync(fileURLToPath(candidate))) return { url: candidate.href, shortCircuit: true };
        }
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('fleet-ab-stub:')) {
      return { format: 'module', shortCircuit: true, source: stubs.get(url.slice('fleet-ab-stub:'.length)) };
    }
    return next(url, context);
  }
});

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const createClient = testFixture(ClientModel, stopClientTimers);
const { NativeLiveView } = await import('../entry/src/main/ets/platform/NativeLiveView.ets');
const { Decision, HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { decodeInteractionDecision } = await import('../entry/src/main/ets/models/InteractionDecision.ets');
const { default: PersonaLiveViewCardAbility } = await import('../entry/src/main/ets/liveview/PersonaLiveViewCardAbility.ets');

const cardPagePath = new URL('../entry/src/main/ets/pages/LiveViewCardPage.ets', import.meta.url);
const STRINGS = {
  appTitle: 'Persona',
  needsYouCount: '{count} need you',
  workingCount: '{count} working',
  unreadCount: '{count} unread',
  allCaughtUp: 'All caught up',
  assistantReplying: 'Replying',
  backgroundTag: 'Background',
  anonPermission: 'A permission request is waiting',
  anonPlan: 'A plan needs your approval',
  anonQuestion: 'A question needs your answer',
  anonScreen: 'A terminal needs you',
  anonWorking: 'Working',
  anonUnread: 'Finished',
  capsuleNeeds: '{count} need you',
  capsuleWorking: '{count} working',
  capsuleUnread: '{count} unread',
  capsuleCaughtUp: 'All clear',
  moreSuffix: '+{count}'
};

const OCC_1 = '2026-12-28T16:00:01Z';
const OCC_2 = '2026-12-28T16:00:02Z';
const START = 1_800_000_000_000;

function loadLiveViewCardPageRuntime(storage) {
  const source = readFileSync(cardPagePath, 'utf8');
  const helperFnStart = source.indexOf('function readStorageString(');
  const structStart = source.indexOf('struct LiveViewCardPage {');
  const firstBuilder = source.indexOf('  @Builder', structStart);
  const resolvedMethodStart = source.indexOf('  private resolvedFleetItemAction(', structStart);
  const actionBadgeBuilder = source.indexOf('  @Builder\n  private fleetActionBadge(', structStart);
  assert.ok(helperFnStart >= 0 && structStart > helperFnStart && firstBuilder > structStart);
  assert.ok(resolvedMethodStart > firstBuilder && actionBadgeBuilder > resolvedMethodStart);

  const helperFnSrc = source.slice(helperFnStart, source.indexOf('@Entry', helperFnStart));
  const preBuilderBody = source
    .slice(source.indexOf('{', structStart) + 1, firstBuilder)
    .replace(/@Local\s+/g, '');
  const fleetMethodsSrc = source.slice(resolvedMethodStart, actionBadgeBuilder);

  const wrapped = `${helperFnSrc}
class LiveViewCardPageRuntime {
  ${preBuilderBody}
  ${fleetMethodsSrc}
  getUIContext() {
    return {
      getHostContext: () => ({ resourceManager: {} }),
      getSharedLocalStorage: () => storage
    };
  }
}`;
  const Colors = {
    ink: 'ink', secondary: 'secondary', working: 'working', workingWash: 'workingWash',
    action: 'action', accentWell: 'accentWell', danger: 'danger', dangerWash: 'dangerWash',
    positive: 'positive', positiveWash: 'positiveWash', needs: 'needs', needsWash: 'needsWash',
    unread: 'unread', unreadWash: 'unreadWash', divider: 'divider'
  };
  const Strings = { bind() {} };
  const tr = (k) => `TR:${k}`;
  const Page = new Function(
    'Colors',
    'Strings',
    'tr',
    'fleetItemActionButtons',
    'storage',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn LiveViewCardPageRuntime;'
  )(Colors, Strings, tr, fleetItemActionButtons, storage);
  const page = new Page();
  page.aboutToAppear();
  return page;
}

function makeDecision(payload) {
  const dec = decodeInteractionDecision(payload);
  dec.machine = payload.machine_id || payload.interaction?.machine_id || 'm1';
  dec.session = payload.session_id || payload.interaction?.session_id || 's1';
  return dec;
}

function makeLiveRig(t, graceMs = LIVE_VIEW_BACKGROUND_GRACE_MS) {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: START });
  const live = new NativeLiveView();
  live.enabled = true;
  live.lockDetails = true;
  live.setBackgroundGraceMs(graceMs);
  const shown = new Map();
  const publishes = [];
  const events = [];
  let evictNextUpdate = false;

  kit.submit = async (method, view) => {
    if (view.id === FLEET_LIVE_VIEW_ID) {
      events.push({ method, at: Date.now() - START, view });
    }
    if (method === 'update' && evictNextUpdate && view.id === FLEET_LIVE_VIEW_ID) {
      evictNextUpdate = false;
      shown.delete(view.id);
      throw Object.assign(new Error('system evicted'), { code: 1003500009 });
    }
    if (method === 'update' && !shown.has(view.id)) {
      throw Object.assign(new Error('not found'), { code: 1003500009 });
    }
    if (method === 'start' && shown.has(view.id)) {
      throw Object.assign(new Error('already exists'), { code: 1003500006 });
    }
    if (method === 'stop') {
      shown.delete(view.id);
    } else {
      shown.set(view.id, view);
      if (view.id === FLEET_LIVE_VIEW_ID) {
        publishes.push({ method, view, params: view.liveViewData?.primary?.layoutData?.abilityParameters || {} });
      }
    }
    return { resultCode: 0 };
  };

  t.after(async () => {
    await live.setEnabled(false);
  });

  return {
    live,
    shown,
    publishes,
    events,
    evictNextFleetUpdate() { evictNextUpdate = true; },
    fleetParams() {
      return shown.get(FLEET_LIVE_VIEW_ID)?.liveViewData?.primary?.layoutData?.abilityParameters || null;
    }
  };
}

// ============================================================================
// 1. Core FleetLiveState Unit Tests
// ============================================================================

test('D1: decodeFleetState decodes camelCase & snake_case allowBlocked/interactionCreatedAt, preserves Deny occurrence, and strips when !lockDetails or locked', () => {
  const state = decodeFleetState({
    fleet: {
      phase: 'needsYou',
      needsYou: 3,
      items: [
        {
          id: 'm1/s1',
          title: 'Deploy Check',
          kind: 'permission',
          detail: 'Run deploy',
          interaction: 'ix-camel',
          interactionCreatedAt: OCC_1,
          allowBlocked: true
        },
        {
          id: 'm1/s2',
          title: 'Release Plan',
          kind: 'plan',
          detail: 'Ship v2',
          interaction: 'ix-snake',
          interaction_created_at: OCC_2,
          allow_blocked: true
        },
        {
          id: 'm1/s3',
          title: 'Safe Read',
          kind: 'permission',
          detail: 'Read README',
          interaction: 'ix-safe',
          interactionCreatedAt: OCC_1
        }
      ]
    }
  }, true, { profile: 'hub-1', manager: 'personal' });

  assert.equal(state.items[0].interaction, 'ix-camel');
  assert.equal(state.items[0].interactionCreatedAt, OCC_1);
  assert.equal(state.items[0].allowBlocked, true);
  assert.equal(fleetItemActionButtons(state.items[0]), 'permissionDenyOnly');

  assert.equal(state.items[1].interaction, 'ix-snake');
  assert.equal(state.items[1].interactionCreatedAt, OCC_2);
  assert.equal(state.items[1].allowBlocked, true);
  assert.equal(fleetItemActionButtons(state.items[1]), null);

  assert.equal(state.items[2].interaction, 'ix-safe');
  assert.equal(state.items[2].interactionCreatedAt, OCC_1);
  assert.equal(state.items[2].allowBlocked, false);
  assert.equal(fleetItemActionButtons(state.items[2]), 'permissionAllowDeny');

  assert.equal(firstActionableFleetItem(state)?.interaction, 'ix-camel');

  // Lock-screen hidden details strips interaction, interactionCreatedAt, and allowBlocked (Apple parity)
  const hidden = decodeFleetState({
    fleet: {
      phase: 'needsYou',
      needsYou: 1,
      items: [{
        id: 'm1/s1', title: 'Secret', kind: 'permission',
        interaction: 'ix-camel', interactionCreatedAt: OCC_1, allowBlocked: true
      }]
    }
  }, false);
  assert.equal(hidden.items[0].interaction, '');
  assert.equal(hidden.items[0].interactionCreatedAt, '');
  assert.equal(hidden.items[0].allowBlocked, false);
  assert.equal(fleetItemActionButtons(hidden.items[0]), null);
});

test('D2: fleetItemActionButtons covers all 6 kinds, allowBlocked matrix, and empty interaction', () => {
  const base = { id: 'm1/s1', title: 'T', place: '', detail: '', since: 0, background: false, progress: undefined };
  assert.equal(fleetItemActionButtons({ ...base, kind: 'permission', interaction: 'ix1', allowBlocked: false }), 'permissionAllowDeny');
  assert.equal(fleetItemActionButtons({ ...base, kind: 'permission', interaction: 'ix1', allowBlocked: true }), 'permissionDenyOnly');
  assert.equal(fleetItemActionButtons({ ...base, kind: 'permission', interaction: '', allowBlocked: false }), null);
  assert.equal(fleetItemActionButtons({ ...base, kind: 'plan', interaction: 'ix2', allowBlocked: false }), 'planViewApprove');
  assert.equal(fleetItemActionButtons({ ...base, kind: 'plan', interaction: 'ix2', allowBlocked: true }), null);
  assert.equal(fleetItemActionButtons({ ...base, kind: 'plan', interaction: '', allowBlocked: false }), null);
  assert.equal(fleetItemActionButtons({ ...base, kind: 'question', interaction: 'ix3', allowBlocked: false }), null);
  assert.equal(fleetItemActionButtons({ ...base, kind: 'screen', interaction: 'ix4', allowBlocked: false }), null);
  assert.equal(fleetItemActionButtons({ ...base, kind: 'working', interaction: 'ix5', allowBlocked: false }), null);
  assert.equal(fleetItemActionButtons({ ...base, kind: 'unread', interaction: 'ix6', allowBlocked: false }), null);
});

test('D3: hideFleetQuickApprove preserves interaction & interactionCreatedAt, keeps server allowBlocked monotonic, fails closed on unverified/occurrence mismatch, and respects owner scope', () => {
  const initial = decodeFleetState({
    fleet: {
      phase: 'needsYou',
      needsYou: 3,
      items: [
        { id: 'm1/s1', title: 'Server blocked', kind: 'permission', interaction: 'ix-srv', interactionCreatedAt: OCC_1, allowBlocked: true },
        { id: 'm1/s2', title: 'Local reviewed', kind: 'permission', interaction: 'ix-loc', interactionCreatedAt: OCC_1 },
        { id: 'm1/s3', title: 'Stale occ plan', kind: 'plan', interaction: 'ix-occ', interactionCreatedAt: OCC_1 }
      ]
    }
  }, true, { profile: 'hub-1', manager: 'personal' });

  const guarded = hideFleetQuickApprove(initial, new Set(['ix-loc']), {
    knownOccurrences: new Map([['ix-occ', OCC_2]]),
    owner: { profile: 'hub-1', manager: 'personal' }
  });

  // Non-mutating
  assert.equal(initial.items[1].allowBlocked, false);
  // Server-blocked stays blocked even though not in blockedInteractionIds
  assert.equal(guarded.items[0].allowBlocked, true);
  assert.equal(guarded.items[0].interaction, 'ix-srv');
  assert.equal(guarded.items[0].interactionCreatedAt, OCC_1);
  // Local-blocked gets allowBlocked=true without losing interaction or interactionCreatedAt
  assert.equal(guarded.items[1].allowBlocked, true);
  assert.equal(guarded.items[1].interaction, 'ix-loc');
  assert.equal(guarded.items[1].interactionCreatedAt, OCC_1);
  assert.equal(fleetItemActionButtons(guarded.items[1]), 'permissionDenyOnly');
  // Occurrence mismatch fails closed on plan -> null
  assert.equal(guarded.items[2].allowBlocked, true);
  assert.equal(guarded.items[2].interaction, 'ix-occ');
  assert.equal(guarded.items[2].interactionCreatedAt, OCC_1);
  assert.equal(fleetItemActionButtons(guarded.items[2]), null);

  // Foreign-owner overlay does not misapply to another Hub's item sharing the same interaction ID
  const foreign = hideFleetQuickApprove(initial, ['ix-loc'], {
    owner: { profile: 'hub-other', manager: 'work' }
  });
  assert.equal(foreign.items[1].allowBlocked, false);
});

test('D4: fleetFingerprint & isFleetWorthUpdating detect allowBlocked / occurrence flips immediately and buildCustomLiveViewParams bounds & redacts cleanly', () => {
  const before = decodeFleetState({
    fleet: {
      phase: 'needsYou',
      needsYou: 1,
      items: [{ id: 'm1/s1', title: 'Check', kind: 'permission', detail: 'Run cmd', interaction: 'ix1', interactionCreatedAt: OCC_1 }]
    }
  }, true);
  const after = hideFleetQuickApprove(before, ['ix1']);
  assert.notEqual(fleetFingerprint(before), fleetFingerprint(after));
  assert.equal(isFleetWorthUpdating(before, START, after, START + 500), true);

  // Custom LiveView params stay <= 50 keys, project action & occurrence cleanly, and omit on locked
  const params = buildCustomLiveViewParams(after, '1 need you', 'Check · Run cmd', STRINGS);
  assert.ok(Object.keys(params).length <= 50);
  assert.equal(params.itemAction0, 'permissionDenyOnly');
  assert.equal(params.itemAllowBlocked0, '1');
  assert.equal(params.itemInteraction0, 'ix1');
  assert.equal(params.itemCreatedAt0, OCC_1);

  const lockedParams = buildCustomLiveViewParams(tailorFleetLockDetails(after, false), '1 need you', 'Waiting', STRINGS);
  assert.equal(lockedParams.itemAction0, undefined);
  assert.equal(lockedParams.itemAllowBlocked0, undefined);
  assert.equal(lockedParams.itemInteraction0, undefined);
  assert.equal(lockedParams.itemCreatedAt0, undefined);

  // Plan with allowBlocked=true emits empty itemAction0 while keeping allowBlocked=1
  const blockedPlan = decodeFleetState({
    fleet: {
      phase: 'needsYou',
      needsYou: 1,
      items: [{ id: 'm1/s1', title: 'Plan', kind: 'plan', interaction: 'ix-plan', interactionCreatedAt: OCC_1, allow_blocked: true }]
    }
  }, true);
  const planParams = buildCustomLiveViewParams(blockedPlan, '1 need you', 'Plan', STRINGS);
  assert.equal(planParams.itemAction0, '');
  assert.equal(planParams.itemAllowBlocked0, '1');
  assert.equal(planParams.itemInteraction0, 'ix-plan');
  assert.equal(planParams.itemCreatedAt0, OCC_1);
});

// ============================================================================
// 2. NativeLiveView + PersonaLiveViewCardAbility + LiveViewCardPage Integration
// ============================================================================

test('D5: NativeLiveView applies server allow_blocked AND local pendingDecisions requires_review / card.requires_review overlay while preserving X-Persona-Interaction-Created-At and immediate allowBlocked flips', async (t) => {
  const { live, fleetParams } = makeLiveRig(t);
  const reviewedTop = makeDecision({
    id: 'ix-top', machine_id: 'm1', session_id: 's1', kind: 'permission', status: 'open',
    tool_name: 'Bash', created_at: OCC_1, requires_review: true
  });
  const reviewedCard = makeDecision({
    id: 'ix-card', machine_id: 'm1', session_id: 's2', kind: 'plan', status: 'open',
    created_at: OCC_2, card: { requires_review: true }
  });
  const ordinaryGoSafe = makeDecision({
    id: 'ix-safe', machine_id: 'm1', session_id: 's3', kind: 'permission', status: 'open',
    tool_name: 'Read', created_at: OCC_1
  });

  const model = {
    profile: { id: 'hub-1', manager: 'personal' },
    pendingDecisions: [reviewedTop, reviewedCard, ordinaryGoSafe],
    decision: reviewedTop
  };

  await live.receiveFleetEvent(model, {
    fleet: {
      phase: 'needsYou',
      needsYou: 3,
      items: [
        { id: 'm1/s1', title: 'Reviewed Perm', kind: 'permission', detail: 'Write file', interaction: 'ix-top', interactionCreatedAt: OCC_1 },
        { id: 'm1/s2', title: 'Reviewed Plan', kind: 'plan', detail: 'Deploy plan', interaction: 'ix-card', interactionCreatedAt: OCC_2 },
        { id: 'm1/s3', title: 'Safe Perm', kind: 'permission', detail: 'Read file', interaction: 'ix-safe', interactionCreatedAt: OCC_1 }
      ]
    }
  }, START);

  assert.equal(live.currentState.items[0].allowBlocked, true);
  assert.equal(live.currentState.items[0].interaction, 'ix-top');
  assert.equal(live.currentState.items[0].interactionCreatedAt, OCC_1);
  assert.equal(fleetItemActionButtons(live.currentState.items[0]), 'permissionDenyOnly');

  assert.equal(live.currentState.items[1].allowBlocked, true);
  assert.equal(fleetItemActionButtons(live.currentState.items[1]), null);

  assert.equal(live.currentState.items[2].allowBlocked, false);
  assert.equal(fleetItemActionButtons(live.currentState.items[2]), 'permissionAllowDeny');

  const p = fleetParams();
  assert.equal(p.itemAction0, 'permissionDenyOnly');
  assert.equal(p.itemInteraction0, 'ix-top');
  assert.equal(p.itemCreatedAt0, OCC_1);
  assert.equal(p.itemAction1, '');
  assert.equal(p.itemAllowBlocked1, '1');
  assert.equal(p.itemAction2, 'permissionAllowDeny');

  // Toggling lockDetails false -> true strips when false and preserves local allowBlocked overlay when re-enabled!
  await live.setLockDetails(false);
  assert.equal(live.currentState.items[0].interaction, '');
  assert.equal(live.currentState.items[0].interactionCreatedAt, '');
  assert.equal(live.currentState.items[0].allowBlocked, false);
  assert.equal(fleetParams().itemAction0, undefined);

  await live.setLockDetails(true);
  assert.equal(live.currentState.items[0].allowBlocked, true, 'local overlay must survive lockDetails false->true');
  assert.equal(live.currentState.items[0].interaction, 'ix-top');
  assert.equal(live.currentState.items[0].interactionCreatedAt, OCC_1);
  assert.equal(fleetParams().itemAction0, 'permissionDenyOnly');
  assert.equal(fleetParams().itemAction1, '');
  assert.equal(fleetParams().itemAction2, 'permissionAllowDeny');

  // Same-title/same-occurrence allowBlocked false -> true transition within 500ms MUST trigger updateLiveView immediately
  await live.receiveFleetEvent({ profile: { id: 'hub-1', manager: 'personal' }, pendingDecisions: [] }, {
    fleet: {
      phase: 'needsYou',
      needsYou: 1,
      items: [{ id: 'm1/s9', title: 'Same Title', kind: 'permission', detail: 'Same Detail', interaction: 'ix-flip', interactionCreatedAt: OCC_1 }]
    }
  }, START + 1000);
  assert.equal(fleetParams().itemAction0, 'permissionAllowDeny');
  await live.receiveFleetEvent({ profile: { id: 'hub-1', manager: 'personal' }, pendingDecisions: [] }, {
    fleet: {
      phase: 'needsYou',
      needsYou: 1,
      items: [{ id: 'm1/s9', title: 'Same Title', kind: 'permission', detail: 'Same Detail', interaction: 'ix-flip', interactionCreatedAt: OCC_1, allowBlocked: true }]
    }
  }, START + 1500);
  assert.equal(fleetParams().itemAction0, 'permissionDenyOnly', 'allowBlocked flip must bypass stale-renew dedup and update LiveView immediately');
});

test('D6: NativeLiveView syncFromModel catalog derivation & fail-closed on missing/stale/corrupt/conflicting pendingDecisions', async (t) => {
  const { live, fleetParams } = makeLiveRig(t);
  const corruptDec = new Decision();
  corruptDec.id = 'ix-corrupt';
  corruptDec.raw = '{not-json';

  const conflictDec = makeDecision({
    id: 'ix-conflict',
    manager: 'foreign-mgr',
    machine_id: 'm1',
    session_id: 's2',
    interaction: {
      id: 'ix-conflict',
      manager: 'personal',
      machine_id: 'm1',
      session_id: 's2',
      kind: 'permission',
      status: 'open',
      created_at: OCC_1
    }
  });

  const unverifiedCachedDec = makeDecision({
    id: 'ix-cached',
    machine_id: 'm1',
    session_id: 's3',
    kind: 'permission',
    status: 'open',
    created_at: OCC_1,
    cached: true
  });

  const rows = [
    ResourceRow.from({
      id: 's1', machine_id: 'm1', session_id: 's1', state: 'needs_you', title: 'Corrupt', updated_at: '2026-12-28T16:00:01Z',
      pending_interaction: { id: 'ix-corrupt', kind: 'permission', created_at: OCC_1 }
    }, 'session'),
    ResourceRow.from({
      id: 's2', machine_id: 'm1', session_id: 's2', state: 'needs_you', title: 'Conflict', updated_at: '2026-12-28T16:00:02Z',
      pending_interaction: { id: 'ix-conflict', kind: 'permission', created_at: OCC_1 }
    }, 'session'),
    ResourceRow.from({
      id: 's3', machine_id: 'm1', session_id: 's3', state: 'needs_you', title: 'Cached', updated_at: '2026-12-28T16:00:03Z',
      pending_interaction: { id: 'ix-cached', kind: 'permission', created_at: OCC_1 }
    }, 'session')
  ];

  await live.syncFromModel({
    profile: { id: 'hub-1', manager: 'personal' },
    directoryReady: false,
    sessions: rows,
    directorySessions: [],
    pendingDecisions: [corruptDec, conflictDec, unverifiedCachedDec],
    machineName: (id) => id,
    assistantReplyWorking: () => false
  }, START);

  for (let i = 0; i < 3; i++) {
    assert.equal(live.currentState.items[i].allowBlocked, true, `item ${i} must fail closed`);
    assert.equal(live.currentState.items[i].interactionCreatedAt, OCC_1, `item ${i} keeps occurrence for Deny`);
    assert.equal(fleetItemActionButtons(live.currentState.items[i]), 'permissionDenyOnly');
  }
  assert.equal(fleetParams().itemAction0, 'permissionDenyOnly');
  assert.equal(fleetParams().itemAction1, 'permissionDenyOnly');
  assert.equal(fleetParams().itemAction2, 'permissionDenyOnly');

  await live.setLockDetails(false);
  assert.equal(live.currentState.items[0].interaction, '');
  await live.setLockDetails(true);
  assert.equal(live.currentState.items[0].allowBlocked, true);
  assert.equal(live.currentState.items[0].interaction, 'ix-corrupt');
  assert.equal(live.currentState.items[0].interactionCreatedAt, OCC_1);
});

test('D7: PersonaLiveViewCardAbility + LiveViewCardPage wire fleetItemActionButtons cleanly, fail closed on missing/inconsistent allowBlocked, redact locked, and sanitize injected secrets', () => {
  const ability = new PersonaLiveViewCardAbility();
  const state = decodeFleetState({
    fleet: {
      phase: 'needsYou',
      needsYou: 2,
      items: [
        { id: 'm1/s1', title: 'Perm', kind: 'permission', detail: 'Run', interaction: 'ix-perm', interactionCreatedAt: OCC_1, allowBlocked: true },
        { id: 'm1/s2', title: 'Plan', kind: 'plan', detail: 'Ship', interaction: 'ix-plan', interactionCreatedAt: OCC_2, allowBlocked: true }
      ]
    }
  }, true);
  const spec = buildFleetLiveViewSpec(state, STRINGS, START);
  const cardInfo = ability.onRender(spec.customAbilityParams);
  const page = loadLiveViewCardPageRuntime(cardInfo.storage);

  assert.equal(page.resolvedFleetItemAction(page.itemKind0, page.itemInteraction0, page.itemCreatedAt0, page.itemAllowBlocked0, page.itemAction0), 'permissionDenyOnly');
  assert.equal(page.fleetItemNeedsCardReview(page.itemKind0, page.itemAllowBlocked0, page.itemAction0), true);
  assert.equal(page.itemInteraction0, 'ix-perm');
  assert.equal(page.itemCreatedAt0, OCC_1);

  assert.equal(page.resolvedFleetItemAction(page.itemKind1, page.itemInteraction1, page.itemCreatedAt1, page.itemAllowBlocked1, page.itemAction1), null);
  assert.equal(page.fleetItemNeedsCardReview(page.itemKind1, page.itemAllowBlocked1, page.itemAction1), true);

  // Unblocked permission + unblocked plan render full quick actions
  const safeState = decodeFleetState({
    fleet: {
      phase: 'needsYou',
      needsYou: 2,
      items: [
        { id: 'm1/s1', title: 'Perm', kind: 'permission', detail: 'Read', interaction: 'ix-p-ok', interactionCreatedAt: OCC_1 },
        { id: 'm1/s2', title: 'Plan', kind: 'plan', detail: 'Build', interaction: 'ix-plan-ok', interactionCreatedAt: OCC_2 }
      ]
    }
  }, true);
  const safePage = loadLiveViewCardPageRuntime(ability.onRender(buildFleetLiveViewSpec(safeState, STRINGS, START).customAbilityParams).storage);
  assert.equal(safePage.resolvedFleetItemAction(safePage.itemKind0, safePage.itemInteraction0, safePage.itemCreatedAt0, safePage.itemAllowBlocked0, safePage.itemAction0), 'permissionAllowDeny');
  assert.equal(safePage.resolvedFleetItemAction(safePage.itemKind1, safePage.itemInteraction1, safePage.itemCreatedAt1, safePage.itemAllowBlocked1, safePage.itemAction1), 'planViewApprove');

  // Missing allowBlocked on raw LocalStorage fails closed (never defaults to Allow/Approve!)
  const partialCard = ability.onRender({
    mode: 'fleet', phase: 'needsYou', needsYou: '2',
    item0: 'Perm', itemKind0: 'permission', itemInteraction0: 'ix-partial-p', itemCreatedAt0: OCC_1,
    item1: 'Plan', itemKind1: 'plan', itemInteraction1: 'ix-partial-plan', itemCreatedAt1: OCC_2
  });
  const partialPage = loadLiveViewCardPageRuntime(partialCard.storage);
  assert.equal(partialPage.resolvedFleetItemAction(partialPage.itemKind0, partialPage.itemInteraction0, partialPage.itemCreatedAt0, partialPage.itemAllowBlocked0, partialPage.itemAction0), 'permissionDenyOnly');
  assert.equal(partialPage.resolvedFleetItemAction(partialPage.itemKind1, partialPage.itemInteraction1, partialPage.itemCreatedAt1, partialPage.itemAllowBlocked1, partialPage.itemAction1), null);

  // Locked card strips all interaction/action/occurrence params; injected secret tokens are stripped even when unlocked
  const lockedCard = ability.onRender({ ...spec.customAbilityParams, locked: '1' });
  assert.equal(lockedCard.storage.get('itemInteraction0'), '');
  assert.equal(lockedCard.storage.get('itemCreatedAt0'), '');
  assert.equal(lockedCard.storage.get('itemAction0'), '');
  assert.equal(lockedCard.storage.get('itemAllowBlocked0'), '');

  const injectedCard = ability.onRender({
    mode: 'fleet', phase: 'needsYou', needsYou: '1', item0: 'Perm', itemKind0: 'permission',
    itemInteraction0: 'Bearer sk-secret-1234567890', itemCreatedAt0: 'password=hunter2', itemAllowBlocked0: '0', itemAction0: 'permissionAllowDeny'
  });
  assert.equal(injectedCard.storage.get('itemInteraction0'), '');
  assert.equal(injectedCard.storage.get('itemCreatedAt0'), '');
  assert.equal(injectedCard.storage.get('itemAction0'), '');

  const cardPageSrc = readFileSync(cardPagePath, 'utf8');
  assert.doesNotMatch(cardPageSrc, /\bButton\s*\(|\.onClick\s*\(/);
  assert.match(cardPageSrc, /fleetItemActionButtons\(/);
});

// ============================================================================
// 3. Round-1 Dual Review Regression Tests (P1 #1..#5 + Helium P2 #1..#3)
// ============================================================================

test('R1-1 (P1 #1 + Helium P2 #1): REAL ClientModel + ClientInteractionController blocks unmarked restored decisions, non-selected requires_review interactions, and omitted itemCreatedAt when live snapshot has createdAt', async (t) => {
  const { live, fleetParams } = makeLiveRig(t);
  const model = createClient();
  model.profile = new HubProfile('hub-1');
  model.profile.hubId = 'hub-1';
  model.profile.manager = 'personal';
  model.rosterDefaultId = 'personal';
  model.connected = true;

  // Live Hub GET /api/v1/interactions returns TWO cards OUTSIDE the selected session (m1/s2 and m1/s3):
  // - ix-other-review: requires_review=true on non-selected session m1/s2
  // - ix-other-safe: safe Go Hub omitempty interaction on non-selected session m1/s3 with created_at=OCC_2
  const liveRows = [
    {
      id: 'ix-other-review',
      manager: 'personal',
      machine_id: 'm1',
      session_id: 's2',
      kind: 'permission',
      status: 'open',
      tool_name: 'Bash',
      created_at: OCC_1,
      requires_review: true
    },
    {
      id: 'ix-other-safe',
      manager: 'personal',
      machine_id: 'm1',
      session_id: 's3',
      kind: 'permission',
      status: 'open',
      tool_name: 'Read',
      created_at: OCC_2
    }
  ];
  model.repository = {
    decisions: async () => liveRows
  };

  // Populate REAL ClientInteractionController live-observed index via readInteractionSnapshot()
  await model.readInteractionSnapshot();

  // Place an UNMARKED launch-restored decision in model.pendingDecisions (even carrying requires_review: false!)
  // that was NOT observed in liveRows!
  const unmarkedRestored = makeDecision({
    id: 'ix-restored-unmarked',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    status: 'open',
    tool_name: 'Read',
    created_at: OCC_1,
    requires_review: false
  });
  model.pendingDecisions = [unmarkedRestored];
  model.decision = unmarkedRestored;

  // Sanity: REAL ClientModel delegates directly to REAL ClientInteractionController
  assert.equal(model.isLiveObservedDecision(unmarkedRestored), false);
  assert.equal(model.liveObservedSnapshotsForIds(new Set(['ix-other-review'])).length, 1);
  assert.equal(model.liveObservedSnapshotsForIds(new Set(['ix-other-review']))[0].requiresReview, true);

  // Older Hub fleet frame omits allowBlocked for all 3 items:
  // item0: unmarked launch-restored decision -> MUST block Allow (permissionDenyOnly)
  // item1: non-selected session requires_review=true (NOT in model.pendingDecisions!) -> MUST block Allow (permissionDenyOnly)
  // item2: live-observed safe interaction WITH matching createdAt -> permissionAllowDeny
  await live.receiveFleetEvent(model, {
    fleet: {
      phase: 'needsYou',
      needsYou: 3,
      items: [
        { id: 'm1/s1', title: 'Restored', kind: 'permission', detail: 'Read', interaction: 'ix-restored-unmarked', interactionCreatedAt: OCC_1 },
        { id: 'm1/s2', title: 'Other Session Review', kind: 'permission', detail: 'Deploy', interaction: 'ix-other-review', interactionCreatedAt: OCC_1 },
        { id: 'm1/s3', title: 'Other Session Safe', kind: 'permission', detail: 'Inspect', interaction: 'ix-other-safe', interactionCreatedAt: OCC_2 }
      ]
    }
  }, START);

  assert.equal(live.currentState.items[0].allowBlocked, true, 'unmarked restored decision must fail closed via ClientModel.isLiveObservedDecision');
  assert.equal(live.currentState.items[0].interactionCreatedAt, OCC_1);
  assert.equal(fleetItemActionButtons(live.currentState.items[0]), 'permissionDenyOnly');

  assert.equal(live.currentState.items[1].allowBlocked, true, 'non-selected requires_review interaction must be blocked via ClientModel.liveObservedSnapshotsForIds');
  assert.equal(live.currentState.items[1].interactionCreatedAt, OCC_1);
  assert.equal(fleetItemActionButtons(live.currentState.items[1]), 'permissionDenyOnly');

  assert.equal(live.currentState.items[2].allowBlocked, false, 'live-observed safe Go Hub interaction with matching occurrence stays permissionAllowDeny');
  assert.equal(fleetItemActionButtons(live.currentState.items[2]), 'permissionAllowDeny');
  assert.equal(fleetParams().itemAction0, 'permissionDenyOnly');
  assert.equal(fleetParams().itemAction1, 'permissionDenyOnly');
  assert.equal(fleetParams().itemAction2, 'permissionAllowDeny');

  // Helium P2 #1: live snapshot carries non-empty createdAt (OCC_2), while older-Hub fleet item omits interactionCreatedAt ('') -> FAIL CLOSED!
  await live.receiveFleetEvent(model, {
    fleet: {
      phase: 'needsYou',
      needsYou: 1,
      items: [
        { id: 'm1/s3', title: 'Missing Occ', kind: 'permission', detail: 'Inspect', interaction: 'ix-other-safe' }
      ]
    }
  }, START + 1000);
  assert.equal(live.currentState.items[0].allowBlocked, true, 'missing item.interactionCreatedAt when live snapshot has createdAt must fail closed');
  assert.equal(fleetItemActionButtons(live.currentState.items[0]), 'permissionDenyOnly');
});

test('R1-2 (P1 #2 + Helium P2 #2 & #3): cached/stale/authoritative_live:false fails closed UNCONDITIONALLY even with allowBlocked:false/requires_review:false, row-vs-interaction manager mismatch fails closed, and LiveViewCardPage rejects allowBlocked:0 + empty storedAction', async (t) => {
  // 1. decodeFleetState: cached / stale / authoritative_live:false fails closed UNCONDITIONALLY
  for (const marker of [{ cached: true }, { stale: true }, { authoritative_live: false }]) {
    const decoded = decodeFleetState({
      ...marker,
      fleet: {
        phase: 'needsYou',
        needsYou: 2,
        items: [
          { id: 'm1/s1', title: 'Stale Perm', kind: 'permission', interaction: 'ix-p', interactionCreatedAt: OCC_1, allowBlocked: false, allow_blocked: false, requires_review: false },
          { id: 'm1/s2', title: 'Stale Plan', kind: 'plan', interaction: 'ix-pl', interactionCreatedAt: OCC_2, allowBlocked: false, requires_review: false }
        ]
      }
    }, true);
    assert.equal(decoded.items[0].allowBlocked, true, `decodeFleetState must fail closed unconditionally for ${JSON.stringify(marker)}`);
    assert.equal(decoded.items[0].interaction, 'ix-p');
    assert.equal(decoded.items[0].interactionCreatedAt, OCC_1);
    assert.equal(fleetItemActionButtons(decoded.items[0]), 'permissionDenyOnly');
    assert.equal(decoded.items[1].allowBlocked, true, `plan must fail closed unconditionally for ${JSON.stringify(marker)}`);
    assert.equal(fleetItemActionButtons(decoded.items[1]), null);
  }

  // 2. NativeLiveView.receiveFleetEvent: cached/stale/non-authoritative pendingDecision carrying explicit requires_review:false STILL fails closed
  const { live } = makeLiveRig(t);
  const staleSafeDec = makeDecision({
    id: 'ix-stale-false',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    status: 'open',
    tool_name: 'Read',
    created_at: OCC_1,
    requires_review: false,
    authoritative_live: false
  });
  await live.receiveFleetEvent({
    profile: { id: 'hub-1', manager: 'personal' },
    pendingDecisions: [staleSafeDec]
  }, {
    fleet: {
      phase: 'needsYou',
      needsYou: 1,
      items: [{ id: 'm1/s1', title: 'Stale False', kind: 'permission', interaction: 'ix-stale-false', interactionCreatedAt: OCC_1 }]
    }
  }, START);
  assert.equal(live.currentState.items[0].allowBlocked, true, 'non-authoritative pendingDecision with requires_review:false must fail closed');
  assert.equal(fleetItemActionButtons(live.currentState.items[0]), 'permissionDenyOnly');

  // 3. NativeLiveView.syncFromModel: cached row with explicit allow_blocked:false/requires_review:false AND Helium P2 #2 manager mismatch between row and pending_interaction BOTH fail closed
  const cachedSafeRow = ResourceRow.from({
    id: 's1', machine_id: 'm1', session_id: 's1', manager: 'personal', state: 'needs_you', title: 'Cached Safe', updated_at: OCC_1,
    cached: true,
    pending_interaction: { id: 'ix-cat-cached', kind: 'permission', created_at: OCC_1, allow_blocked: false, requires_review: false }
  }, 'session');
  const managerMismatchRow = ResourceRow.from({
    id: 's2', machine_id: 'm1', session_id: 's2', manager: 'personal', state: 'needs_you', title: 'Mgr Mismatch', updated_at: OCC_2,
    pending_interaction: { id: 'ix-cat-mgr', manager: 'foreign-mgr', machine_id: 'm1', session_id: 's2', kind: 'permission', created_at: OCC_2 }
  }, 'session');
  await live.syncFromModel({
    profile: { id: 'hub-1', manager: 'personal' },
    directoryReady: false,
    sessions: [cachedSafeRow, managerMismatchRow],
    directorySessions: [],
    pendingDecisions: [],
    machineName: (id) => id,
    assistantReplyWorking: () => false
  }, START + 1000);
  assert.equal(live.currentState.items[0].allowBlocked, true, 'cached catalog row with explicit false flags must fail closed');
  assert.equal(live.currentState.items[1].allowBlocked, true, 'row-vs-pending_interaction manager mismatch must fail closed');

  // 4. Helium P2 #3: LiveViewCardPage with allowBlocked:'0' AND empty/mismatched storedAction MUST fail closed
  const ability = new PersonaLiveViewCardAbility();
  const emptyActionCard = ability.onRender({
    mode: 'fleet', phase: 'needsYou', needsYou: '2',
    item0: 'Perm', itemKind0: 'permission', itemInteraction0: 'ix-p', itemCreatedAt0: OCC_1, itemAllowBlocked0: '0', itemAction0: '',
    item1: 'Plan', itemKind1: 'plan', itemInteraction1: 'ix-pl', itemCreatedAt1: OCC_2, itemAllowBlocked1: '0', itemAction1: ''
  });
  const emptyActionPage = loadLiveViewCardPageRuntime(emptyActionCard.storage);
  assert.equal(emptyActionPage.resolvedFleetItemAction(emptyActionPage.itemKind0, emptyActionPage.itemInteraction0, emptyActionPage.itemCreatedAt0, emptyActionPage.itemAllowBlocked0, emptyActionPage.itemAction0), 'permissionDenyOnly');
  assert.equal(emptyActionPage.resolvedFleetItemAction(emptyActionPage.itemKind1, emptyActionPage.itemInteraction1, emptyActionPage.itemCreatedAt1, emptyActionPage.itemAllowBlocked1, emptyActionPage.itemAction1), null);
});

test('R1-3 (P1 #3 + Helium P1 #1): setEnabled(false) clears rawHubFleet alongside overlay so setLockDetails(true) -> setEnabled(true) NEVER resurrects un-overlaid permissionAllowDeny', async (t) => {
  const { live, publishes, fleetParams } = makeLiveRig(t);
  const reviewed = makeDecision({
    id: 'ix-rev', manager: 'personal', machine_id: 'm1', session_id: 's1',
    kind: 'permission', status: 'open', tool_name: 'Bash', created_at: OCC_1, requires_review: true
  });
  await live.receiveFleetEvent({
    profile: { id: 'hub-1', manager: 'personal' },
    pendingDecisions: [reviewed],
    decision: reviewed
  }, {
    fleet: {
      phase: 'needsYou',
      needsYou: 1,
      items: [{ id: 'm1/s1', title: 'Reviewed', kind: 'permission', detail: 'Danger', interaction: 'ix-rev', interactionCreatedAt: OCC_1 }]
    }
  }, START);
  assert.equal(fleetParams().itemAction0, 'permissionDenyOnly');

  const publishesBeforeDisable = publishes.length;
  await live.setEnabled(false);
  await live.setLockDetails(true);
  await live.setEnabled(true);

  assert.equal(live.active, false, 'stale rawHubFleet must NOT be republished after setEnabled(false) -> setLockDetails(true) -> setEnabled(true)');
  assert.equal(live.currentState.phase, 'none');
  assert.equal(publishes.length, publishesBeforeDisable, 'zero new publishes (and zero permissionAllowDeny leaks) after disable/lock/re-enable');
});

test('R1-4 (P1 #1 · REVIEW.md R4): collectFleetDecisionOverlay uses true O(1) ID-indexed lookup with 0 unrelated element reads on REAL ClientModel and steady-state Proxy mocks', async (t) => {
  const { live, fleetParams } = makeLiveRig(t);

  // Part A: REAL ClientModel + ClientInteractionController production path (replacePendingDecisions eagerly builds pendingDecisionsById!)
  const realModel = createClient();
  realModel.profile = new HubProfile('hub-1');
  realModel.profile.hubId = 'hub-1';
  realModel.profile.manager = 'personal';
  realModel.rosterDefaultId = 'personal';
  realModel.connected = true;
  const selRow = ResourceRow.from({ id: 's1', machine_id: 'm1', session_id: 's1', manager: 'personal' }, 'session');
  realModel.selected = selRow;

  const wireRows = [];
  for (let i = 0; i < 500; i++) {
    wireRows.push({
      id: `ix-unrelated-${i}`,
      manager: 'personal',
      machine_id: 'm1',
      session_id: 's1',
      kind: 'permission',
      status: 'open',
      tool_name: 'Read',
      created_at: OCC_1
    });
  }
  wireRows.push({
    id: 'ix-target',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    status: 'open',
    tool_name: 'Bash',
    created_at: OCC_1,
    requires_review: true
  });
  realModel.repository = { decisions: async () => wireRows };
  await realModel.refreshDecisions();
  assert.equal(realModel.pendingDecisions.length, 501);

  // Trap all 500 unrelated indices directly on realModel.pendingDecisions (preserving exact array reference!)
  let realUnrelatedElementReads = 0;
  for (let i = 0; i < 500; i++) {
    const val = realModel.pendingDecisions[i];
    Object.defineProperty(realModel.pendingDecisions, i, {
      configurable: true,
      enumerable: true,
      get() {
        realUnrelatedElementReads++;
        return val;
      }
    });
  }

  for (let round = 0; round < 3; round++) {
    await live.receiveFleetEvent(realModel, {
      fleet: {
        phase: 'needsYou',
        needsYou: 1,
        items: [{ id: 'm1/s1', title: `Target ${round}`, kind: 'permission', detail: 'Deploy', interaction: 'ix-target', interactionCreatedAt: OCC_1 }]
      }
    }, START + round * 1000);
    assert.equal(fleetParams().itemAction0, 'permissionDenyOnly');
  }
  assert.equal(realUnrelatedElementReads, 0, 'REAL ClientModel must perform 0 element reads of unrelated pendingDecisions across every fleet update');

  // Part B: Plain-object mock with Proxy on pendingDecisions verifying 0 element reads across repeated fleet updates
  let unrelatedRawReads = 0;
  const rawList = [];
  for (let i = 0; i < 500; i++) {
    const dec = new Decision();
    dec.id = `ix-proxy-unrel-${i}`;
    Object.defineProperty(dec, 'raw', {
      get() {
        unrelatedRawReads++;
        throw new Error('unrelated decision raw must never be read or parsed');
      }
    });
    rawList.push(dec);
  }
  const matched = makeDecision({
    id: 'ix-proxy-target', manager: 'personal', machine_id: 'm1', session_id: 's1',
    kind: 'permission', status: 'open', tool_name: 'Bash', created_at: OCC_1, requires_review: true
  });
  rawList.push(matched);

  let proxyElementReads = 0;
  const proxiedDecisions = new Proxy(rawList, {
    get(target, prop, receiver) {
      if (typeof prop === 'string' && /^\d+$/.test(prop)) {
        proxyElementReads++;
      }
      return Reflect.get(target, prop, receiver);
    }
  });
  const queriedIdSets = [];
  const mockModel = {
    profile: { id: 'hub-1', manager: 'personal' },
    pendingDecisions: proxiedDecisions,
    decision: matched,
    liveObservedSnapshotsForIds(ids) {
      queriedIdSets.push([...ids]);
      return [];
    }
  };

  // Working-only fleet (0 target IDs): 0 element reads, 0 snapshot queries
  await live.receiveFleetEvent(mockModel, {
    fleet: { phase: 'working', working: 1, items: [{ id: 'm1/s1', title: 'Working', kind: 'working', detail: 'Compiling' }] }
  }, START + 10_000);
  assert.equal(proxyElementReads, 0);
  assert.equal(queriedIdSets.length, 0);

  // First needsYou fleet builds index once; all subsequent fleet updates perform 0 element reads!
  await live.receiveFleetEvent(mockModel, {
    fleet: { phase: 'needsYou', needsYou: 1, items: [{ id: 'm1/s1', title: 'Warm', kind: 'permission', detail: 'Deploy', interaction: 'ix-proxy-target', interactionCreatedAt: OCC_1 }] }
  }, START + 11_000);
  assert.equal(fleetParams().itemAction0, 'permissionDenyOnly');
  proxyElementReads = 0;
  for (let round = 0; round < 5; round++) {
    await live.receiveFleetEvent(mockModel, {
      fleet: { phase: 'needsYou', needsYou: 1, items: [{ id: 'm1/s1', title: `Steady ${round}`, kind: 'permission', detail: 'Deploy', interaction: 'ix-proxy-target', interactionCreatedAt: OCC_1 }] }
    }, START + 12_000 + round * 1000);
    assert.equal(fleetParams().itemAction0, 'permissionDenyOnly');
  }
  assert.equal(proxyElementReads, 0, 'steady-state fleet updates over same pendingDecisions array must perform 0 element reads');
  assert.equal(unrelatedRawReads, 0, '0 of 500 unrelated pendingDecisions may have .raw accessed or parsed');
  assert.deepEqual(queriedIdSets[0], ['ix-proxy-target']);
});

test('R2-2 (P1 #2): default-manager normalization (profile.manager="" + rosterDefaultId) applies local requires_review overlay across syncFromModel, receiveFleetEvent, and setLockDetails', async (t) => {
  const { live, fleetParams } = makeLiveRig(t);
  const model = createClient();
  model.profile = new HubProfile('hub-1');
  model.profile.hubId = 'hub-1';
  model.profile.manager = '';
  model.rosterDefaultId = 'mgr-default';
  model.connected = true;

  // Live snapshot recorded under ClientInteractionController's activeManager() = 'mgr-default'
  const liveRows = [
    {
      id: 'ix-default-perm',
      manager: 'mgr-default',
      machine_id: 'm1',
      session_id: 's1',
      kind: 'permission',
      status: 'open',
      tool_name: 'Bash',
      created_at: OCC_1,
      requires_review: true
    },
    {
      id: 'ix-default-plan',
      manager: 'mgr-default',
      machine_id: 'm1',
      session_id: 's2',
      kind: 'plan',
      status: 'open',
      created_at: OCC_2,
      card: { requires_review: true }
    }
  ];
  model.repository = { decisions: async () => liveRows };
  await model.readInteractionSnapshot();

  // 1. syncFromModel with catalog session row carrying explicit manager: 'mgr-default' while profile.manager === ''
  const catPermRow = ResourceRow.from({
    id: 's1', machine_id: 'm1', session_id: 's1', manager: 'mgr-default', state: 'needs_you',
    title: 'Default Mgr Perm', updated_at: OCC_1,
    pending_interaction: { id: 'ix-default-perm', kind: 'permission', created_at: OCC_1 }
  }, 'session');
  const catPlanRow = ResourceRow.from({
    id: 's2', machine_id: 'm1', session_id: 's2', manager: 'mgr-default', state: 'needs_you',
    title: 'Default Mgr Plan', updated_at: OCC_2,
    pending_interaction: { id: 'ix-default-plan', kind: 'plan', created_at: OCC_2 }
  }, 'session');
  model.sessions = [catPermRow, catPlanRow];
  await live.syncFromModel(model, START);

  assert.equal(live.currentState.items[0].allowBlocked, true, 'syncFromModel must match rosterDefaultId owner and block Allow');
  assert.equal(live.currentState.items[0].owner?.manager, 'mgr-default');
  assert.equal(live.currentState.items[0].interactionCreatedAt, OCC_1);
  assert.equal(fleetItemActionButtons(live.currentState.items[0]), 'permissionDenyOnly');
  assert.equal(live.currentState.items[1].allowBlocked, true, 'syncFromModel must block plan under rosterDefaultId');
  assert.equal(fleetItemActionButtons(live.currentState.items[1]), null);
  assert.equal(fleetParams().itemAction0, 'permissionDenyOnly');
  assert.equal(fleetParams().itemAction1, '');

  // 2. receiveFleetEvent with profile.manager === '' and rosterDefaultId === 'mgr-default' + lockDetails toggle
  await live.receiveFleetEvent(model, {
    fleet: {
      phase: 'needsYou',
      needsYou: 2,
      items: [
        { id: 'm1/s1', title: 'Default Perm', kind: 'permission', detail: 'Run', interaction: 'ix-default-perm', interactionCreatedAt: OCC_1 },
        { id: 'm1/s2', title: 'Default Plan', kind: 'plan', detail: 'Ship', interaction: 'ix-default-plan', interactionCreatedAt: OCC_2 }
      ]
    }
  }, START + 1000);
  assert.equal(live.currentState.items[0].allowBlocked, true);
  assert.equal(fleetParams().itemAction0, 'permissionDenyOnly');
  assert.equal(fleetParams().itemAction1, '');

  await live.setLockDetails(false);
  await live.setLockDetails(true);
  assert.equal(live.currentState.items[0].allowBlocked, true, 'lockDetails toggle must preserve rosterDefaultId overlay');
  assert.equal(fleetParams().itemAction0, 'permissionDenyOnly');
});

test('R1-5 (P1 #5): system eviction recovers cleanly in foreground with allowBlocked intact AND cleans up fail-closed in background without resurrecting', async (t) => {
  const { live, shown, evictNextFleetUpdate, fleetParams } = makeLiveRig(t);
  const reviewed = makeDecision({
    id: 'ix-ev', manager: 'personal', machine_id: 'm1', session_id: 's1',
    kind: 'permission', status: 'open', tool_name: 'Bash', created_at: OCC_1, requires_review: true
  });
  const model = {
    profile: { id: 'hub-1', manager: 'personal' },
    pendingDecisions: [reviewed],
    decision: reviewed
  };
  const frame = (detail) => ({
    fleet: {
      phase: 'needsYou',
      needsYou: 1,
      items: [{ id: 'm1/s1', title: 'Evict Test', kind: 'permission', detail, interaction: 'ix-ev', interactionCreatedAt: OCC_1 }]
    }
  });

  await live.receiveFleetEvent(model, frame('step-1'), START);
  assert.equal(shown.has(FLEET_LIVE_VIEW_ID), true);
  assert.equal(fleetParams().itemAction0, 'permissionDenyOnly');

  // 1. Foreground system eviction (1003500009 on updateLiveView) -> LiveViewSurface restarts cleanly with allowBlocked intact!
  evictNextFleetUpdate();
  await live.receiveFleetEvent(model, frame('step-2'), START + 1000);
  assert.equal(shown.has(FLEET_LIVE_VIEW_ID), true, 'foreground eviction must recover via restart');
  assert.equal(live.active, true);
  assert.equal(fleetParams().itemAction0, 'permissionDenyOnly', 'recovered foreground view must keep allowBlocked overlay');
  assert.equal(fleetParams().itemCreatedAt0, OCC_1);

  // 2. Background system eviction (updateLiveView returns 1003500009 while !foreground) -> CANNOT restart in background; must clean up fail-closed!
  live.setForeground(false, true, false);
  evictNextFleetUpdate();
  await live.receiveFleetEvent(model, frame('step-3'), START + 2000);
  assert.equal(shown.has(FLEET_LIVE_VIEW_ID), false, 'background eviction must NOT restart a new LiveView');
  assert.equal(live.active, false, 'background eviction must expire active state cleanly');
});

// ============================================================================
// 4. Bounded 64-Seed Randomized Overlay + Retirement Model Test (REVIEW.md:56-61)
// ============================================================================

test('D8 (REVIEW.md:56-61): 64-seed randomized overlay, lock-privacy, disable/re-enable, system-eviction & #48199 background-retirement model enforces 0 Allow leaks and 0 retired resurrections', async (t) => {
  function makeRng(seed) {
    let s = (seed * 2654435761) >>> 0;
    return () => {
      s = (Math.imul(1664525, s) + 1013904223) >>> 0;
      return s / 0x100000000;
    };
  }

  const oracleViolations = [];
  const metrics = {
    serverBlocked: 0,
    localOverlayBlocked: 0,
    planBlocked: 0,
    denyPreservedWithOccurrence: 0,
    unverifiedFailClosed: 0,
    lockToggleRetainedOverlay: 0,
    disableLockReenableSafe: 0,
    retiredBlockedPublishes: 0,
    systemEvictionForegroundRecovered: 0,
    systemEvictionBackgroundCleaned: 0,
    safeAllowed: 0
  };

  const ability = new PersonaLiveViewCardAbility();

  for (let seed = 1; seed <= 64; seed++) {
    const rng = makeRng(seed);
    t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: START + seed * 100_000 });
    const live = new NativeLiveView();
    live.enabled = true;
    live.lockDetails = true;
    live.setBackgroundGraceMs(LIVE_VIEW_BACKGROUND_GRACE_MS);

    const shown = new Map();
    let evictNext = false;
    let evictionInjected = false;
    let oracleRetired = false;
    let oracleForeground = true;
    let oracleHasPush = true;
    let oracleLockDetails = true;
    let oracleSourceLocked = false;
    let occSeq = 1;

    let truth = {
      kind: 'permission',
      id: 'ix-a',
      occurrence: '2026-12-28T17:00:01Z',
      serverAllowBlocked: false,
      serverSnake: false,
      cachedPayload: false,
      localRequiresReview: false,
      localCardRequiresReview: false,
      localSenderOptions: false,
      localUnverifiedCached: false,
      localOccurrenceMismatch: false,
      source: 'hub'
    };

    const oracleExpectsBlocked = () =>
      truth.serverAllowBlocked ||
      truth.cachedPayload ||
      truth.localRequiresReview ||
      truth.localCardRequiresReview ||
      truth.localSenderOptions ||
      truth.localUnverifiedCached ||
      truth.localOccurrenceMismatch;

    const assertPublishedInvariants = (method, view, ctxLabel) => {
      if (view.id !== FLEET_LIVE_VIEW_ID || method === 'stop') return;
      if (oracleRetired) {
        oracleViolations.push(`seed=${seed} (${ctxLabel}): retired background fleet resurrected via ${method}`);
        return;
      }
      const params = view.liveViewData?.primary?.layoutData?.abilityParameters || {};
      const disclosed = oracleLockDetails && !oracleSourceLocked;
      if (!disclosed) {
        if (params.itemAction0 || params.itemInteraction0 || params.itemCreatedAt0 || params.itemAllowBlocked0) {
          oracleViolations.push(`seed=${seed} (${ctxLabel}): lock-redacted fleet leaked item metadata`);
        }
        return;
      }
      if (params.phase !== 'needsYou') return;
      const expectBlocked = oracleExpectsBlocked();
      const cardInfo = ability.onRender(params);
      const page = loadLiveViewCardPageRuntime(cardInfo.storage);
      const pageAction = page.resolvedFleetItemAction(
        page.itemKind0, page.itemInteraction0, page.itemCreatedAt0, page.itemAllowBlocked0, page.itemAction0
      );

      if (expectBlocked) {
        if (params.itemAction0 === 'permissionAllowDeny' || params.itemAction0 === 'planViewApprove') {
          oracleViolations.push(`seed=${seed} (${ctxLabel}): quick Allow/Approve leaked in LiveView params (${params.itemAction0})`);
        }
        if (pageAction === 'permissionAllowDeny' || pageAction === 'planViewApprove') {
          oracleViolations.push(`seed=${seed} (${ctxLabel}): quick Allow/Approve leaked in LiveViewCardPage (${pageAction})`);
        }
        if (truth.kind === 'permission') {
          if (params.itemAction0 !== 'permissionDenyOnly' || pageAction !== 'permissionDenyOnly') {
            oracleViolations.push(`seed=${seed} (${ctxLabel}): blocked permission lost permissionDenyOnly (params=${params.itemAction0}, page=${pageAction})`);
          }
          if (params.itemInteraction0 !== truth.id || params.itemCreatedAt0 !== truth.occurrence) {
            oracleViolations.push(`seed=${seed} (${ctxLabel}): blocked permission lost interaction/occurrence (${params.itemInteraction0}/${params.itemCreatedAt0})`);
          } else {
            metrics.denyPreservedWithOccurrence++;
          }
        } else if (truth.kind === 'plan') {
          if (params.itemAction0 !== '' || pageAction !== null) {
            oracleViolations.push(`seed=${seed} (${ctxLabel}): blocked plan must yield null action (params=${params.itemAction0}, page=${pageAction})`);
          } else {
            metrics.planBlocked++;
          }
        }
        if (truth.serverAllowBlocked) metrics.serverBlocked++;
        if (truth.localRequiresReview || truth.localCardRequiresReview || truth.localSenderOptions) metrics.localOverlayBlocked++;
        if (truth.cachedPayload || truth.localUnverifiedCached || truth.localOccurrenceMismatch) metrics.unverifiedFailClosed++;
      } else {
        const expected = truth.kind === 'permission' ? 'permissionAllowDeny' : 'planViewApprove';
        if (params.itemAction0 !== expected || pageAction !== expected) {
          oracleViolations.push(`seed=${seed} (${ctxLabel}): safe ${truth.kind} expected ${expected}, got params=${params.itemAction0} page=${pageAction}`);
        } else {
          metrics.safeAllowed++;
        }
      }
    };

    let currentLabel = 'init';
    kit.submit = async (method, view) => {
      if (method === 'update' && evictNext && view.id === FLEET_LIVE_VIEW_ID) {
        evictNext = false;
        evictionInjected = true;
        shown.delete(view.id);
        throw Object.assign(new Error('system evicted'), { code: 1003500009 });
      }
      if (method === 'update' && !shown.has(view.id)) {
        throw Object.assign(new Error('expired'), { code: 1003500009 });
      }
      if (method === 'start' && shown.has(view.id)) {
        throw Object.assign(new Error('exists'), { code: 1003500006 });
      }
      if (method === 'stop') {
        shown.delete(view.id);
      } else {
        assertPublishedInvariants(method, view, currentLabel);
        shown.set(view.id, view);
      }
      return { resultCode: 0 };
    };

    const buildModel = () => {
      const decPayload = {
        id: truth.id,
        manager: 'personal',
        machine_id: 'm1',
        session_id: 's1',
        kind: truth.kind,
        status: 'open',
        tool_name: 'Bash',
        created_at: truth.localOccurrenceMismatch ? '2026-12-28T17:59:59Z' : truth.occurrence
      };
      if (truth.localRequiresReview) decPayload.requires_review = true;
      if (truth.localCardRequiresReview) decPayload.card = { requires_review: true };
      if (truth.localSenderOptions) decPayload.sender_options = [{ id: 's-1', label: 'Work' }];
      if (truth.localUnverifiedCached) {
        decPayload.cached = true;
        decPayload.requires_review = false;
      }
      const dec = makeDecision(decPayload);
      const pendingIx = {
        id: truth.id,
        kind: truth.kind,
        created_at: truth.occurrence
      };
      if (truth.serverAllowBlocked) {
        if (truth.serverSnake) pendingIx.allow_blocked = true;
        else pendingIx.allowBlocked = true;
      }
      if (truth.cachedPayload) {
        pendingIx.cached = true;
        pendingIx.allowBlocked = false;
      }
      const row = ResourceRow.from({
        id: 's1',
        machine_id: 'm1',
        session_id: 's1',
        manager: 'personal',
        state: 'needs_you',
        title: `Task ${occSeq}`,
        updated_at: truth.occurrence,
        pending_interaction: pendingIx
      }, 'session');
      return {
        profile: { id: 'hub-1', manager: 'personal' },
        directoryReady: false,
        sessions: [row],
        directorySessions: [],
        pendingDecisions: [dec],
        decision: dec,
        machineName: (id) => id,
        assistantReplyWorking: () => false
      };
    };

    const publishHubEvent = async (nowMs) => {
      const itemWire = {
        id: 'm1/s1',
        title: `Task ${occSeq}`,
        kind: truth.kind,
        detail: `Action ${occSeq}`,
        interaction: truth.id
      };
      if (truth.serverSnake) {
        itemWire.interaction_created_at = truth.occurrence;
        if (truth.serverAllowBlocked) itemWire.allow_blocked = true;
      } else {
        itemWire.interactionCreatedAt = truth.occurrence;
        if (truth.serverAllowBlocked) itemWire.allowBlocked = true;
      }
      if (truth.cachedPayload && !truth.serverAllowBlocked) {
        itemWire.allowBlocked = false;
        itemWire.requires_review = false;
      }
      const payload = {
        locked: oracleSourceLocked,
        cached: truth.cachedPayload,
        fleet: {
          phase: 'needsYou',
          needsYou: 1,
          items: [itemWire]
        }
      };
      truth.source = 'hub';
      const hadBefore = shown.has(FLEET_LIVE_VIEW_ID);
      await live.receiveFleetEvent(buildModel(), payload, nowMs);
      if (oracleRetired && !hadBefore && !shown.has(FLEET_LIVE_VIEW_ID)) {
        metrics.retiredBlockedPublishes++;
      }
    };

    let nowMs = START + seed * 100_000;
    currentLabel = 'initial-hub';
    await publishHubEvent(nowMs);

    for (let step = 0; step < 34; step++) {
      nowMs += 1000;
      const r = rng();
      if (r < 0.28) {
        occSeq++;
        truth.kind = rng() < 0.65 ? 'permission' : 'plan';
        truth.occurrence = `2026-12-28T17:${String(Math.floor(occSeq / 60)).padStart(2, '0')}:${String(occSeq % 60).padStart(2, '0')}Z`;
        truth.serverAllowBlocked = rng() < 0.30;
        truth.serverSnake = rng() < 0.50;
        truth.cachedPayload = rng() < 0.14;
        truth.localRequiresReview = rng() < 0.25;
        truth.localCardRequiresReview = rng() < 0.15;
        truth.localSenderOptions = rng() < 0.12;
        truth.localUnverifiedCached = rng() < 0.14;
        truth.localOccurrenceMismatch = rng() < 0.12;
        oracleSourceLocked = rng() < 0.15;
        currentLabel = `hub-step-${step}`;
        await publishHubEvent(nowMs);
      } else if (r < 0.44) {
        truth.source = 'catalog';
        currentLabel = `catalog-step-${step}`;
        await live.syncFromModel(buildModel(), nowMs);
      } else if (r < 0.58) {
        const nextDetails = !oracleLockDetails;
        const wasBlocked = oracleExpectsBlocked();
        oracleLockDetails = nextDetails;
        currentLabel = `lock-toggle-${step}-${nextDetails}`;
        await live.setLockDetails(nextDetails);
        if (nextDetails && !oracleSourceLocked && wasBlocked && !oracleRetired && live.currentState.items.length > 0) {
          if (live.currentState.items[0].allowBlocked !== true) {
            oracleViolations.push(`seed=${seed} (lock-toggle-${step}): allowBlocked lost after setLockDetails(true)`);
          } else {
            metrics.lockToggleRetainedOverlay++;
          }
        }
      } else if (r < 0.68) {
        // P1 #3: disable -> setLockDetails(true) -> re-enable MUST NEVER resurrect un-overlaid rawHubFleet!
        currentLabel = `disable-lock-reenable-${step}`;
        await live.setEnabled(false);
        oracleLockDetails = true;
        await live.setLockDetails(true);
        await live.setEnabled(true);
        if (shown.has(FLEET_LIVE_VIEW_ID) || live.active || live.currentState.phase !== 'none') {
          oracleViolations.push(`seed=${seed} (disable-lock-reenable-${step}): stale rawHubFleet resurrected after disable -> lockDetails -> re-enable`);
        } else {
          metrics.disableLockReenableSafe++;
        }
        if (!oracleForeground) oracleRetired = true;
      } else if (r < 0.80) {
        if (oracleForeground) {
          oracleForeground = false;
          oracleHasPush = rng() < 0.45;
          currentLabel = `bg-${step}-push-${oracleHasPush}`;
          live.setForeground(false, oracleHasPush, false);
          if (!oracleHasPush) {
            if (!shown.has(FLEET_LIVE_VIEW_ID)) {
              oracleRetired = true;
            } else {
              t.mock.timers.tick(LIVE_VIEW_BACKGROUND_GRACE_MS + 10);
              await nextTurn();
              oracleRetired = true;
            }
          }
        } else {
          oracleForeground = true;
          oracleRetired = false;
          currentLabel = `fg-${step}`;
          live.setForeground(true, true, false);
          await nextTurn();
        }
      } else if (r < 0.92) {
        // P1 #5: Verify ACTUAL foreground recovery vs background cleanup AFTER eviction (never count at injection!)
        if (shown.has(FLEET_LIVE_VIEW_ID) && !oracleRetired) {
          evictNext = true;
          evictionInjected = false;
          occSeq++;
          truth.occurrence = `2026-12-28T17:${String(Math.floor(occSeq / 60)).padStart(2, '0')}:${String(occSeq % 60).padStart(2, '0')}Z`;
          currentLabel = `evict-${step}-fg-${oracleForeground}`;
          await publishHubEvent(nowMs);
          if (evictionInjected) {
            if (oracleForeground) {
              if (!shown.has(FLEET_LIVE_VIEW_ID) || !live.active) {
                oracleViolations.push(`seed=${seed} (evict-${step}): foreground eviction failed to recover`);
              } else {
                metrics.systemEvictionForegroundRecovered++;
              }
            } else {
              if (shown.has(FLEET_LIVE_VIEW_ID) || live.active) {
                oracleViolations.push(`seed=${seed} (evict-${step}): background eviction resurrected LiveView`);
              } else {
                metrics.systemEvictionBackgroundCleaned++;
              }
            }
          }
        }
      } else {
        currentLabel = `stop-hub-${step}`;
        await live.stopNow('hub-1');
        if (!oracleForeground) oracleRetired = true;
      }
    }

    await live.setEnabled(false);
    t.mock.timers.reset();
  }

  assert.deepEqual(oracleViolations, [], '64-seed oracle detected invariant violations');
  assert.ok(metrics.serverBlocked > 0, `expected serverBlocked > 0, got ${metrics.serverBlocked}`);
  assert.ok(metrics.localOverlayBlocked > 0, `expected localOverlayBlocked > 0, got ${metrics.localOverlayBlocked}`);
  assert.ok(metrics.planBlocked > 0, `expected planBlocked > 0, got ${metrics.planBlocked}`);
  assert.ok(metrics.denyPreservedWithOccurrence > 0, `expected denyPreservedWithOccurrence > 0, got ${metrics.denyPreservedWithOccurrence}`);
  assert.ok(metrics.unverifiedFailClosed > 0, `expected unverifiedFailClosed > 0, got ${metrics.unverifiedFailClosed}`);
  assert.ok(metrics.lockToggleRetainedOverlay > 0, `expected lockToggleRetainedOverlay > 0, got ${metrics.lockToggleRetainedOverlay}`);
  assert.ok(metrics.disableLockReenableSafe > 0, `expected disableLockReenableSafe > 0, got ${metrics.disableLockReenableSafe}`);
  assert.ok(metrics.retiredBlockedPublishes > 0, `expected retiredBlockedPublishes > 0, got ${metrics.retiredBlockedPublishes}`);
  assert.ok(metrics.systemEvictionForegroundRecovered > 0, `expected systemEvictionForegroundRecovered > 0, got ${metrics.systemEvictionForegroundRecovered}`);
  assert.ok(metrics.systemEvictionBackgroundCleaned > 0, `expected systemEvictionBackgroundCleaned > 0, got ${metrics.systemEvictionBackgroundCleaned}`);
  assert.ok(metrics.safeAllowed > 0, `expected safeAllowed > 0, got ${metrics.safeAllowed}`);
});

test('P2 #48471 sanitizeFleetInteractionId accepts opaque IDs with spaces and >128 chars while rejecting blank, control, bidi, oversize, and sensitive values', () => {
  // Valid opaque server InteractionIDs including spaces ("card 1") and >128 chars
  assert.equal(sanitizeFleetInteractionId('card 1'), 'card 1');
  assert.equal(sanitizeFleetInteractionId('  card 1  '), 'card 1');
  const longOpaque = 'interaction-' + 'x'.repeat(188); // 200 chars (>128)
  assert.equal(longOpaque.length, 200);
  assert.equal(sanitizeFleetInteractionId(longOpaque), longOpaque);
  const maxOpaque = 'id-' + 'a'.repeat(509); // exact 512-char IPC safety cap
  assert.equal(maxOpaque.length, 512);
  assert.equal(sanitizeFleetInteractionId(maxOpaque), maxOpaque);
  assert.equal(sanitizeFleetInteractionId('a'.repeat(513)), '', 'over 512-char IPC safety cap must be rejected');

  // Blank / whitespace-only
  assert.equal(sanitizeFleetInteractionId(''), '');
  assert.equal(sanitizeFleetInteractionId('   \t  '), '');

  // Control characters & invisible bidi injection (checked BEFORE trimming!)
  assert.equal(sanitizeFleetInteractionId('card\n1'), '');
  assert.equal(sanitizeFleetInteractionId('card\r1'), '');
  assert.equal(sanitizeFleetInteractionId('card\t1'), '');
  assert.equal(sanitizeFleetInteractionId('\tcard 1\n'), '', 'leading/trailing control chars must be rejected before trim');
  assert.equal(sanitizeFleetInteractionId('\ncard 1'), '');
  assert.equal(sanitizeFleetInteractionId('card 1\r'), '');
  assert.equal(sanitizeFleetInteractionId('card\x001'), '');
  assert.equal(sanitizeFleetInteractionId('card\x1f1'), '');
  assert.equal(sanitizeFleetInteractionId('card\x7f1'), '');
  assert.equal(sanitizeFleetInteractionId('\u061ccard 1'), '', 'Arabic Letter Mark U+061C must be rejected');
  assert.equal(sanitizeFleetInteractionId('card\u061c1'), '');
  assert.equal(sanitizeFleetInteractionId('\u202ecard 1'), '');

  // Sensitive patterns
  assert.equal(sanitizeFleetInteractionId('Bearer sk-secret-1234567890'), '');
  assert.equal(sanitizeFleetInteractionId('password=hunter2'), '');
  assert.equal(sanitizeFleetInteractionId('ssh root@prod.example.com'), '');

  // End-to-end through buildCustomLiveViewParams and PersonaLiveViewCardAbility.onRender
  const state = {
    phase: 'needsYou',
    needsYou: 2,
    working: 0,
    unread: 0,
    workingSince: 0,
    assistant: false,
    details: true,
    stats: undefined,
    items: [
      { id: 'm1/s1', title: 'Card Space', place: 'Repo', kind: 'permission', detail: 'Run build', interaction: 'card 1', interactionCreatedAt: '2026-12-28T18:00:00Z', allowBlocked: false, since: 0, background: false, progress: undefined },
      { id: 'm1/s2', title: 'Card Long', place: 'Repo', kind: 'plan', detail: 'Apply plan', interaction: longOpaque, interactionCreatedAt: '2026-12-28T18:00:01Z', allowBlocked: false, since: 0, background: false, progress: undefined }
    ]
  };
  const params = buildCustomLiveViewParams(state, 'Needs you', '2 waiting', STRINGS);
  assert.equal(params.itemInteraction0, 'card 1');
  assert.equal(params.itemAction0, 'permissionAllowDeny');
  assert.equal(params.itemInteraction1, longOpaque);
  assert.equal(params.itemAction1, 'planViewApprove');

  const cardAbility = new PersonaLiveViewCardAbility();
  const card = cardAbility.onRender(params);
  assert.equal(card.storage.get('itemInteraction0'), 'card 1');
  assert.equal(card.storage.get('itemAction0'), 'permissionAllowDeny');
  assert.equal(card.storage.get('itemInteraction1'), longOpaque);
  assert.equal(card.storage.get('itemAction1'), 'planViewApprove');

  // End-to-end through upstream ingestion paths (decodeFleetState & deriveFleetFromSessions -> buildCustomLiveViewParams):
  // raw untrimmed "\tcard 1\n" and "\u061ccard 1" MUST be rejected before trimming and yield NO actionable params,
  // while valid opaque "card 1" flows cleanly end-to-end!
  const decoded = decodeFleetState({
    phase: 'needsYou',
    needsYou: 3,
    items: [
      { id: 'm1/s1', title: 'TabNewline', kind: 'permission', detail: 'Run', interaction: '\tcard 1\n', interactionCreatedAt: '2026-12-28T18:00:00Z', allowBlocked: false },
      { id: 'm1/s2', title: 'ArabicBidi', kind: 'plan', detail: 'Apply', interaction: '\u061ccard 1', interactionCreatedAt: '2026-12-28T18:00:01Z', allowBlocked: false },
      { id: 'm1/s3', title: 'ValidSpace', kind: 'permission', detail: 'Build', interaction: 'card 1', interactionCreatedAt: '2026-12-28T18:00:02Z', allowBlocked: false }
    ]
  }, true);
  assert.equal(decoded.items[0].interaction, '');
  assert.equal(decoded.items[1].interaction, '');
  assert.equal(decoded.items[2].interaction, 'card 1');
  const decodedParams = buildCustomLiveViewParams(decoded, 'Needs you', '3 waiting', STRINGS);
  assert.equal(decodedParams.itemInteraction0, '');
  assert.equal(decodedParams.itemAction0, '');
  assert.equal(decodedParams.itemInteraction1, '');
  assert.equal(decodedParams.itemAction1, '');
  assert.equal(decodedParams.itemInteraction2, 'card 1');
  assert.equal(decodedParams.itemAction2, 'permissionAllowDeny');

  const derived = deriveFleetFromSessions([
    { machine: 'm1', session: 's1', title: 'TabNewline', place: 'Repo', state: 'needs_you', detail: 'Run', updatedAtSec: 100, startedAtSec: 90, muted: false, backgroundWorking: false, backgroundDetail: '', progressDone: 0, progressStarted: 0, interactionKind: 'permission', interactionId: '\tcard 1\n', interactionCreatedAt: '2026-12-28T18:00:00Z', allowBlocked: false },
    { machine: 'm1', session: 's2', title: 'ArabicBidi', place: 'Repo', state: 'needs_you', detail: 'Apply', updatedAtSec: 101, startedAtSec: 91, muted: false, backgroundWorking: false, backgroundDetail: '', progressDone: 0, progressStarted: 0, interactionKind: 'plan', interactionId: '\u061ccard 1', interactionCreatedAt: '2026-12-28T18:00:01Z', allowBlocked: false },
    { machine: 'm1', session: 's3', title: 'ValidSpace', place: 'Repo', state: 'needs_you', detail: 'Build', updatedAtSec: 102, startedAtSec: 92, muted: false, backgroundWorking: false, backgroundDetail: '', progressDone: 0, progressStarted: 0, interactionKind: 'permission', interactionId: 'card 1', interactionCreatedAt: '2026-12-28T18:00:02Z', allowBlocked: false }
  ], true);
  assert.equal(derived.items[0].interaction, '');
  assert.equal(derived.items[1].interaction, '');
  assert.equal(derived.items[2].interaction, 'card 1');
  const derivedParams = buildCustomLiveViewParams(derived, 'Needs you', '3 waiting', STRINGS);
  assert.equal(derivedParams.itemInteraction0, '');
  assert.equal(derivedParams.itemAction0, '');
  assert.equal(derivedParams.itemInteraction1, '');
  assert.equal(derivedParams.itemAction1, '');
  assert.equal(derivedParams.itemInteraction2, 'card 1');
  assert.equal(derivedParams.itemAction2, 'permissionAllowDeny');
});
