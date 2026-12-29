import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const notifyState = {
  granted: true,
  published: [],
  wants: [],
  cancelledIds: []
};
globalThis.__w31NotifyState = notifyState;

const stubs = new Map([
  ['@kit.AbilityKit', `
    const s = globalThis.__w31NotifyState;
    export const common = {};
    export const bundleManager = {
      BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
      getBundleInfoForSelfSync: () => ({ name: 'com.nwverse.persona.test' })
    };
    export const wantAgent = {
      OperationType: { START_ABILITY: 0 },
      WantAgentFlags: { UPDATE_PRESENT_FLAG: 0 },
      getWantAgent: async (info) => { s.wants.push(info); return info; }
    };
  `],
  ['@kit.NotificationKit', `
    const s = globalThis.__w31NotifyState;
    export const notificationManager = {
      isNotificationEnabled: async () => s.granted,
      requestEnableNotification: async () => {},
      cancelAll: async () => { s.published = []; },
      cancel: async (id) => { s.cancelledIds.push(id); },
      getActiveNotifications: async () => s.published,
      publish: async (req) => { s.published.push(req); },
      SlotType: { SOCIAL_COMMUNICATION: 1 },
      ContentType: { NOTIFICATION_CONTENT_BASIC_TEXT: 0 }
    };
  `],
  ['@kit.PushKit', `
    export class RemoteNotificationExtensionAbility {}
    export const pushService = {};
  `],
  ['@kit.ArkTS', `
    export const util = { generateRandomUUID: () => 'op-w31-uuid-1' };
  `],
  ['@kit.BasicServicesKit', `
    export const screenLock = { isLocked: async () => false };
  `],
  ['@kit.LocalizationKit', `
    export const i18n = { System: { getSystemLanguage: () => 'en-US' } };
  `],
  ['w31:strings', `export const tr = (k) => k;`],
  ['w31:transport', `
    export class HttpFailure extends Error {
      constructor(status = 0, code = 'request_failed', resultUnknown = false, resultPending = false, userMessage = '', requestId = '', todoId = '', todoTitle = '', todoUrl = '', rawBody = '') {
        super(code);
        this.status = status;
        this.code = code;
        this.resultUnknown = resultUnknown;
        this.resultPending = resultPending;
        this.userMessage = userMessage;
        this.rawBody = rawBody;
      }
    }
    export class EndpointConfig { constructor() {} }
    export class HubTransport { close() {} }
  `],
  ['w31:local', `export class LocalStore { async open() {} async close() {} }`],
  ['w31:vault', `export class CredentialVault {}`],
  ['w31:pairing', `export class Pairing {}`],
  ['w31:launches', `export const loadAgentSetups = async () => []; export class RecentAgentSetup {}`],
  ['w31:intake', `export const intakeAmount = () => undefined; export const intakeRoute = '/intake';`],
  ['w31:hub-repo', `export const segment = encodeURIComponent; export class HubRepository {}`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'w31-stub:' + specifier, shortCircuit: true };
    }
    const parent = context.parentURL || '';
    if (specifier === '../design/Strings') return { url: 'w31-stub:w31:strings', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'w31-stub:w31:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w31-stub:w31:local', shortCircuit: true };
    if (specifier === '../platform/CredentialVault') return { url: 'w31-stub:w31:vault', shortCircuit: true };
    if (specifier === '../platform/Pairing') return { url: 'w31-stub:w31:pairing', shortCircuit: true };
    if (specifier === '../models/AgentLaunchChoices') return { url: 'w31-stub:w31:launches', shortCircuit: true };
    if (specifier === '../models/HealthIntake') return { url: 'w31-stub:w31:intake', shortCircuit: true };
    if (parent.endsWith('/ClientInteractionController.ets') && specifier === './HubRepository') {
      return { url: 'w31-stub:w31:hub-repo', shortCircuit: true };
    }
    if ((parent.endsWith('.ets') || parent.endsWith('.ts')) && specifier.startsWith('.')) {
      if (specifier.endsWith('.ts') || specifier.endsWith('.ets')) {
        return { url: new URL(specifier, parent).href, shortCircuit: true };
      }
      const tsUrl = new URL(specifier + '.ts', parent);
      if (existsSync(tsUrl)) return { url: tsUrl.href, shortCircuit: true };
      const etsUrl = new URL(specifier + '.ets', parent);
      if (existsSync(etsUrl)) return { url: etsUrl.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('w31-stub:')) {
      return { format: 'module', shortCircuit: true, source: stubs.get(url.slice('w31-stub:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const mainDir = new URL('../entry/src/main/', import.meta.url);
const readMain = (rel) => readFileSync(new URL(rel, mainDir), 'utf8');

const ExecutionPermission = await import('../entry/src/main/ets/core/ExecutionPermission.ts');
const ScreenNoticeMod = await import('../entry/src/main/ets/core/ScreenNotice.ts');
const QuickApprovalMod = await import('../entry/src/main/ets/core/QuickApprovalGuard.ts');
const XiaoYiCardState = await import('../entry/src/main/ets/core/XiaoYiInteractiveCardState.ts');
const XiaoYiActions = await import('../entry/src/main/ets/core/XiaoYiActions.ts');
const AgentCardPayload = await import('../entry/src/main/ets/core/AgentCardPayload.ts');
const InteractionDecision = await import('../entry/src/main/ets/models/InteractionDecision.ets');
const { AgentDecisionCard, AgentDecisionQueue } = await import('../entry/src/main/ets/models/AgentDecisionQueue.ets');
const { ClientInteractionController } = await import('../entry/src/main/ets/models/ClientInteractionController.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HeadlessHubService, HeadlessHubFailure } = await import('../entry/src/main/ets/xiaoyi/HeadlessHubService.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { NativeNotifications } = await import('../entry/src/main/ets/platform/NativeNotifications.ets');
const { default: PersonaRemoteNotificationAbility } = await import('../entry/src/main/ets/push/PersonaRemoteNotificationAbility.ets');

// ============================================================================
// Deliverable 1: Plan Cards & Decision Offers Launch Failure Diagnostics (#46863)
// ============================================================================

test('D1 (#46863): unverifiedPlanCopy exposes trimmed unverified_detail for launch_failed and omits blank detail', () => {
  const withDetail = ExecutionPermission.parseTaskPermissionPreview({
    requested: 'auto',
    effective: 'default',
    source: 'agent',
    revision: 'rev-1',
    machine: 'studio-mac',
    launcher: 'claude',
    reason: 'unverified',
    unverified_cause: 'launch_failed',
    unverified_detail: '  model "opus-99" not installed on studio-mac  '
  });
  assert.deepEqual(ExecutionPermission.unverifiedPlanCopy(withDetail), {
    why: 'perm_launch_failed',
    next: 'perm_launch_failed_next',
    detail: 'model "opus-99" not installed on studio-mac'
  });

  const withoutDetail = ExecutionPermission.parseTaskPermissionPreview({
    requested: 'auto',
    effective: 'default',
    source: 'agent',
    revision: 'rev-2',
    machine: 'studio-mac',
    reason: 'unverified',
    unverified_cause: 'launch_failed',
    unverified_detail: '   '
  });
  const copy = ExecutionPermission.unverifiedPlanCopy(withoutDetail);
  assert.deepEqual(copy, {
    why: 'perm_launch_failed',
    next: 'perm_launch_failed_next'
  });
  assert.equal(Object.hasOwn(copy, 'detail'), false);
});

test('D1 (#46863): formatPermissionGuidanceText substitutes {name}, {machine}, and {launcher} without placeholder leaks', () => {
  const launchFailedEn = 'Couldn’t verify this task’s launch settings on {name}.';
  const rendered = ExecutionPermission.formatPermissionGuidanceText(launchFailedEn, 'Mac Studio', 'claude');
  assert.equal(rendered, 'Couldn’t verify this task’s launch settings on Mac Studio.');
  assert.ok(!rendered.includes('{name}'));

  const offlineEn = '{machine} isn’t connected right now.';
  assert.equal(
    ExecutionPermission.formatPermissionGuidanceText(offlineEn, 'MacBook Pro', ''),
    'MacBook Pro isn’t connected right now.'
  );

  const unknownAgent = 'Persona can’t tell which Agent “{launcher}” starts.';
  assert.equal(
    ExecutionPermission.formatPermissionGuidanceText(unknownAgent, 'Mac', 'custom-$&-cli'),
    'Persona can’t tell which Agent “custom-$&-cli” starts.'
  );

  // Verify AssistantPlanCard substitutes {name} and renders unverified_detail with exact id
  const planCardSrc = readMain('ets/components/AssistantPlanCard.ets');
  assert.match(planCardSrc, /formatPermissionGuidanceText\(/);
  assert.match(planCardSrc, /\.id\('plan\.task\.permission\.unverified_detail'\)/);
});

test('D1 (#46863): parseExecutionPermission preserves unverified_cause and unverifiedOfferCopy maps all 6 causes + fallback', () => {
  const cases = [
    ['launch_failed', '', 'perm_launch_failed', 'perm_offer_launch_failed_next'],
    ['computer_offline', '', 'perm_computer_offline', 'perm_offer_offline_next'],
    ['agent_unknown', 'wrapper', 'perm_agent_unknown_named', 'perm_offer_agent_unknown_next'],
    ['agent_unknown', '', 'perm_agent_unknown', 'perm_offer_agent_unknown_next'],
    ['agent_settings', '', 'perm_offer_agent_settings', 'perm_offer_new_task_next'],
    ['target_unresolved', '', 'perm_target_unresolved', 'perm_offer_target_next'],
    ['card_outdated', '', 'perm_offer_outdated', 'perm_offer_outdated_next'],
    ['future_unknown_cause', '', 'perm_reason_unverified', 'perm_offer_unverified_next'],
    ['', '', 'perm_reason_unverified', 'perm_offer_unverified_next']
  ];

  for (const [cause, launcher, expectedWhy, expectedNext] of cases) {
    const offer = ExecutionPermission.parseExecutionPermission({
      revision: 'r1',
      mode: 'auto',
      source: 'agent',
      machine: 'mac-studio',
      launcher,
      reason: 'unverified',
      ...(cause ? { unverified_cause: cause } : {})
    });
    assert.ok(offer);
    assert.equal(offer.unverifiedCause, cause || undefined);
    const choice = ExecutionPermission.resolveExecutionChoice(offer, 'Mac Studio', '');
    assert.equal(choice.isBlocked, true);
    assert.equal(choice.unverifiedCause, cause || undefined);
    assert.deepEqual(ExecutionPermission.unverifiedOfferCopy(offer), {
      why: expectedWhy,
      next: expectedNext
    });
  }

  // Verify both AssistantCards.ets and CoreTasksView.ets wire offer unverified diagnostics
  const assistantCardsSrc = readMain('ets/components/AssistantCards.ets');
  const coreTasksSrc = readMain('ets/components/CoreTasksView.ets');
  assert.match(assistantCardsSrc, /collectBlockedOfferGuidance\(/);
  assert.match(coreTasksSrc, /unverifiedOfferCopy\(/);
});

// ============================================================================
// Deliverable 2: Generic Screen Permission Cards — 1s Countdown + Warning (#44307)
// ============================================================================

test('D2 (#44307): parseMeaningfulDeadlineMs strictly rejects empty, unparseable, rollover, and < 2000-01-01 timestamps', () => {
  const invalidValues = [
    undefined,
    null,
    '',
    '   ',
    0,
    12345,
    '12345',
    'not-a-timestamp',
    '1970-01-01T00:00:00Z',
    '1999-12-31T23:59:59Z',
    '1999-12-31T23:59:59.999Z',
    '0001-01-01T00:00:00Z',
    '2026-02-31T12:00:00Z',
    '2026-13-01T00:00:00Z',
    '2026-05-01T25:00:00Z',
    '2026-05-01'
  ];
  for (const bad of invalidValues) {
    assert.equal(ScreenNoticeMod.parseMeaningfulDeadlineMs(bad), undefined, `expected invalid: ${String(bad)}`);
  }

  const boundary = ScreenNoticeMod.parseMeaningfulDeadlineMs('2000-01-01T00:00:00Z');
  assert.equal(boundary, Date.UTC(2000, 0, 1));

  const valid = ScreenNoticeMod.parseMeaningfulDeadlineMs('2026-12-28T16:30:00Z');
  assert.equal(valid, Date.UTC(2026, 11, 28, 16, 30, 0));

  const withOffset = ScreenNoticeMod.parseMeaningfulDeadlineMs('2026-12-28T18:30:00+02:00');
  assert.equal(withOffset, Date.UTC(2026, 11, 28, 16, 30, 0));
});

test('D2 (#44307): parseScreenNotice returns null on plain/invalid dialogs (0 layout spacing) and parses delete/generic warnings & countdowns', () => {
  assert.equal(ScreenNoticeMod.parseScreenNotice(null), null);
  assert.equal(ScreenNoticeMod.parseScreenNotice({}), null);
  assert.equal(
    ScreenNoticeMod.parseScreenNotice({ warning: '   ', deadline: 'Denied in 1m', deadline_at: '1970-01-01T00:00:00Z' }),
    null
  );
  assert.equal(
    ScreenNoticeMod.parseScreenNotice({ warning: '', risk: 'delete', deadline_at: 'garbage' }),
    null
  );

  // Delete warning + auto-deny countdown
  const delNotice = ScreenNoticeMod.parseScreenNotice({
    warning: '  rm -rf ./tmp may remove files  ',
    risk: 'delete',
    deadline: 'Auto-denies in 1m 44s',
    deadline_action: 'deny',
    deadline_at: '2026-12-28T17:01:44Z'
  });
  assert.ok(delNotice);
  assert.equal(ScreenNoticeMod.screenNoticeRiskLineKey(delNotice), 'screen_warning_delete_files');
  assert.equal(
    ScreenNoticeMod.screenNoticeOriginalText(delNotice),
    'rm -rf ./tmp may remove files\nAuto-denies in 1m 44s'
  );
  const now = Date.UTC(2026, 11, 28, 17, 0, 0);
  assert.deepEqual(ScreenNoticeMod.formatScreenCountdown(delNotice, now), {
    expired: false,
    remainingSeconds: 104,
    formattedTime: '1:44',
    key: 'screen_countdown_deny'
  });
  assert.deepEqual(ScreenNoticeMod.formatScreenCountdown(delNotice, Date.UTC(2026, 11, 28, 17, 1, 44)), {
    expired: true,
    remainingSeconds: 0,
    formattedTime: '0:00',
    key: 'screen_countdown_expired_deny'
  });

  // Generic warning + auto-allow countdown
  const allowNotice = ScreenNoticeMod.parseScreenNotice({
    warning: 'Command runs outside workspace',
    risk: 'other',
    deadline_action: 'allow',
    deadline_at: '2026-12-28T17:00:05Z'
  });
  assert.ok(allowNotice);
  assert.equal(ScreenNoticeMod.screenNoticeRiskLineKey(allowNotice), 'screen_warning_generic');
  assert.equal(ScreenNoticeMod.screenNoticeOriginalText(allowNotice), 'Command runs outside workspace');
  assert.deepEqual(ScreenNoticeMod.formatScreenCountdown(allowNotice, now), {
    expired: false,
    remainingSeconds: 5,
    formattedTime: '0:05',
    key: 'screen_countdown_allow'
  });
  assert.deepEqual(ScreenNoticeMod.formatScreenCountdown(allowNotice, Date.UTC(2026, 11, 28, 17, 0, 6)), {
    expired: true,
    remainingSeconds: 0,
    formattedTime: '0:00',
    key: 'screen_countdown_expired_allow'
  });

  // InteractionDecision.interactionScreenNotice decodes screen dialogs and returns null for non-screen or plain screen
  const plainScreen = InteractionDecision.decodeInteractionDecision({
    id: 'scr-plain',
    kind: 'screen',
    dialog: { question: 'Continue?', rev: '1', options: [{ key: '1', label: 'Yes' }] }
  });
  assert.equal(InteractionDecision.interactionScreenNotice(plainScreen), null);

  const warnedScreen = InteractionDecision.decodeInteractionDecision({
    id: 'scr-warn',
    kind: 'screen',
    dialog: {
      question: 'Run command?',
      rev: '2',
      warning: 'May delete files',
      risk: 'delete',
      deadline: 'Auto-denies in 10s',
      deadline_action: 'deny',
      deadline_at: '2026-12-28T17:00:10Z',
      options: [{ key: '1', label: 'Yes' }, { key: '2', label: 'No' }]
    }
  });
  const parsedFromDecision = InteractionDecision.interactionScreenNotice(warnedScreen);
  assert.ok(parsedFromDecision);
  assert.equal(parsedFromDecision.risk, 'delete');
  assert.equal(parsedFromDecision.deadlineAtMs, Date.UTC(2026, 11, 28, 17, 0, 10));
});

test('D2 (#44307): ScreenNoticeBody 1s timer cleans up on expiry, aboutToDisappear, and prop change; toggleExpanded() toggles original text', () => {
  const src = readMain('ets/components/ScreenNoticeBody.ets');
  assert.match(src, /private toggleExpanded\(\): void/);
  assert.match(src, /\.onClick\(\(\) => this\.toggleExpanded\(\)\)/);
  assert.match(src, /\.id\('interaction\.screen\.notice\.original'\)/);

  // Mount check in InteractionDecisionForm and CardDetailsSheet
  assert.match(readMain('ets/components/InteractionDecisionForm.ets'), /ScreenNoticeBody\(\{/);
  assert.match(readMain('ets/components/CardDetailsSheet.ets'), /ScreenNoticeBody\(\{/);

  // Extract real ScreenNoticeBody lifecycle methods and exercise 1s timer & cleanup deterministically
  const start = src.indexOf('export struct ScreenNoticeBody');
  const end = src.indexOf('  @Builder warningRow(');
  assert.ok(start >= 0 && end > start);
  const classBody = src
    .slice(start, end)
    .replace('export struct ScreenNoticeBody', 'class ScreenNoticeBodyHarness')
    .replace(/@(?:Param|Local)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  let fakeNow = Date.UTC(2026, 11, 28, 17, 0, 0);
  let nextTimerId = 1;
  const activeTimers = new Map();
  const clearCalls = [];

  const FakeDate = { now: () => fakeNow };
  const fakeSetInterval = (fn, ms) => {
    assert.equal(ms, 1000);
    const id = nextTimerId++;
    activeTimers.set(id, fn);
    return id;
  };
  const fakeClearInterval = (id) => {
    clearCalls.push(id);
    activeTimers.delete(id);
  };

  const ScreenNoticeBodyHarness = new Function(
    'Date',
    'setInterval',
    'clearInterval',
    'nativeEnvironment',
    'Haptics',
    'tr',
    'formatScreenCountdown',
    'screenNoticeOriginalText',
    'screenNoticeRiskLineKey',
    'shouldTickScreenCountdown',
    stripTypeScriptTypes(classBody + '\n}', { mode: 'transform' }) + '\nreturn ScreenNoticeBodyHarness;'
  )(
    FakeDate,
    fakeSetInterval,
    fakeClearInterval,
    { isCompactSlab: false, fontScale: 1 },
    { selection() {} },
    (k) => k,
    ScreenNoticeMod.formatScreenCountdown,
    ScreenNoticeMod.screenNoticeOriginalText,
    ScreenNoticeMod.screenNoticeRiskLineKey,
    ScreenNoticeMod.shouldTickScreenCountdown
  );

  const comp = new ScreenNoticeBodyHarness();
  comp.notice = ScreenNoticeMod.parseScreenNotice({
    warning: 'Will delete files',
    risk: 'delete',
    deadline: 'Denies in 2s',
    deadline_at: new Date(fakeNow + 2000).toISOString()
  });
  comp.requestKey = 'req-1';
  comp.aboutToAppear();
  assert.equal(activeTimers.size, 1, '1s interval starts when deadline is in the future');
  assert.equal(comp.countdownLabel(), 'screen_countdown_deny');

  // Toggle Show Original via toggleExpanded()
  assert.equal(comp.showsOriginal, false);
  comp.toggleExpanded();
  assert.equal(comp.showsOriginal, true);

  // Tick 1s -> 0:01, timer still active
  fakeNow += 1000;
  [...activeTimers.values()][0]();
  assert.equal(ScreenNoticeMod.formatScreenCountdown(comp.notice, comp.nowMs).formattedTime, '0:01');
  assert.equal(activeTimers.size, 1);

  // Tick 1s -> expired, timer auto-clears!
  fakeNow += 1000;
  [...activeTimers.values()][0]();
  assert.equal(comp.countdownLabel(), 'screen_countdown_expired_deny');
  assert.equal(activeTimers.size, 0, 'timer must clear immediately upon reaching expiry');

  // Prop change with a new future deadline resets showsOriginal and starts a new timer, then aboutToDisappear clears it
  comp.notice = ScreenNoticeMod.parseScreenNotice({
    warning: 'Another warning',
    deadline_at: new Date(fakeNow + 5000).toISOString()
  });
  comp.requestKey = 'req-2';
  comp.onNoticeChanged();
  assert.equal(comp.showsOriginal, false, 'prop change must collapse original text');
  assert.equal(activeTimers.size, 1);

  comp.aboutToDisappear();
  assert.equal(activeTimers.size, 0, 'aboutToDisappear must clear active 1s timer');
  assert.ok(clearCalls.length >= 2);
});

// ============================================================================
// Deliverable 3: requires_review Full-Card Gate & Live Revalidation (#44443/#44641)
// ============================================================================

test('D3 (#44443): QuickApprovalGuard detects both top-level and card.requires_review while preserving quick Deny', () => {
  assert.equal(QuickApprovalMod.payloadRequiresReview({ requires_review: true }), true);
  assert.equal(QuickApprovalMod.payloadRequiresReview({ card: { requires_review: true } }), true);
  assert.equal(QuickApprovalMod.payloadRequiresReview({ interaction: { card: { requires_review: true } } }), true);
  assert.equal(QuickApprovalMod.payloadRequiresReview({ data: { requires_review: true } }), true);
  assert.equal(QuickApprovalMod.payloadRequiresReview({ requires_review: false, card: { requires_review: false } }), false);
  assert.equal(QuickApprovalMod.payloadRequiresReview({}), false);

  assert.equal(QuickApprovalMod.isQuickApprovePayload({ allow: true }), true);
  assert.equal(QuickApprovalMod.isQuickApprovePayload({ approve: true, mode: 'acceptEdits' }), true);
  assert.equal(QuickApprovalMod.isQuickApprovePayload({ allow: false }), false);
  assert.equal(QuickApprovalMod.isQuickApprovePayload({ approve: false }), false);

  const flaggedCard = QuickApprovalMod.quickApprovalSnapshotFromWire({
    id: 'ix-rev-1',
    kind: 'permission',
    status: 'open',
    created_at: '2026-12-28T10:00:00Z',
    card: { requires_review: true }
  });
  assert.equal(flaggedCard.requiresReview, true);
  assert.equal(flaggedCard.requiresInput, true);
  assert.equal(flaggedCard.reviewStateEstablished, true);

  // Quick Approve blocked, Quick Deny preserved!
  assert.equal(
    QuickApprovalMod.canQuickAnswerCard('ix-rev-1', '2026-12-28T10:00:00Z', true, false, [flaggedCard]),
    false
  );
  assert.equal(
    QuickApprovalMod.canQuickAnswerCard('ix-rev-1', '2026-12-28T10:00:00Z', false, true, [flaggedCard]),
    true
  );

  // Occurrence mismatch blocks both Allow and Deny
  assert.equal(
    QuickApprovalMod.canQuickAnswerCard('ix-rev-1', '2026-12-28T09:00:00Z', false, false, [flaggedCard]),
    false
  );
});

test('D3 (#44443): InteractionDecision & AgentDecisionQueue gate quick Allow while keeping quick Deny on requires_review', async () => {
  const topLevel = InteractionDecision.decodeInteractionDecision({
    id: 'ix-top',
    kind: 'permission',
    tool_name: 'Bash',
    requires_review: true
  });
  const nestedCard = InteractionDecision.decodeInteractionDecision({
    id: 'ix-nested',
    kind: 'permission',
    tool_name: 'Bash',
    card: { requires_review: true }
  });
  const plain = InteractionDecision.decodeInteractionDecision({
    id: 'ix-plain',
    kind: 'permission',
    tool_name: 'Bash',
    requires_review: false
  });

  assert.equal(InteractionDecision.interactionRequiresFullCardReview(topLevel), true);
  assert.equal(InteractionDecision.interactionRequiresCardInput(topLevel), true);
  assert.equal(InteractionDecision.interactionRequiresFieldInput(topLevel), false);

  assert.equal(InteractionDecision.interactionRequiresFullCardReview(nestedCard), true);
  assert.equal(InteractionDecision.interactionRequiresCardInput(nestedCard), true);

  assert.equal(InteractionDecision.interactionRequiresFullCardReview(plain), false);
  assert.equal(InteractionDecision.interactionRequiresCardInput(plain), false);

  // AgentDecisionQueue: quickOptions keeps ['deny'] for requires_review permissions, blocks quick allow, allows deny & full-card fromCard=true
  const row = ResourceRow.from({ id: 's1', session_id: 's1', manager: 'assistant', machine_id: 'm1' }, 'session');
  row.group = 'hub-1';
  const writes = [];
  const serverRows = [
    { id: 'ix-top', machine_id: 'm1', session_id: 's1', kind: 'permission', tool_name: 'Bash', requires_review: true },
    { id: 'ix-nested', machine_id: 'm1', session_id: 's1', kind: 'permission', tool_name: 'Bash', card: { requires_review: true } }
  ];
  const repo = {
    async decisions() { return structuredClone(serverRows); },
    async resolve(request, action, values, op, admit, fromCard) {
      assert.equal(admit(), true);
      writes.push({ id: request.id, action, fromCard });
      return {};
    }
  };
  const owner = {
    connected: true,
    profile: { manager: 'assistant', id: 'hub-1' },
    connectionGeneration: () => 1,
    scope: () => 'hub-1',
    owns: (g, s) => g === 1 && s === 'hub-1',
    repo: () => repo,
    canApproveSession: () => true,
    operationBlocked: () => false
  };
  const root = {
    connectionGeneration: () => 1,
    scope: () => 'root',
    owns: (g, s) => g === 1 && s === 'root',
    directoryOwners: () => [owner],
    directoryOwnerFor: () => owner
  };

  const queue = new AgentDecisionQueue();
  await queue.reload(root);
  const cards = queue.forSession(root, row);
  assert.equal(cards.length, 2);
  assert.deepEqual(cards[0].quickOptions(), ['deny']);
  assert.deepEqual(cards[1].quickOptions(), ['deny']);

  // Attempting quick allow is blocked (even via answerForm with fromCard=false)
  await queue.answer(root, row, cards[0], 'allow', 'op-allow-1', () => true);
  await queue.answerForm(root, row, cards[0], 'allow', {}, 'op-allow-2', () => true, false);
  assert.equal(writes.length, 0);

  // Quick deny works on requires_review card!
  await queue.answer(root, row, cards[0], 'deny', 'op-deny-1', () => true);
  assert.deepEqual(writes, [{ id: 'ix-top', action: 'deny', fromCard: false }]);

  // Full-card approval (fromCard=true) works on requires_review card!
  await queue.reload(root);
  const nestedCardRow = queue.forSession(root, row).find((c) => c.request.id === 'ix-nested');
  await queue.answerForm(root, row, nestedCardRow, 'allow', {}, 'op-full-1', () => true, true);
  assert.deepEqual(writes[1], { id: 'ix-nested', action: 'allow', fromCard: true });
});

test('D3 (#44443): XiaoYiInteractiveCardState, XiaoYiActions, and AgentCardPage gate top-level & card.requires_review', () => {
  const evalTop = XiaoYiCardState.evaluateInteractiveApprovalSafety(
    { requires_review: true, summary: 'Run script' },
    'permission_diff',
    'dec-1',
    'permission',
    true
  );
  assert.deepEqual(evalTop, { canApproveInline: false, blockedReason: 'requires_review', requiresAppHandoff: true });

  const evalNested = XiaoYiCardState.evaluateInteractiveApprovalSafety(
    { card: { requires_review: true }, summary: 'Approve plan' },
    'plan',
    'dec-2',
    'plan',
    true
  );
  assert.deepEqual(evalNested, { canApproveInline: false, blockedReason: 'requires_review', requiresAppHandoff: true });

  const parsedCard = AgentCardPayload.parseAgentCardPayload({
    cardType: 'approval',
    decisionId: 'dec-3',
    decisionKind: 'permission',
    canApproveInline: true,
    card: { requires_review: true },
    summary: 'Delete temp folder'
  });
  assert.equal(parsedCard.canApproveInline, false);
  assert.equal(parsedCard.safetyReason, 'requires_review');
  assert.equal(parsedCard.requiresAppHandoff, true);

  // XiaoYiActions.parseXiaoYiInteraction & buildApprovalPayload
  const permIx = XiaoYiActions.parseXiaoYiInteraction({
    id: 'xy-1',
    kind: 'permission',
    card: { requires_review: true },
    summary: 'Run rm'
  });
  assert.equal(permIx.requiresAppReview, true);
  assert.deepEqual(XiaoYiActions.buildApprovalPayload(permIx), { kind: 'needs_screen', reason: 'requires_review' });

  const planIx = XiaoYiActions.parseXiaoYiInteraction({
    id: 'xy-2',
    kind: 'plan',
    requires_review: true,
    summary: 'Deploy release'
  });
  assert.equal(planIx.requiresAppReview, true);
  assert.deepEqual(XiaoYiActions.buildApprovalPayload(planIx), { kind: 'needs_screen', reason: 'requires_review' });

  // AgentCardPage renders safety notice on approvalBody with interaction_review_required_notice
  const pageSrc = readMain('ets/pages/AgentCardPage.ets');
  assert.match(pageSrc, /interaction_review_required_notice/);
  assert.match(pageSrc, /xiaoyi\.card\.approval\.safety_notice/);
});

test('D3 (#44641): HeadlessHubService.resolveDecision revalidates live GET /api/v1/interactions before quick Allow/Approve and preserves quick Deny', async () => {
  function makeHub(liveInteractions) {
    const svc = Object.create(HeadlessHubService.prototype);
    svc.isDeviceLocked = async () => false;
    svc.openConnection = async () => ({
      profile: { id: 'hub-1', manager: 'personal' },
      host: 'hub.test',
      transport: { close() {} }
    });
    const calls = [];
    svc.requestJson = async (_conn, path, method = 'GET', body) => {
      calls.push({ path, method, body });
      if (path === '/api/v1/interactions' && method === 'GET') {
        return { interactions: liveInteractions };
      }
      return { ok: true };
    };
    return { svc, calls };
  }

  // Case 1: Cached/launch-restored card tries to quick-Allow, live Hub has card.requires_review=true -> BLOCKED before POST!
  const occ = '2026-12-28T10:00:00Z';
  const blocked = makeHub([
    { id: 'dec-review', kind: 'permission', status: 'open', tool_name: 'Bash', created_at: occ, card: { requires_review: true } }
  ]);
  await assert.rejects(
    () => blocked.svc.resolveDecision('dec-review', { allow: true }, false, '', undefined, occ),
    (err) => err instanceof HeadlessHubFailure && err.code === 'xiaoyi_needs_screen'
  );
  assert.deepEqual(blocked.calls.map((c) => `${c.method} ${c.path}`), ['GET /api/v1/interactions']);

  // Case 2: Plan approve blocked when live Hub has top-level requires_review=true
  const blockedPlan = makeHub([
    { id: 'dec-plan', kind: 'plan', status: 'open', created_at: occ, requires_review: true }
  ]);
  await assert.rejects(
    () => blockedPlan.svc.resolveDecision('dec-plan', { approve: true, mode: 'acceptEdits' }, false, '', undefined, occ),
    (err) => err instanceof HeadlessHubFailure && err.code === 'xiaoyi_needs_screen'
  );
  assert.deepEqual(blockedPlan.calls.map((c) => `${c.method} ${c.path}`), ['GET /api/v1/interactions']);

  // Case 3: Quick Deny ({ allow: false }) skips GET /api/v1/interactions and resolves directly even on requires_review card!
  const quickDeny = makeHub([
    { id: 'dec-review', kind: 'permission', status: 'open', created_at: occ, requires_review: true }
  ]);
  await quickDeny.svc.resolveDecision('dec-review', { allow: false }, false, '', undefined, occ);
  assert.deepEqual(quickDeny.calls.map((c) => `${c.method} ${c.path}`), ['POST /api/v1/interactions/dec-review/resolve']);

  // Case 4: Live Hub confirms safe local-read permission (real Go omitempty omits requires_review) -> GET first, then POST resolves cleanly!
  const safe = makeHub([
    { id: 'dec-safe', kind: 'permission', status: 'open', tool_name: 'Bash', tool_input: { command: 'git status' }, created_at: occ }
  ]);
  await safe.svc.resolveDecision('dec-safe', { allow: true }, false, '', undefined, occ);
  assert.deepEqual(safe.calls.map((c) => `${c.method} ${c.path}`), [
    'GET /api/v1/interactions',
    'POST /api/v1/interactions/dec-safe/resolve'
  ]);
});

test('D3 (#44443/#44641): ClientInteractionController tracks live-observed decisions and revalidates launch-restored cache before quick Allow', async () => {
  const row = ResourceRow.from({ id: 's1', session_id: 's1', manager: 'personal', machine_id: 'm1' }, 'session');
  let liveHubRows = [];
  const resolveCalls = [];
  let decisionsCalls = 0;

  const repo = {
    async decisions() {
      decisionsCalls++;
      return structuredClone(liveHubRows);
    },
    async resolve(request, option, values, _op, admit, fromCard) {
      assert.equal(admit(), true);
      resolveCalls.push({ id: request.id, option, fromCard });
      return {};
    }
  };

  let pendingTarget = '';
  let attnRev = 0;
  let decSeq = 0;
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: 'personal' },
    rosterDefaultId: 'personal',
    features: [],
    selected: row,
    pendingDecisions: [],
    personaQuestions: [],
    decision: undefined,
    error: '',
    operationState: '',
    delegatedRevision: 0,
    pendingSignalsRev: 0,
    scope: () => 'hub-1/personal',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-1/personal',
    target: () => 'm1:s1',
    canApprove: () => true,
    operationBlocked: () => false,
    repo: () => repo,
    loadChat: async () => {}
  };

  const controller = new ClientInteractionController(model, {
    cachedSessionByMachineSession: () => row,
    conversationBySession: () => undefined,
    capabilities: () => ({ canSend: true, canApprove: true }),
    repository: () => repo,
    attentionReadRevision: () => attnRev,
    setAttentionReadRevision: (v) => { attnRev = v; },
    setAttentionCards: () => {},
    setAttentionOwner: () => {},
    setRawPendingInteractions: () => {},
    setRawPendingInteractionsLoaded: () => {},
    refreshMainBackgroundProjection: () => {},
    notifyStatusHooks: () => {},
    decisionRefreshSequence: () => decSeq,
    setDecisionRefreshSequence: (v) => { decSeq = v; },
    pendingDecisionTarget: () => pendingTarget,
    setPendingDecisionTarget: (v) => { pendingTarget = v; },
    setDecisionReadyTarget: () => {},
    transcript: () => undefined,
    publishMessages: () => {},
    failure: () => {},
    queueRefresh: () => {},
    demoRepository: () => undefined,
    refreshDemo: () => {}
  });

  // Simulate a launch-restored stale cached decision (NOT yet live-observed, missing requires_review)
  const cachedStale = InteractionDecision.decodeInteractionDecision({
    id: 'ix-cached',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Bash',
    created_at: '2026-12-28T11:00:00Z'
  });
  model.decision = cachedStale;
  assert.equal(controller.isLiveObservedDecision(cachedStale), false);

  // Live Hub actually has card.requires_review=true for ix-cached -> quick Allow MUST revalidate and BLOCK!
  liveHubRows = [{
    id: 'ix-cached',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Bash',
    created_at: '2026-12-28T11:00:00Z',
    card: { requires_review: true }
  }];
  await controller.answer('allow', {}, cachedStale, () => true, false);
  assert.equal(decisionsCalls, 1, 'must fetch live /api/v1/interactions for launch-restored cached card');
  assert.equal(resolveCalls.length, 0, 'must NOT resolve when live card requires_review');
  assert.equal(model.error, 'request_updated');
  assert.equal(cachedStale.status, 'open');

  // Quick Deny on the same card succeeds without re-fetching!
  const beforeDenyReads = decisionsCalls;
  await controller.answer('deny', {}, cachedStale, () => true, false);
  assert.equal(decisionsCalls, beforeDenyReads);
  assert.deepEqual(resolveCalls, [{ id: 'ix-cached', option: 'deny', fromCard: false }]);

  // Live-observed card with explicit requires_review: false skips redundant GET /api/v1/interactions!
  liveHubRows = [{
    id: 'ix-live-safe',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T11:05:00Z',
    requires_review: false
  }];
  await controller.refreshDecisions();
  const liveDecision = model.pendingDecisions[0];
  assert.equal(controller.isLiveObservedDecision(liveDecision), true);
  assert.equal(controller.livePendingDecisions().length, 1);
  const readsAfterRefresh = decisionsCalls;
  await controller.answer('allow', {}, liveDecision, () => true, false);
  assert.equal(decisionsCalls, readsAfterRefresh, 'affirmatively verified live card needs no extra round-trip');
  assert.equal(resolveCalls[1].id, 'ix-live-safe');
  assert.equal(resolveCalls[1].option, 'allow');

  // Clearing state wipes live-observed tracking
  controller.clearDelegatedState();
  assert.equal(controller.livePendingDecisions().length, 0);
});

test('D3 (#44443): NativeNotifications & PersonaRemoteNotificationAbility downgrade requires_review payloads to INTERACTION_INPUT', async () => {
  notifyState.published = [];
  notifyState.wants = [];
  const row = new ResourceRow('sess-1', 'Agent', 'session');
  row.machine = 'mac-1';
  row.session = 'sess-1';
  const client = {
    alerts: true,
    demo: false,
    connected: true,
    profile: { id: 'hub-1', manager: 'personal' },
    sessions: [row],
    conversations: [],
    scope: () => 'hub-1/personal',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-1/personal'
  };

  const notifications = new NativeNotifications();
  await notifications.initialize({});
  await notifications.receive(client, {
    type: 'notify',
    kind: 'interaction',
    category: 'INTERACTION_PERMISSION',
    interaction_id: 'ix-push-1',
    machine_id: 'mac-1',
    session_id: 'sess-1',
    title: 'Review required',
    body: 'Check full card',
    card: { requires_review: true }
  });
  assert.equal(notifyState.wants.length, 1);
  assert.equal(notifyState.wants[0].wants[0].parameters.notificationCategory, 'INTERACTION_INPUT');
  assert.equal(notifyState.published[0].actionButtons, undefined);

  // Remote push ability downgrades INTERACTION_PERMISSION & INTERACTION_PLAN to INTERACTION_INPUT
  const ability = new PersonaRemoteNotificationAbility();
  ability.context = {
    resourceManager: {
      getStringByNameSync: (k) => (k === 'push_remote_notification_title' ? 'Persona' : 'Open Persona')
    }
  };
  const remotePerm = await ability.onReceiveMessage({
    id: 101,
    type: 'ALERT',
    data: JSON.stringify({
      title: 'Permission',
      body: 'Approve tool',
      profile: 'hub-1',
      manager: 'personal',
      machine: 'mac-1',
      session: 'sess-1',
      category: 'INTERACTION_PERMISSION',
      requires_review: true
    })
  });
  assert.equal(remotePerm.wantAgent.parameters.notificationCategory, 'INTERACTION_INPUT');

  const remotePlan = await ability.onReceiveMessage({
    id: 102,
    type: 'ALERT',
    data: JSON.stringify({
      title: 'Plan',
      body: 'Approve plan',
      profile: 'hub-1',
      manager: 'personal',
      machine: 'mac-1',
      session: 'sess-1',
      category: 'INTERACTION_PLAN',
      card: { requires_review: true }
    })
  });
  assert.equal(remotePlan.wantAgent.parameters.notificationCategory, 'INTERACTION_INPUT');
});

// ============================================================================
// Deliverable 4: 4-Locale Harmony i18n Parity for wave31_ios_parity_p0.json
// ============================================================================

test('D4: wave31_ios_parity_p0.json has identical keys, non-empty values, and matching {time} placeholders across all 4 locales', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  let baseKeys = null;
  for (const locale of locales) {
    const parsed = JSON.parse(readMain(`resources/${locale}/element/wave31_ios_parity_p0.json`));
    assert.ok(Array.isArray(parsed.string));
    const names = parsed.string.map((entry) => entry.name);
    assert.equal(new Set(names).size, names.length, `${locale}: duplicate keys`);
    if (!baseKeys) {
      baseKeys = names;
    } else {
      assert.deepEqual(names, baseKeys, `${locale}: key order/set mismatch`);
    }
    for (const entry of parsed.string) {
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0, `${locale}/${entry.name} empty`);
      if (entry.name === 'screen_countdown_allow' || entry.name === 'screen_countdown_deny') {
        assert.ok(entry.value.includes('{time}'), `${locale}/${entry.name} must keep {time}`);
      }
    }
  }
  assert.ok(baseKeys.includes('perm_offer_launch_failed_next'));
  assert.ok(baseKeys.includes('screen_warning_delete_files'));
  assert.ok(baseKeys.includes('interaction_open_to_review'));
});

// ============================================================================
// Round-1 Dual Review Regressions (P1 #1-#7 & P2s)
// ============================================================================

function makeControllerFixture(initialRow, repo) {
  let pendingTarget = '';
  let attnRev = 0;
  let decSeq = 0;
  const sessions = new Map([[`${initialRow.machine}:${initialRow.session || initialRow.id}`, initialRow]]);
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: 'personal' },
    rosterDefaultId: 'personal',
    features: [],
    selected: initialRow,
    pendingDecisions: [],
    personaQuestions: [],
    decision: undefined,
    error: '',
    operationState: '',
    delegatedRevision: 0,
    pendingSignalsRev: 0,
    scope: () => `${model.profile.id}/${model.profile.manager}`,
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === model.scope(),
    target: () => `${model.selected.machine}:${model.selected.session || model.selected.id}`,
    canApprove: () => true,
    operationBlocked: () => false,
    repo: () => repo,
    loadChat: async () => {}
  };
  const controller = new ClientInteractionController(model, {
    cachedSessionByMachineSession: (m, s) => sessions.get(`${m}:${s}`),
    conversationBySession: () => undefined,
    capabilities: () => ({ canSend: true, canApprove: true }),
    repository: () => repo,
    attentionReadRevision: () => attnRev,
    setAttentionReadRevision: (v) => { attnRev = v; },
    setAttentionCards: () => {},
    setAttentionOwner: () => {},
    setRawPendingInteractions: () => {},
    setRawPendingInteractionsLoaded: () => {},
    refreshMainBackgroundProjection: () => {},
    notifyStatusHooks: () => {},
    decisionRefreshSequence: () => decSeq,
    setDecisionRefreshSequence: (v) => { decSeq = v; },
    pendingDecisionTarget: () => pendingTarget,
    setPendingDecisionTarget: (v) => { pendingTarget = v; },
    setDecisionReadyTarget: () => {},
    transcript: () => undefined,
    publishMessages: () => {},
    failure: () => {},
    queueRefresh: () => {},
    demoRepository: () => undefined,
    refreshDemo: () => {}
  });
  return { model, controller, sessions, setPendingTarget: (v) => { pendingTarget = v; } };
}

test('R1-1 (P1): guardQuickApproval fails closed on missing live row or non-authoritative fetch, accepts real Go Hub omitempty live rows, and ClientInteractionController fails closed when repo.decisions is absent', async () => {
  let resolvedCount = 0;
  // Missing / expired / already resolved (matchingLive.length === 0)
  await assert.rejects(
    () => QuickApprovalMod.guardQuickApproval({
      id: 'ix-gone',
      body: { allow: true },
      liveLoaded: [],
      fetchLiveCards: async () => [],
      resolve: async () => { resolvedCount++; return {}; }
    }),
    (err) => err instanceof Error && err.message === QuickApprovalMod.QUICK_APPROVAL_NEEDS_CONFIRMATION
  );
  assert.equal(resolvedCount, 0, 'must NOT resolve when matching live row is missing');

  // Non-authoritative cached snapshot (authoritativeLive: false) fails closed even if returned by fetchLiveCards
  const cachedSnap = QuickApprovalMod.quickApprovalSnapshotFromWire({
    id: 'ix-no-flag',
    kind: 'permission',
    status: 'open',
    tool_name: 'Read',
    machine_id: 'm1',
    session_id: 's1'
  });
  assert.ok(cachedSnap);
  assert.equal(cachedSnap.authoritativeLive, false);
  assert.equal(QuickApprovalMod.establishesReviewState([cachedSnap]), false);
  await assert.rejects(
    () => QuickApprovalMod.guardQuickApproval({
      id: 'ix-no-flag',
      machine: 'm1',
      session: 's1',
      body: { allow: true },
      liveLoaded: [cachedSnap],
      fetchLiveCards: async () => [cachedSnap],
      resolve: async () => { resolvedCount++; return {}; }
    }),
    (err) => err instanceof Error && err.message === QuickApprovalMod.QUICK_APPROVAL_NEEDS_CONFIRMATION
  );
  assert.equal(resolvedCount, 0, 'must NOT resolve when fetchLiveCards returns a non-authoritative snapshot');

  // Authoritative live Go Hub row omitting requires_review (json:"requires_review,omitempty" -> false) succeeds!
  const authoritativeLiveSnap = QuickApprovalMod.quickApprovalSnapshotFromWire({
    id: 'ix-no-flag',
    kind: 'permission',
    status: 'open',
    tool_name: 'Read',
    machine_id: 'm1',
    session_id: 's1'
  }, { authoritativeLive: true });
  assert.ok(authoritativeLiveSnap);
  assert.equal(authoritativeLiveSnap.authoritativeLive, true);
  assert.equal(QuickApprovalMod.establishesReviewState([authoritativeLiveSnap]), true);
  let liveFetches = 0;
  await QuickApprovalMod.guardQuickApproval({
    id: 'ix-no-flag',
    machine: 'm1',
    session: 's1',
    body: { allow: true },
    liveLoaded: [cachedSnap],
    fetchLiveCards: async () => { liveFetches++; return [authoritativeLiveSnap]; },
    resolve: async () => { resolvedCount++; return {}; }
  });
  assert.equal(liveFetches, 1, 'cached non-authoritative snapshot must still force live revalidation');
  assert.equal(resolvedCount, 1, 'authoritative live Go Hub row with omitted requires_review resolves safely');

  // ClientInteractionController fails closed when needsQuickGuard is true and repo.decisions is missing
  const row = ResourceRow.from({ id: 's1', session_id: 's1', manager: 'personal', machine_id: 'm1' }, 'session');
  let controllerResolved = 0;
  const repoWithoutDecisions = {
    async resolve() { controllerResolved++; return {}; }
  };
  const { model, controller } = makeControllerFixture(row, repoWithoutDecisions);
  const cached = InteractionDecision.decodeInteractionDecision({
    id: 'ix-no-decisions-fn',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T12:00:00Z'
  });
  model.decision = cached;
  await controller.answer('allow', {}, cached, () => true, false);
  assert.equal(controllerResolved, 0, 'must fail closed without calling repo.resolve when repo.decisions is unavailable');
  assert.equal(model.error, 'request_updated');
  assert.equal(cached.status, 'open');
});

test('R1-2 (P1/P2): delayed revalidation GET cannot overwrite a newer requires_review=true snapshot; replacePendingDecisions prunes only its own session', async () => {
  const rowA = ResourceRow.from({ id: 'sA', session_id: 'sA', manager: 'personal', machine_id: 'm1' }, 'session');
  const rowB = ResourceRow.from({ id: 'sB', session_id: 'sB', manager: 'personal', machine_id: 'm1' }, 'session');
  let resolveDelayedGet;
  let getEnteredResolve;
  const getEntered = new Promise((r) => { getEnteredResolve = r; });
  const delayedGet = new Promise((r) => { resolveDelayedGet = r; });
  const resolveCalls = [];
  let decisionsCall = 0;
  let nextSnapshotRows = [];

  const repo = {
    async decisions() {
      decisionsCall++;
      if (decisionsCall === 1) {
        getEnteredResolve();
        return await delayedGet;
      }
      return structuredClone(nextSnapshotRows);
    },
    async resolve(request, option) {
      resolveCalls.push({ id: request.id, option });
      return {};
    }
  };
  const { model, controller, sessions } = makeControllerFixture(rowA, repo);
  sessions.set('m1:sB', rowB);

  // Cached card without live snapshot yet
  const cached = InteractionDecision.decodeInteractionDecision({
    id: 'ix-race',
    machine_id: 'm1',
    session_id: 'sA',
    kind: 'permission',
    tool_name: 'Bash',
    created_at: '2026-12-28T12:05:00Z'
  });
  cached.machine = 'm1';
  cached.session = 'sA';
  model.decision = cached;

  // Start quick allow -> awaits delayed GET #1
  const answerPromise = controller.answer('allow', {}, cached, () => true, false);
  await getEntered;

  // While delayed GET #1 is in flight, a newer live snapshot arrives via readInteractionSnapshot() marking ix-race requires_review=true
  nextSnapshotRows = [{
    id: 'ix-race',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 'sA',
    kind: 'permission',
    tool_name: 'Bash',
    created_at: '2026-12-28T12:05:00Z',
    requires_review: true
  }];
  await controller.readInteractionSnapshot();

  // Now the delayed GET #1 completes with stale requires_review=false -> MUST discard stale GET and fail closed!
  resolveDelayedGet([{
    id: 'ix-race',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 'sA',
    kind: 'permission',
    tool_name: 'Bash',
    created_at: '2026-12-28T12:05:00Z',
    requires_review: false
  }]);
  await answerPromise;

  assert.equal(resolveCalls.length, 0, 'stale GET must fail closed when liveSnapshotRevision advanced');
  assert.equal(model.error, 'request_updated');
  assert.equal(cached.status, 'open');
  const retained = controller.liveObservedCardSnapshots().find((s) => s.id === 'ix-race');
  assert.ok(retained, 'newer snapshot must remain preserved');
  assert.equal(retained.requiresReview, true, 'delayed stale GET must NOT overwrite newer requires_review=true snapshot');

  // Per-session pruning: replacePendingDecisions for session B must keep session A live snapshots intact!
  nextSnapshotRows = [
    {
      id: 'ix-sess-a',
      manager: 'personal',
      machine_id: 'm1',
      session_id: 'sA',
      kind: 'permission',
      tool_name: 'Read',
      created_at: '2026-12-28T12:10:00Z',
      requires_review: false
    },
    {
      id: 'ix-sess-b-old',
      manager: 'personal',
      machine_id: 'm1',
      session_id: 'sB',
      kind: 'permission',
      tool_name: 'Read',
      created_at: '2026-12-28T12:10:00Z',
      requires_review: false
    }
  ];
  await controller.readInteractionSnapshot();
  model.selected = rowB;
  controller.replacePendingDecisions([
    {
      id: 'ix-sess-b-new',
      manager: 'personal',
      machine_id: 'm1',
      session_id: 'sB',
      kind: 'permission',
      tool_name: 'Read',
      created_at: '2026-12-28T12:11:00Z',
      requires_review: false
    }
  ], rowB, 'm1:sB', 1, 'hub-1/personal', 0);
  const liveIds = controller.liveObservedCardSnapshots().map((s) => s.id).sort();
  assert.deepEqual(liveIds, ['ix-sess-a', 'ix-sess-b-new'], 'updating session B must prune only session B and preserve session A');
});

test('R1-3 (P1): foreign-manager or mismatched machine/session wire rows cannot authorize cached quick approval', async () => {
  const row = ResourceRow.from({ id: 's1', session_id: 's1', manager: 'personal', machine_id: 'm1' }, 'session');
  let liveHubRows = [];
  const resolveCalls = [];
  const repo = {
    async decisions() { return structuredClone(liveHubRows); },
    async resolve(request, option) { resolveCalls.push({ id: request.id, option }); return {}; }
  };
  const { model, controller } = makeControllerFixture(row, repo);
  const cached = InteractionDecision.decodeInteractionDecision({
    id: 'ix-owned',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T12:15:00Z'
  });
  model.decision = cached;

  // Case A: foreign manager row shares same id & machine/session with requires_review=false -> MUST REJECT!
  liveHubRows = [{
    id: 'ix-owned',
    manager: 'work-other-manager',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T12:15:00Z',
    requires_review: false
  }];
  await controller.answer('allow', {}, cached, () => true, false);
  assert.equal(resolveCalls.length, 0, 'foreign-manager live row must NEVER authorize quick approval');
  assert.equal(model.error, 'request_updated');
  assert.equal(cached.status, 'open');

  // Case B: same manager, different session shares same id -> MUST REJECT!
  model.error = '';
  liveHubRows = [{
    id: 'ix-owned',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's-other',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T12:15:00Z',
    requires_review: false
  }];
  await controller.answer('allow', {}, cached, () => true, false);
  assert.equal(resolveCalls.length, 0, 'different-session live row must NEVER authorize quick approval');
  assert.equal(model.error, 'request_updated');
  assert.equal(cached.status, 'open');

  // Case C: exact matching (manager, machine, session) with requires_review=false -> SUCCEEDS!
  model.error = '';
  liveHubRows = [{
    id: 'ix-owned',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T12:15:00Z',
    requires_review: false
  }];
  await controller.answer('allow', {}, cached, () => true, false);
  assert.deepEqual(resolveCalls, [{ id: 'ix-owned', option: 'allow' }]);
});

test('R1-4 (P1): AgentCardPage carries createdAt (occurrence) and requiresReview and passes both into HeadlessHubService.resolveDecision', async () => {
  // Parse createdAt & requiresReview from flat and nested payloads
  const flatCard = AgentCardPayload.parseAgentCardPayload({
    cardType: 'approval',
    decisionId: 'dec-occ-1',
    decisionKind: 'permission',
    canApproveInline: true,
    created_at: '2026-12-28T13:00:00Z',
    profileId: 'hub-1',
    managerId: 'personal',
    summary: 'Read file'
  });
  assert.equal(flatCard.createdAt, '2026-12-28T13:00:00Z');
  assert.equal(flatCard.requiresReview, false);

  const nestedCard = AgentCardPayload.parseAgentCardPayload({
    cardType: 'approval',
    decisionId: 'dec-occ-2',
    decisionKind: 'permission',
    canApproveInline: true,
    interaction: { created_at: '2026-12-28T13:01:00Z', card: { requires_review: true } },
    summary: 'Delete files'
  });
  assert.equal(nestedCard.createdAt, '2026-12-28T13:01:00Z');
  assert.equal(nestedCard.requiresReview, true);
  assert.equal(nestedCard.canApproveInline, false);

  // Extract real AgentCardView methods from AgentCardPage.ets and verify both submitInlineApproval & submitQuestionChoice forward occurrence + payloadHasRequiresReview
  const pageSrc = readMain('ets/pages/AgentCardPage.ets');
  const start = pageSrc.indexOf('export struct AgentCardView');
  const end = pageSrc.indexOf('  private async submitWatchToggle(');
  assert.ok(start >= 0 && end > start);
  const viewBody = pageSrc
    .slice(start, end)
    .replace('export struct AgentCardView', 'class AgentCardViewHarness')
    .replace(/@(?:Param|Local|Require|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const resolveArgs = [];
  class FakeHeadlessHubService {
    async resolveDecision(...args) { resolveArgs.push(args); }
    async close() {}
  }
  const AgentCardViewHarness = new Function(
    'nativeEnvironment',
    'buildInlineCardResolution',
    'buildQuestionResolutionPayload',
    'nextInlineConfirmStep',
    'nextQuestionConfirmStep',
    'HeadlessHubService',
    'XiaoYiRuntimeContext',
    'tr',
    stripTypeScriptTypes(viewBody + '\n}', { mode: 'transform' }) + '\nreturn AgentCardViewHarness;'
  )(
    { isCompactSlab: false, fontScale: 1 },
    AgentCardPayload.buildInlineCardResolution,
    AgentCardPayload.buildQuestionResolutionPayload,
    AgentCardPayload.nextInlineConfirmStep,
    AgentCardPayload.nextQuestionConfirmStep,
    FakeHeadlessHubService,
    { formatError: (e) => e.message },
    (k) => k
  );

  const view = new AgentCardViewHarness();
  view.mounted = true;
  view.cardEpoch = 1;
  view.resolveHostContext = () => ({});
  view.openInPersona = () => {};
  view.card = flatCard;
  view.confirmStep = 'confirming';
  await view.submitInlineApproval();
  assert.equal(resolveArgs.length, 1);
  assert.equal(resolveArgs[0][0], 'dec-occ-1');
  assert.equal(resolveArgs[0][5], '2026-12-28T13:00:00Z', 'must pass occurrence (createdAt)');
  assert.equal(resolveArgs[0][6], false, 'must pass payloadHasRequiresReview');

  view.card = AgentCardPayload.parseAgentCardPayload({
    cardType: 'question',
    decisionId: 'dec-q-1',
    decisionKind: 'question',
    createdAt: '2026-12-28T13:02:00Z',
    requires_review: true,
    profileId: 'hub-1',
    managerId: 'personal',
    questionKey: 'q0',
    questionOptions: ['Yes', 'No']
  });
  view.selectedOption = { label: 'Yes', description: '' };
  view.questionStep = 'confirming';
  await view.submitQuestionChoice();
  assert.equal(resolveArgs.length, 2);
  assert.equal(resolveArgs[1][0], 'dec-q-1');
  assert.equal(resolveArgs[1][5], '2026-12-28T13:02:00Z', 'question submit must pass occurrence');
  assert.equal(resolveArgs[1][6], true, 'question submit must pass payloadHasRequiresReview');

  // Verify HeadlessHubService.resolveDecision rejects reused ID with different created_at!
  const svc = Object.create(HeadlessHubService.prototype);
  svc.isDeviceLocked = async () => false;
  svc.openConnection = async () => ({
    profile: { id: 'hub-1', manager: 'personal' },
    host: 'hub.test',
    transport: { close() {} }
  });
  const httpCalls = [];
  svc.requestJson = async (_conn, path, method = 'GET') => {
    httpCalls.push(`${method} ${path}`);
    if (path === '/api/v1/interactions') {
      return {
        interactions: [{
          id: 'dec-occ-1',
          kind: 'permission',
          status: 'open',
          tool_name: 'Read',
          created_at: '2026-12-28T14:00:00Z',
          requires_review: false
        }]
      };
    }
    return { ok: true };
  };
  await assert.rejects(
    () => svc.resolveDecision('dec-occ-1', { allow: true }, false, 'hub-1', 'personal', '2026-12-28T13:00:00Z', false),
    (err) => err instanceof HeadlessHubFailure && err.code === 'xiaoyi_needs_screen'
  );
  assert.deepEqual(httpCalls, ['GET /api/v1/interactions'], 'mismatched occurrence must reject before POST');
});

test('R1-5 (P1): ShellHoverDeck quick Deny succeeds end-to-end against real ClientInteractionController (active) and real AgentDecisionQueue (queued) when requires_review=true', async () => {
  const deckSrc = readMain('ets/components/ShellHoverDeck.ets');
  const start = deckSrc.indexOf('export struct ShellHoverDeck');
  const end = deckSrc.indexOf('  @Builder hoverDeckPill(');
  assert.ok(start >= 0 && end > start);
  const deckBody = deckSrc
    .slice(start, end)
    .replace('export struct ShellHoverDeck', 'class HoverDeckHarness')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');
  const toasts = [];
  const HoverDeckHarness = new Function(
    'Wire',
    'util',
    'Colors',
    'tr',
    'trError',
    'Haptics',
    'toastCenter',
    'sessionDisplayTitle',
    'resolveHoverFlexContext',
    'collectAllFleetSwarmEntries',
    'summarizeActiveFleetSwarms',
    'activeRecordingsStore',
    'urgentCallCenter',
    'interactionCanSubmit',
    'interactionRequiresCardInput',
    'interactionRequiresNonReviewCardInput',
    'interactionRequiresFullCardReview',
    'interactionSupervisorHeld',
    'payloadRequiresReview',
    'interactionOwnerApprovalPhrase',
    'interactionIsSecretHandoff',
    'interactionIsSecretRun',
    'interactionOutwardWrite',
    'interactionIsActionBatchProposal',
    'interactionRawData',
    'interactionToolName',
    stripTypeScriptTypes(deckBody + '\n}', { mode: 'transform' }) + '\nreturn HoverDeckHarness;'
  )(
    Wire,
    { generateRandomUUID: () => 'hover-op-1' },
    { link: '#007aff', danger: '#ff3b30' },
    (k) => k,
    (k) => k,
    { tap() {}, success() {}, warning() {}, error() {} },
    { success: (m) => toasts.push({ kind: 'success', m }), error: (m) => toasts.push({ kind: 'error', m }) },
    (t) => t,
    () => ({ mode: 'approval', queueOverflowCount: 0 }),
    () => [],
    () => ({ activeCount: 0, workingCount: 0, workerCount: 0 }),
    { recordings: [] },
    { hasActiveCall: () => false, elapsedSeconds: 0, activeCall: undefined },
    InteractionDecision.interactionCanSubmit,
    InteractionDecision.interactionRequiresCardInput,
    InteractionDecision.interactionRequiresNonReviewCardInput,
    InteractionDecision.interactionRequiresFullCardReview,
    InteractionDecision.interactionSupervisorHeld,
    QuickApprovalMod.payloadRequiresReview,
    InteractionDecision.interactionOwnerApprovalPhrase,
    InteractionDecision.interactionIsSecretHandoff,
    InteractionDecision.interactionIsSecretRun,
    InteractionDecision.interactionOutwardWrite,
    InteractionDecision.interactionIsActionBatchProposal,
    InteractionDecision.interactionRawData,
    InteractionDecision.interactionToolName
  );

  // 1) Active decision path through REAL ClientInteractionController (marks decision.status = 'pending' before admit())
  const row = ResourceRow.from({ id: 's1', session_id: 's1', manager: 'personal', machine_id: 'm1' }, 'session');
  row.group = 'hub-1';
  const activeWrites = [];
  const activeRepo = {
    async decisions() { return []; },
    async resolve(request, option, _values, _op, dispatch) {
      assert.equal(dispatch(), true, 'active quick Deny admit() must accept in-flight status=pending');
      activeWrites.push({ id: request.id, option });
      return {};
    }
  };
  const { model: detailModel, controller } = makeControllerFixture(row, activeRepo);
  detailModel.answer = (choice, values, expected, admit, fromCard) => controller.answer(choice, values, expected, admit, fromCard);
  controller.replacePendingDecisions([{
    id: 'ix-hover-active',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Bash',
    summary: 'rm -rf tmp',
    card: { requires_review: true }
  }], row, 'm1:s1', 1, 'hub-1/personal', 0);
  const reviewDec = detailModel.decision;
  assert.ok(reviewDec);

  const deck = new HoverDeckHarness();
  deck.mounted = true;
  deck.hoverActive = true;
  deck.model = detailModel;
  deck.detailModel = detailModel;
  deck.hoverDecisions = new AgentDecisionQueue();

  assert.equal(deck.isSafeHoverQuickDecision(reviewDec), false, 'requires_review must block quick Allow');
  assert.equal(deck.isSafeHoverQuickDeny(reviewDec), true, 'requires_review must allow quick Deny');

  // Non-review card input (e.g. secret_handoff / requires_input) stays blocked for quick Deny too
  const secretDec = InteractionDecision.decodeInteractionDecision({
    id: 'ix-secret',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'secret_handoff',
    requires_input: true
  });
  assert.equal(deck.isSafeHoverQuickDeny(secretDec), false, 'non-review card-input cards must stay blocked for quick Deny');

  await deck.executeHoverQuickApproval(false, {
    source: 'active',
    row,
    title: 'Session',
    preview: 'rm -rf tmp',
    decision: reviewDec,
    canQuickDecide: false,
    canQuickDeny: true
  });
  assert.deepEqual(activeWrites, [{ id: 'ix-hover-active', option: 'deny' }]);
  assert.equal(toasts.at(-1)?.kind, 'success');
  assert.equal(toasts.at(-1)?.m, 'hover_deck_denied_toast');

  // 2) Queued card path through REAL AgentDecisionQueue (adds card.key to submitted before visible())
  const queueWrites = [];
  const serverRows = [{
    id: 'ix-hover-queue',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Bash',
    summary: 'Delete build cache',
    card: { requires_review: true }
  }];
  const queueRepo = {
    async decisions() { return structuredClone(serverRows); },
    async resolve(request, option, _values, _op, dispatch) {
      assert.equal(dispatch(), true, 'queued quick Deny visible() must not fail because card.key is in submitted');
      queueWrites.push({ id: request.id, option });
      return {};
    }
  };
  const ownerModel = {
    connected: true,
    profile: { id: 'hub-1', manager: 'personal' },
    connectionGeneration: () => 1,
    scope: () => 'hub-1/personal',
    owns: (g, s) => g === 1 && s === 'hub-1/personal',
    repo: () => queueRepo,
    canApprove: () => true,
    canApproveSession: () => true,
    operationBlocked: () => false,
    directoryOwners: () => [ownerModel],
    directoryOwnerFor: () => ownerModel
  };
  const queue = new AgentDecisionQueue();
  await queue.reload(ownerModel);
  const queuedCard = queue.forSession(ownerModel, row)[0];
  assert.ok(queuedCard);
  assert.deepEqual(queuedCard.quickOptions(), ['deny']);

  deck.model = ownerModel;
  deck.hoverDecisions = queue;
  toasts.length = 0;
  await deck.executeHoverQuickApproval(false, {
    source: 'queue',
    row,
    title: 'Session',
    preview: 'Delete build cache',
    card: queuedCard,
    canQuickDecide: false,
    canQuickDeny: true
  });
  assert.deepEqual(queueWrites, [{ id: 'ix-hover-queue', option: 'deny' }]);
  assert.equal(queue.cards.length, 0);
  assert.equal(toasts.at(-1)?.kind, 'success');
  assert.equal(toasts.at(-1)?.m, 'hover_deck_denied_toast');
});

test('R1-6 (P1): HeadlessHubService.approveFirstPending honors real Go Hub omitempty live format, blocks requires_review/card.requires_review/ownership conflicts, and forwards X-Persona-Interaction-Created-At', async () => {
  function makeApproveHub(interactions) {
    const svc = Object.create(HeadlessHubService.prototype);
    svc.isDeviceLocked = async () => false;
    svc.readMutes = async () => ({ spaces: [], sessions: [], allowed: [] });
    svc.openConnection = async () => ({
      profile: { id: 'hub-1', manager: 'personal' },
      host: 'hub.test',
      transport: { close() {} }
    });
    const posts = [];
    svc.requestJson = async (_conn, path, method = 'GET', body, _opId, _target, extraHeaders) => {
      if (method === 'POST') posts.push({ path, body, headers: extraHeaders });
      if (path === '/api/v1/sessions') return { sessions: [{ id: 's1', machine_id: 'm1', title: 'S1', state: 'needs_you' }] };
      if (path === '/api/v1/interactions') return { interactions };
      return { ok: true };
    };
    return { svc, posts };
  }

  // Case 1: Real Go Hub safe live row omits requires_review (omitempty) -> approves cleanly + sends Created-At header!
  const goSafe = makeApproveHub([{
    id: 'ix-go-safe',
    kind: 'permission',
    status: 'open',
    machine_id: 'm1',
    session_id: 's1',
    tool_name: 'Read',
    tool_input: { file_path: '/workspace/notes.txt' },
    summary: 'Read notes',
    created_at: '2026-12-28T14:30:00Z'
  }]);
  const resSafe = await goSafe.svc.approveFirstPending(false);
  assert.equal(resSafe.approved, true);
  assert.equal(resSafe.needsScreen, false);
  assert.equal(goSafe.posts.length, 1);
  assert.equal(goSafe.posts[0].path, '/api/v1/interactions/ix-go-safe/resolve');
  assert.equal(goSafe.posts[0].headers?.['X-Persona-Interaction-Created-At'], '2026-12-28T14:30:00Z');

  // Case 2: Live row sets requires_review: true -> fail closed (0 POSTs)
  const flagged = makeApproveHub([{
    id: 'ix-flag',
    kind: 'permission',
    status: 'open',
    machine_id: 'm1',
    session_id: 's1',
    tool_name: 'Read',
    tool_input: { file_path: '/workspace/notes.txt' },
    summary: 'Read notes',
    requires_review: true
  }]);
  const resFlag = await flagged.svc.approveFirstPending(false);
  assert.equal(resFlag.approved, false);
  assert.equal(resFlag.needsScreen, true);
  assert.equal(resFlag.reason, 'requires_review');
  assert.equal(flagged.posts.length, 0);

  // Case 3: Live row sets card.requires_review: true -> fail closed (0 POSTs)
  const cardFlagged = makeApproveHub([{
    id: 'ix-card-flag',
    kind: 'permission',
    status: 'open',
    machine_id: 'm1',
    session_id: 's1',
    tool_name: 'Read',
    tool_input: { file_path: '/workspace/notes.txt' },
    summary: 'Read notes',
    card: { requires_review: true }
  }]);
  const resCardFlag = await cardFlagged.svc.approveFirstPending(false);
  assert.equal(resCardFlag.approved, false);
  assert.equal(resCardFlag.needsScreen, true);
  assert.equal(resCardFlag.reason, 'requires_review');
  assert.equal(cardFlagged.posts.length, 0);

  // Case 4: Live row with conflicting envelope vs nested ownership -> fail closed (0 POSTs)
  const conflict = makeApproveHub([{
    manager: 'foreign',
    machine_id: 'm1',
    session_id: 's1',
    interaction: {
      id: 'ix-conflict',
      manager: 'personal',
      machine_id: 'm1',
      session_id: 's1',
      kind: 'permission',
      status: 'open',
      tool_name: 'Read',
      tool_input: { file_path: '/workspace/notes.txt' },
      summary: 'Read notes'
    }
  }]);
  await assert.rejects(() => conflict.svc.approveFirstPending(false));
  assert.equal(conflict.posts.length, 0);
});

test('R1-7 (P1/P2): ScreenNoticeBody value-compares notice props, binds countdown to reactive this.nowMs, shows original toggle for deadline-only notices, mounts on raw screen cards, and AssistantCards computes blocked guidance once per option', () => {
  const noticeSrc = readMain('ets/components/ScreenNoticeBody.ets');
  // Reactive binding checks: parameterless @Builder methods reading reactive this.nowMs / this.countdownLabel()
  assert.match(noticeSrc, /@Builder countdownRow\(\)/);
  assert.match(noticeSrc, /Text\(this\.countdownLabel\(\)\)/);
  assert.doesNotMatch(noticeSrc, /@Builder countdownRow\([^)]+\)/);
  // Show Original button gated on this.originalText() alone (works for deadline-only notices too!)
  assert.match(noticeSrc, /if \(this\.originalText\(\)\) \{\s*this\.originalToggleButton\(\)/);

  // Raw screen card mount check in InteractionDecisionForm.ets
  const formSrc = readMain('ets/components/InteractionDecisionForm.ets');
  const noticeMountIdx = formSrc.indexOf('ScreenNoticeBody({');
  const rawScreenBranchIdx = formSrc.indexOf('if (this.isRawScreen())');
  assert.ok(noticeMountIdx > 0 && rawScreenBranchIdx > noticeMountIdx, 'ScreenNoticeBody must mount before rawScreenContent branch so raw screen cards show notices too');

  // Execute real ScreenNoticeBody harness for value equality & deadline-only behavior
  const start = noticeSrc.indexOf('export struct ScreenNoticeBody');
  const end = noticeSrc.indexOf('  @Builder warningRow(');
  const classBody = noticeSrc
    .slice(start, end)
    .replace('export struct ScreenNoticeBody', 'class ScreenNoticeBodyHarness')
    .replace(/@(?:Param|Local)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  let fakeNow = Date.UTC(2026, 11, 28, 17, 0, 0);
  let nextTimerId = 1;
  let setIntervalCalls = 0;
  let clearIntervalCalls = 0;
  const activeTimers = new Map();
  const ScreenNoticeBodyHarness = new Function(
    'Date',
    'setInterval',
    'clearInterval',
    'nativeEnvironment',
    'Haptics',
    'tr',
    'formatScreenCountdown',
    'screenNoticeOriginalText',
    'screenNoticeRiskLineKey',
    'shouldTickScreenCountdown',
    stripTypeScriptTypes(classBody + '\n}', { mode: 'transform' }) + '\nreturn ScreenNoticeBodyHarness;'
  )(
    { now: () => fakeNow },
    (fn, ms) => { assert.equal(ms, 1000); setIntervalCalls++; const id = nextTimerId++; activeTimers.set(id, fn); return id; },
    (id) => { clearIntervalCalls++; activeTimers.delete(id); },
    { isCompactSlab: false, fontScale: 1 },
    { selection() {} },
    (k) => (k === 'screen_countdown_deny' ? 'Auto-denies in {time}' : k),
    ScreenNoticeMod.formatScreenCountdown,
    ScreenNoticeMod.screenNoticeOriginalText,
    ScreenNoticeMod.screenNoticeRiskLineKey,
    ScreenNoticeMod.shouldTickScreenCountdown
  );

  const comp = new ScreenNoticeBodyHarness();
  const deadlineIso = new Date(fakeNow + 15000).toISOString();
  comp.notice = ScreenNoticeMod.parseScreenNotice({
    warning: 'Will delete files',
    risk: 'delete',
    deadline: 'Auto-denies in 15s',
    deadline_action: 'deny',
    deadline_at: deadlineIso
  });
  comp.requestKey = 'req-val-1';
  comp.aboutToAppear();
  assert.equal(setIntervalCalls, 1);
  assert.equal(comp.countdownLabel(), 'Auto-denies in 0:15');

  // Expand original text, then simulate parent re-render allocating a brand-new ScreenNotice object with identical field values
  comp.toggleExpanded();
  assert.equal(comp.showsOriginal, true);
  comp.notice = ScreenNoticeMod.parseScreenNotice({
    warning: 'Will delete files',
    risk: 'delete',
    deadline: 'Auto-denies in 15s',
    deadline_action: 'deny',
    deadline_at: deadlineIso
  });
  comp.onNoticeChanged();
  assert.equal(comp.showsOriginal, true, 'identical value-equal notice re-render must NOT collapse showsOriginal');
  assert.equal(setIntervalCalls, 1, 'identical value-equal notice re-render must NOT restart 1s interval');
  assert.equal(clearIntervalCalls, 0);

  // Live tick updates countdownLabel directly from this.nowMs
  fakeNow += 1000;
  [...activeTimers.values()][0]();
  assert.equal(comp.countdownLabel(), 'Auto-denies in 0:14');

  // Deadline-only notice (no warning, non-empty deadline text) has originalText & countdownInlineInHeader
  comp.notice = ScreenNoticeMod.parseScreenNotice({
    deadline: 'Auto-denies in 2m',
    deadline_action: 'deny',
    deadline_at: new Date(fakeNow + 120000).toISOString()
  });
  comp.requestKey = 'req-deadline-only';
  comp.onNoticeChanged();
  assert.equal(comp.showsOriginal, false, 'different notice value must reset showsOriginal');
  assert.equal(comp.riskText(), '');
  assert.equal(comp.originalText(), 'Auto-denies in 2m');
  assert.equal(comp.countdownInlineInHeader(), true);
  comp.aboutToDisappear();
  assert.equal(activeTimers.size, 0);

  // collectBlockedOfferGuidance computes once per option (1 resolveMachineLabel call per option)
  let machineLookups = 0;
  const notes = ExecutionPermission.collectBlockedOfferGuidance(
    [
      {
        label: 'Run on Studio',
        execution_permission: {
          revision: 'r1',
          mode: 'auto',
          source: 'agent',
          machine: 'mac-studio',
          reason: 'unverified',
          unverified_cause: 'launch_failed'
        }
      },
      { label: 'Plain option' }
    ],
    (m) => { machineLookups++; return m === 'mac-studio' ? 'Mac Studio' : m; },
    (k) => (k === 'perm_launch_failed' ? 'Launch failed on {name}.' : k)
  );
  assert.equal(machineLookups, 1);
  assert.deepEqual(notes, [{
    key: 'exec-note:0:Run on Studio',
    why: 'Launch failed on Mac Studio.',
    next: 'perm_offer_launch_failed_next',
    unverified: true
  }]);
});

// ============================================================================
// Round-2 Part A Dual Review Fixes (P1 #1-#6) + 64-Seed Oracle Model Test
// ============================================================================

function makeRealHubRepo(transport, mutations) {
  const repo = new HubRepository({ hubId: 'hub-1', managerId: 'personal' }, undefined, () => {}, 'personal', transport);
  if (mutations) repo.mutations = mutations;
  return repo;
}

test('R2-1 (P1 #1): ClientInteractionController rechecks liveSnapshotRevision at final dispatch() after await mutations.begin()', async () => {
  const row = ResourceRow.from({ id: 's1', session_id: 's1', manager: 'personal', machine_id: 'm1' }, 'session');
  let liveHubRows = [{
    id: 'ix-begin-race',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T15:00:00Z'
  }];
  let beginGateResolve;
  let beginEnteredResolve;
  let beginGate = new Promise((r) => { beginGateResolve = r; });
  let beginEntered = new Promise((r) => { beginEnteredResolve = r; });
  const httpPosts = [];

  const mutations = {
    async begin(path, method, payload, op) {
      beginEnteredResolve();
      await beginGate;
      return { id: op || 'op-1', state: 'pending', path, method, payload };
    },
    async finish(rec, state) { rec.state = state; }
  };
  const transport = {
    async request(path, method, payload, _op, _max, _timeout, extraHeaders) {
      if (method === 'GET' && path === '/api/v1/interactions') {
        return JSON.stringify({ interactions: structuredClone(liveHubRows) });
      }
      if (method === 'POST') {
        httpPosts.push({ path, payload, headers: extraHeaders });
      }
      return JSON.stringify({ ok: true });
    }
  };
  const realRepo = makeRealHubRepo(transport, mutations);
  const { model, controller } = makeControllerFixture(row, realRepo);

  // Hydrate initial safe live snapshot (real Go Hub omits requires_review when false)
  await controller.refreshDecisions();
  const dec = model.decision;
  assert.ok(dec);
  assert.equal(controller.isLiveObservedDecision(dec), true);

  // Start quick allow -> enters real HubRepository.call -> awaits mutations.begin() BEFORE dispatch()!
  const allowPromise = controller.answer('allow', {}, dec, () => true, false);
  await beginEntered;

  // While suspended in mutations.begin(), a newer snapshot arrives flipping requires_review=true!
  liveHubRows = [{
    id: 'ix-begin-race',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T15:00:00Z',
    requires_review: true
  }];
  await controller.readInteractionSnapshot();

  // Release mutations.begin() -> HubRepository invokes dispatch() -> MUST fail closed BEFORE any HTTP POST!
  beginGateResolve();
  await allowPromise;

  assert.equal(httpPosts.length, 0, 'dispatch() must reject stale liveSnapshotRevision before any HTTP POST leaves');
  assert.equal(model.error, 'request_updated', 'snapshotRevisionRetired must surface request_updated error (no false success toast)');
  assert.equal(dec.status, 'open', 'decision status must revert from pending back to open');
});

test('R2-2 (P1 #2): shared read-order fence stops an earlier-started ordinary readInteractionSnapshot() from overwriting a newer quick revalidation requires_review=true snapshot', async () => {
  const row = ResourceRow.from({ id: 's1', session_id: 's1', manager: 'personal', machine_id: 'm1' }, 'session');
  let resolveOrdinaryGet;
  let resolveQuickGet;
  let ordinaryEnteredResolve;
  let quickEnteredResolve;
  const ordinaryEntered = new Promise((r) => { ordinaryEnteredResolve = r; });
  const quickEntered = new Promise((r) => { quickEnteredResolve = r; });
  const ordinaryGet = new Promise((r) => { resolveOrdinaryGet = r; });
  const quickGet = new Promise((r) => { resolveQuickGet = r; });
  let getCount = 0;
  const resolvePosts = [];

  const repo = {
    async decisions() {
      getCount++;
      if (getCount === 1) {
        ordinaryEnteredResolve();
        return await ordinaryGet;
      }
      quickEnteredResolve();
      return await quickGet;
    },
    async resolve(request, option) {
      resolvePosts.push({ id: request.id, option });
      return {};
    }
  };
  const { model, controller } = makeControllerFixture(row, repo);

  // Cached card not yet live-observed
  const cached = InteractionDecision.decodeInteractionDecision({
    id: 'ix-order-fence',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Bash',
    created_at: '2026-12-28T15:10:00Z'
  });
  cached.machine = 'm1';
  cached.session = 's1';
  model.decision = cached;

  // 1) Ordinary refreshDecisions / readInteractionSnapshot starts FIRST (readOrder=1)
  const ordinaryRefresh = controller.refreshDecisions();
  await ordinaryEntered;

  // 2) Quick revalidation starts SECOND (readOrder=2) and completes FIRST with requires_review=true!
  const quickAllow = controller.answer('allow', {}, cached, () => true, false);
  await quickEntered;
  resolveQuickGet([{
    id: 'ix-order-fence',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Bash',
    created_at: '2026-12-28T15:10:00Z',
    requires_review: true
  }]);
  await quickAllow;
  assert.equal(resolvePosts.length, 0);
  assert.equal(model.error, 'request_updated');
  assert.equal(controller.liveObservedCardSnapshots().find((s) => s.id === 'ix-order-fence')?.requiresReview, true);

  // 3) NOW the older ordinary GET (readOrder=1) completes with stale requires_review omitted (false) -> MUST BE DISCARDED!
  resolveOrdinaryGet([{
    id: 'ix-order-fence',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Bash',
    created_at: '2026-12-28T15:10:00Z'
  }]);
  await ordinaryRefresh;

  const afterSnap = controller.liveObservedCardSnapshots().find((s) => s.id === 'ix-order-fence');
  assert.ok(afterSnap, 'newer live snapshot must remain present');
  assert.equal(afterSnap.requiresReview, true, 'older ordinary readInteractionSnapshot() must NEVER overwrite newer requires_review=true snapshot');

  // Subsequent quick allow immediately fails closed using preserved requires_review=true snapshot!
  model.error = '';
  const getsBefore = getCount;
  await controller.answer('allow', {}, cached, () => true, false);
  assert.equal(getCount, getsBefore);
  assert.equal(resolvePosts.length, 0);
  assert.equal(model.error, 'request_updated');
});

test('R2-3 (P1 #3): HubRepository.resolve and HeadlessHubService.resolveDecision forward X-Persona-Interaction-Created-At verbatim', async () => {
  const sent = [];
  const transport = {
    async request(path, method, payload, op, _max, _timeout, extraHeaders) {
      sent.push({ path, method, payload, op, headers: extraHeaders });
      return JSON.stringify({ ok: true });
    }
  };
  const repo = makeRealHubRepo(transport, undefined);

  // 1) HubRepository.resolve with created_at forwards X-Persona-Interaction-Created-At
  const decWithCreated = InteractionDecision.decodeInteractionDecision({
    id: 'ix-hdr-1',
    kind: 'permission',
    tool_name: 'Bash',
    created_at: '2026-12-28T15:20:00.123456Z'
  });
  await repo.resolve(decWithCreated, 'allow', {}, 'op-h1', () => true, false);
  assert.equal(sent.length, 1);
  assert.equal(sent[0].path, '/api/v1/interactions/ix-hdr-1/resolve');
  assert.equal(sent[0].headers?.['X-Persona-Interaction-Created-At'], '2026-12-28T15:20:00.123456Z');

  // 2) HubRepository.resolve without created_at stays backward-compatible (no empty header)
  const decNoCreated = InteractionDecision.decodeInteractionDecision({
    id: 'ix-hdr-2',
    kind: 'permission',
    tool_name: 'Bash'
  });
  await repo.resolve(decNoCreated, 'allow', {}, 'op-h2', () => true, false);
  assert.equal(sent[1].headers, undefined);

  // 3) HubRepository.resolve combines X-Persona-Features + X-Persona-Interaction-Created-At for secret handoff fromCard=true
  const decSecret = InteractionDecision.decodeInteractionDecision({
    id: 'ix-hdr-3',
    kind: 'permission',
    tool_name: 'secret_handoff',
    tool_input: { variables: [{ name: 'SYNTHETIC_VAR' }] },
    created_at: '2026-12-28T15:21:00Z'
  });
  await repo.resolve(decSecret, 'allow', {}, 'op-h3', () => true, true);
  assert.equal(sent[2].headers?.['X-Persona-Interaction-Created-At'], '2026-12-28T15:21:00Z');
  assert.ok(sent[2].headers?.['X-Persona-Features']);

  // 4) HeadlessHubService.resolveDecision forwards X-Persona-Interaction-Created-At on BOTH quick Allow and quick Deny
  const hubCalls = [];
  const svc = Object.create(HeadlessHubService.prototype);
  svc.isDeviceLocked = async () => false;
  svc.openConnection = async () => ({
    profile: { id: 'hub-1', manager: 'personal' },
    host: 'hub.test',
    transport: { close() {} }
  });
  svc.requestJson = async (_conn, path, method = 'GET', body, _op, _target, extraHeaders) => {
    hubCalls.push({ path, method, body, headers: extraHeaders });
    if (path === '/api/v1/interactions') {
      return {
        interactions: [{
          id: 'ix-xy-hdr',
          kind: 'permission',
          status: 'open',
          tool_name: 'Read',
          tool_input: { file_path: '/workspace/notes.txt' },
          created_at: '2026-12-28T15:22:00Z'
        }]
      };
    }
    return { ok: true };
  };
  await svc.resolveDecision('ix-xy-hdr', { allow: true }, false, 'hub-1', 'personal', '2026-12-28T15:22:00Z', false);
  assert.equal(hubCalls[1].method, 'POST');
  assert.equal(hubCalls[1].headers?.['X-Persona-Interaction-Created-At'], '2026-12-28T15:22:00Z');

  // Quick Deny with explicit occurrence also forwards X-Persona-Interaction-Created-At
  hubCalls.length = 0;
  await svc.resolveDecision('ix-xy-hdr', { allow: false }, false, 'hub-1', 'personal', '2026-12-28T15:22:00Z', true);
  assert.equal(hubCalls.length, 1);
  assert.equal(hubCalls[0].headers?.['X-Persona-Interaction-Created-At'], '2026-12-28T15:22:00Z');
});

test('R2-4 (P1 #4): resolveStrictWireOwnership rejects conflicting envelope vs nested (manager, machine, session) across QuickApprovalGuard, ClientInteractionController, AgentDecisionQueue, and HeadlessHubService', async () => {
  // Conflict cases -> all must return null
  assert.equal(QuickApprovalMod.resolveStrictWireOwnership({
    manager: 'foreign',
    interaction: { id: 'ix-1', manager: 'personal', machine_id: 'm1', session_id: 's1' }
  }), null);
  assert.equal(QuickApprovalMod.resolveStrictWireOwnership({
    machine_id: 'm-foreign',
    interaction: { id: 'ix-1', manager: 'personal', machine_id: 'm1', session_id: 's1' }
  }), null);
  assert.equal(QuickApprovalMod.resolveStrictWireOwnership({
    session_id: 's-foreign',
    interaction: { id: 'ix-1', manager: 'personal', machine_id: 'm1', session_id: 's1' }
  }), null);
  assert.equal(QuickApprovalMod.resolveStrictWireOwnership({
    manager: 'mgr-a',
    manager_id: 'mgr-b',
    machine_id: 'm1',
    session_id: 's1'
  }), null);
  assert.equal(QuickApprovalMod.quickApprovalSnapshotFromWire({
    manager: 'foreign',
    interaction: { id: 'ix-1', manager: 'personal', machine_id: 'm1', session_id: 's1', kind: 'permission' }
  }, { authoritativeLive: true }), null);

  // Valid agreeing / single-side / folded-under rows succeed
  assert.deepEqual(QuickApprovalMod.resolveStrictWireOwnership({
    folded_under: 'thread',
    folded_under_machine_id: 'computer',
    interaction: { id: 'ix-fold', machine_id: 'remote', session_id: 'child' }
  }), { manager: '', machine: 'remote', session: 'child' });
  assert.deepEqual(QuickApprovalMod.resolveStrictWireOwnership({
    manager: 'personal',
    machine_id: 'm1',
    interaction: { manager: 'personal', session_id: 's1' }
  }), { manager: 'personal', machine: 'm1', session: 's1' });

  // ClientInteractionController rejects conflicting envelope vs nested row on read, replacePendingDecisions, and quick revalidation!
  const row = ResourceRow.from({ id: 's1', session_id: 's1', manager: 'personal', machine_id: 'm1' }, 'session');
  const conflictingRow = {
    manager: 'foreign-mgr',
    machine_id: 'm1',
    session_id: 's1',
    interaction: {
      id: 'ix-smuggled',
      manager: 'personal',
      machine_id: 'm1',
      session_id: 's1',
      kind: 'permission',
      tool_name: 'Read',
      created_at: '2026-12-28T15:30:00Z'
    }
  };
  const posts = [];
  const repo = {
    async decisions() { return [structuredClone(conflictingRow)]; },
    async resolve(req, opt) { posts.push({ id: req.id, opt }); return {}; }
  };
  const { model, controller } = makeControllerFixture(row, repo);
  await controller.refreshDecisions();
  assert.equal(controller.liveObservedCardSnapshots().length, 0, 'conflicting row must NEVER enter live approval cache');
  assert.equal(model.pendingDecisions.length, 0, 'conflicting row must NEVER enter pendingDecisions');

  // Even if cached locally, quick revalidation against conflicting live row MUST fail closed!
  const cached = InteractionDecision.decodeInteractionDecision(conflictingRow.interaction);
  cached.machine = 'm1';
  cached.session = 's1';
  model.decision = cached;
  await controller.answer('allow', {}, cached, () => true, false);
  assert.equal(posts.length, 0);
  assert.equal(model.error, 'request_updated');

  // AgentDecisionQueue rejects conflicting row in read()!
  const owner = {
    connected: true,
    profile: { manager: 'personal', id: 'hub-1' },
    connectionGeneration: () => 1,
    scope: () => 'hub-1/personal',
    owns: (g, s) => g === 1 && s === 'hub-1/personal',
    repo: () => repo,
    canApproveSession: () => true,
    operationBlocked: () => false
  };
  const root = {
    connectionGeneration: () => 1,
    scope: () => 'root',
    owns: (g, s) => g === 1 && s === 'root',
    directoryOwners: () => [owner],
    directoryOwnerFor: () => owner
  };
  const queue = new AgentDecisionQueue();
  await queue.reload(root);
  assert.equal(queue.cards.length, 0, 'AgentDecisionQueue.read must drop conflicting envelope vs nested ownership');
});

test('R2-6 (P1 #6 · REVIEW.md:56-61): 64-seed randomized interleaving model test with independent reference oracle enforces 0 unauthorized POSTs, 0 stale-GET overwrites, and 0 cross-session clobbers', async () => {
  function makeRng(seed) {
    let s = (seed * 2654435761) >>> 0;
    return () => {
      s = (Math.imul(1664525, s) + 1013904223) >>> 0;
      return s / 0x100000000;
    };
  }

  const oracleViolations = [];
  const metrics = {
    allowPosts: 0,
    denyPosts: 0,
    blockedAtDispatch: 0,
    blockedAtStaleGet: 0,
    blockedAtReviewTrue: 0,
    blockedAtOwnershipConflict: 0,
    blockedAtMissingLive: 0,
    staleOrdinaryGetDiscarded: 0,
    newerQuickCommitAfterOrdinary: 0,
    crossSessionPreservedChecks: 0
  };

  for (let seed = 1; seed <= 64; seed++) {
    const rng = makeRng(seed);
    const rowA = ResourceRow.from({ id: 'sA', session_id: 'sA', manager: 'personal', machine_id: 'm1' }, 'session');
    const rowB = ResourceRow.from({ id: 'sB', session_id: 'sB', manager: 'personal', machine_id: 'm1' }, 'session');

    // Authoritative server state for two cards across two sessions
    let occurrenceSeq = 1;
    let serverCards = {
      ixA: {
        exists: true,
        id: 'ixA',
        createdAt: `2026-12-28T16:00:0${occurrenceSeq}Z`,
        manager: 'personal',
        machine: 'm1',
        session: 'sA',
        requiresReview: false,
        cardRequiresReview: false,
        conflictEnvelope: false
      },
      ixB: {
        exists: true,
        id: 'ixB',
        createdAt: '2026-12-28T16:00:00Z',
        manager: 'personal',
        machine: 'm1',
        session: 'sB',
        requiresReview: false,
        cardRequiresReview: false,
        conflictEnvelope: false
      }
    };

    const serializeCard = (c) => {
      if (!c.exists) return null;
      // Real Go Hub wire format: omit requires_review when false, emit true when true!
      const inner = {
        id: c.id,
        manager: c.manager,
        machine_id: c.machine,
        session_id: c.session,
        kind: 'permission',
        status: 'open',
        tool_name: 'Read',
        created_at: c.createdAt
      };
      if (c.requiresReview) inner.requires_review = true;
      if (c.cardRequiresReview) inner.card = { requires_review: true };
      if (c.conflictEnvelope) {
        return {
          manager: 'foreign-mgr',
          machine_id: c.machine,
          session_id: c.session,
          interaction: inner
        };
      }
      return inner;
    };

    const snapshotServerRows = () =>
      [serializeCard(serverCards.ixA), serializeCard(serverCards.ixB)].filter(Boolean);

    // Explicit async queues so the PRNG controls EVERY GET completion order and EVERY mutations.begin() barrier!
    const pendingGets = [];
    const pendingBegins = [];
    let getIdSeq = 0;
    let nextGetKind = 'ordinary';

    // Independent reference oracle state per controller epoch (NEVER peeks at controller internals)
    let oracleEpoch = 1;
    let oracleCommittedOrder = 0;
    let oracleLastSnapshotRev = 0;
    let oracleAttentionRev = 0;
    let oracleKnownLive = new Map();

    const resetOracleEpoch = () => {
      oracleEpoch++;
      oracleCommittedOrder = ++getIdSeq;
      oracleLastSnapshotRev++;
      oracleKnownLive.clear();
    };

    const mutations = {
      async begin(path, method, payload, op) {
        let resolve;
        const promise = new Promise((r) => { resolve = r; });
        const parsed = JSON.parse(payload || '{}');
        const rec = { id: op || `op-${seed}-${pendingBegins.length}`, state: 'pending', path, method, payload };
        pendingBegins.push({
          rec,
          isAllow: parsed.allow === true,
          flippedToReviewDuringBegin: false,
          epochAtStart: oracleEpoch,
          oracleRevAtStart: oracleLastSnapshotRev,
          decisionAtBegin: model?.decision,
          resolve: () => resolve(rec)
        });
        return await promise;
      },
      async finish(rec, state) { rec.state = state; }
    };

    let currentGeneration = 1;
    let currentScopeManager = 'personal';
    const transport = {
      async request(path, method, payload, _op, _max, _timeout, extraHeaders) {
        if (method === 'GET' && path === '/api/v1/interactions') {
          const capturedRows = snapshotServerRows();
          const capturedTruth = structuredClone(serverCards);
          const order = ++getIdSeq;
          const kind = nextGetKind;
          const attentionRev = kind === 'ordinary' ? ++oracleAttentionRev : -1;
          const failGet = rng() < 0.08;
          let resolve;
          let reject;
          const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
          const entry = {
            order,
            kind,
            attentionRev,
            epochAtStart: oracleEpoch,
            revAtStart: oracleLastSnapshotRev,
            capturedRows,
            capturedTruth,
            failGet,
            complete: () => {
              if (entry.failGet) reject(new Error('network_blip'));
              else resolve(JSON.stringify({ interactions: capturedRows }));
            }
          };
          pendingGets.push(entry);
          return await promise;
        }
        if (method === 'POST' && path.includes('/interactions/') && path.endsWith('/resolve')) {
          const parsedBody = JSON.parse(payload || '{}');
          const id = decodeURIComponent(path.split('/')[4]);
          const hdrCreatedAt = extraHeaders?.['X-Persona-Interaction-Created-At'] || '';

          if (parsedBody.allow === true) {
            metrics.allowPosts++;
            // INDEPENDENT ORACLE INVARIANT #1 (recorded into outer oracleViolations, NEVER swallowed by HubRepository!):
            const known = oracleKnownLive.get(id);
            if (!known) {
              oracleViolations.push(`seed=${seed}: Allow POST fired for ${id} without live-verified oracle entry`);
            } else {
              if (known.requiresReview) oracleViolations.push(`seed=${seed}: Allow POST fired while oracle latest live snapshot has requires_review=true`);
              if (known.cardRequiresReview) oracleViolations.push(`seed=${seed}: Allow POST fired while oracle latest live snapshot has card.requires_review=true`);
              if (known.conflictEnvelope) oracleViolations.push(`seed=${seed}: Allow POST fired on conflicting envelope ownership`);
              if (known.manager !== currentScopeManager) oracleViolations.push(`seed=${seed}: Allow POST fired on foreign manager ${known.manager}`);
              if (hdrCreatedAt !== known.createdAt) oracleViolations.push(`seed=${seed}: Allow POST X-Persona-Interaction-Created-At mismatch (${hdrCreatedAt} !== ${known.createdAt})`);
            }
          } else if (parsedBody.allow === false) {
            metrics.denyPosts++;
            if (!hdrCreatedAt) {
              oracleViolations.push(`seed=${seed}: Deny POST omitted X-Persona-Interaction-Created-At header`);
            }
          }
          return JSON.stringify({ ok: true });
        }
        return JSON.stringify({ ok: true });
      }
    };

    let model;
    const repo = makeRealHubRepo(transport, mutations);
    // Allow independent concurrent GETs (readInteractionSnapshot vs fetchLiveCards) to complete in any PRNG order
    // while keeping real HubRepository.resolve -> HubRepository.call -> mutations.begin() -> dispatch() -> POST!
    repo.decisions = async () => JSON.parse(await transport.request('/api/v1/interactions', 'GET', '')).interactions;
    const fixture = makeControllerFixture(rowA, repo);
    model = fixture.model;
    const { controller, sessions, setPendingTarget } = fixture;
    sessions.set('m1:sB', rowB);
    model.connectionGeneration = () => currentGeneration;
    model.scope = () => `hub-1/${currentScopeManager}`;
    model.owns = (g, s) => g === currentGeneration && s === model.scope();

    const makeCachedDecisionForA = () => {
      const dec = InteractionDecision.decodeInteractionDecision({
        id: 'ixA',
        machine_id: 'm1',
        session_id: 'sA',
        kind: 'permission',
        tool_name: 'Read',
        created_at: serverCards.ixA.createdAt
      });
      dec.machine = 'm1';
      dec.session = 'sA';
      model.decision = dec;
      return dec;
    };

    const inFlightTasks = [];
    const trackTask = (label, promise, allowNetworkBlip = false) => {
      const wrapped = promise.catch((err) => {
        if (allowNetworkBlip && err instanceof Error && err.message === 'network_blip') return;
        oracleViolations.push(`seed=${seed}: unexpected rejection in ${label}: ${err?.message || String(err)}`);
      });
      inFlightTasks.push(wrapped);
    };
    const settleMicrotasks = async () => {
      for (let m = 0; m < 6; m++) await Promise.resolve();
    };

    const completeGetItem = async (item) => {
      const prevSnapA = controller.liveObservedCardSnapshots().find((s) => s.id === 'ixA');
      const wasReviewTrueBefore = prevSnapA?.requiresReview === true;
      const supersededAttention = item.kind === 'ordinary' && item.attentionRev !== oracleAttentionRev;
      const isStaleOrder = item.epochAtStart !== oracleEpoch || item.order < oracleCommittedOrder || supersededAttention;
      const newerQuickAfterMovedRev =
        !item.failGet &&
        !isStaleOrder &&
        item.kind === 'quick' &&
        item.revAtStart !== oracleLastSnapshotRev &&
        item.capturedTruth.ixA.exists &&
        !item.capturedTruth.ixA.conflictEnvelope &&
        item.capturedTruth.ixA.manager === currentScopeManager &&
        (item.capturedTruth.ixA.requiresReview || item.capturedTruth.ixA.cardRequiresReview);

      if (!item.failGet && !isStaleOrder) {
        oracleCommittedOrder = item.order;
        oracleLastSnapshotRev++;
        oracleKnownLive.clear();
        for (const card of [item.capturedTruth.ixA, item.capturedTruth.ixB]) {
          if (!card.exists || card.conflictEnvelope) continue;
          if (card.manager && card.manager !== currentScopeManager) continue;
          oracleKnownLive.set(card.id, structuredClone(card));
        }
      } else if (!item.failGet && isStaleOrder) {
        metrics.staleOrdinaryGetDiscarded++;
        if (wasReviewTrueBefore && item.epochAtStart === oracleEpoch) metrics.blockedAtStaleGet++;
      }

      item.complete();
      await settleMicrotasks();

      // INDEPENDENT ORACLE INVARIANT #2:
      // Completing a stale GET returning requires_review=false must NEVER overwrite a newer requires_review=true snapshot!
      if (isStaleOrder && wasReviewTrueBefore && item.epochAtStart === oracleEpoch) {
        const afterSnapA = controller.liveObservedCardSnapshots().find((s) => s.id === 'ixA');
        if (afterSnapA?.requiresReview !== true) {
          oracleViolations.push(`seed=${seed}: stale GET overwrote newer requires_review=true snapshot`);
        }
      }
      // INDEPENDENT ORACLE INVARIANT #2b (P0 #1):
      // A newer quick revalidation GET finishing AFTER an earlier ordinary GET moved liveSnapshotRevision
      // MUST STILL commit its authoritative requires_review=true into cache so retries stay blocked!
      if (newerQuickAfterMovedRev) {
        const afterSnapA = controller.liveObservedCardSnapshots().find((s) => s.id === 'ixA');
        if (afterSnapA?.requiresReview !== true) {
          oracleViolations.push(`seed=${seed}: newer quick GET with requires_review=true was discarded instead of updating cache`);
        } else {
          metrics.newerQuickCommitAfterOrdinary++;
        }
      }
    };

    // Run 50 randomized interleaved protocol steps per seed
    for (let step = 0; step < 50; step++) {
      const completeBeginItem = async (b) => {
        const beforeAllows = metrics.allowPosts;
        const onlyRevisionMatchBlocks =
          b.isAllow &&
          b.flippedToReviewDuringBegin &&
          b.epochAtStart === oracleEpoch &&
          b.decisionAtBegin !== undefined &&
          model.decision === b.decisionAtBegin &&
          b.decisionAtBegin.status === 'pending';
        b.resolve();
        await settleMicrotasks();
        if (onlyRevisionMatchBlocks && metrics.allowPosts === beforeAllows) {
          metrics.blockedAtDispatch++;
        }
      };

      const r = rng();

      if (r < 0.18) {
        const mut = rng();
        if (mut < 0.20) {
          serverCards.ixA.requiresReview = !serverCards.ixA.requiresReview;
        } else if (mut < 0.35) {
          serverCards.ixA.cardRequiresReview = !serverCards.ixA.cardRequiresReview;
        } else if (mut < 0.48) {
          serverCards.ixA.conflictEnvelope = !serverCards.ixA.conflictEnvelope;
        } else if (mut < 0.60) {
          serverCards.ixA.exists = !serverCards.ixA.exists;
        } else if (mut < 0.88) {
          occurrenceSeq++;
          serverCards.ixA.exists = true;
          serverCards.ixA.manager = currentScopeManager;
          serverCards.ixA.createdAt = `2026-12-28T16:00:${String(occurrenceSeq).padStart(2, '0')}Z`;
          serverCards.ixA.requiresReview = false;
          serverCards.ixA.cardRequiresReview = false;
          serverCards.ixA.conflictEnvelope = false;
        } else {
          serverCards.ixA.manager = serverCards.ixA.manager === 'personal' ? 'foreign-mgr' : 'personal';
        }
      } else if (r < 0.36) {
        nextGetKind = 'ordinary';
        trackTask('readInteractionSnapshot', controller.readInteractionSnapshot(), true);
        await settleMicrotasks();
      } else if (r < 0.58) {
        model.selected = rowA;
        if (!model.decision || model.decision.status !== 'open' || rng() < 0.4) {
          makeCachedDecisionForA();
        }
        const targetDec = model.decision;
        const action = rng() < 0.8 ? 'allow' : 'deny';
        const hadRequiresReviewInServer = serverCards.ixA.requiresReview || serverCards.ixA.cardRequiresReview;
        const hadConflict = serverCards.ixA.conflictEnvelope;
        const hadMissing = !serverCards.ixA.exists;
        const prevAllows = metrics.allowPosts;
        nextGetKind = 'quick';
        const p = controller.answer(action, {}, targetDec, () => true, false).then(() => {
          if (action === 'allow' && metrics.allowPosts === prevAllows && model.error === 'request_updated') {
            if (hadRequiresReviewInServer) metrics.blockedAtReviewTrue++;
            if (hadConflict) metrics.blockedAtOwnershipConflict++;
            if (hadMissing) metrics.blockedAtMissingLive++;
          }
        });
        trackTask('answer', p, false);
        await settleMicrotasks();
        if (pendingBegins.length > 0 && rng() < 0.35) {
          const lastB = pendingBegins[pendingBegins.length - 1];
          if (lastB.isAllow && !lastB.flippedToReviewDuringBegin && lastB.epochAtStart === oracleEpoch && rng() < 0.5) {
            serverCards.ixA.exists = true;
            serverCards.ixA.conflictEnvelope = false;
            serverCards.ixA.manager = currentScopeManager;
            serverCards.ixA.requiresReview = true;
            nextGetKind = 'ordinary';
            trackTask('readInteractionSnapshot', controller.readInteractionSnapshot(), true);
            await settleMicrotasks();
            const newestGet = pendingGets.pop();
            if (newestGet) {
              newestGet.failGet = false;
              await completeGetItem(newestGet);
              lastB.flippedToReviewDuringBegin = true;
            }
          }
          pendingBegins.pop();
          await completeBeginItem(lastB);
        }
      } else if (r < 0.72 && pendingGets.length > 0) {
        const idx = Math.floor(rng() * pendingGets.length);
        const item = pendingGets.splice(idx, 1)[0];
        await completeGetItem(item);
      } else if (r < 0.89 && pendingBegins.length > 0) {
        const activeAllowIdx = pendingBegins.findIndex((x) => x.isAllow && x.epochAtStart === oracleEpoch);
        const idx = activeAllowIdx >= 0 ? activeAllowIdx : Math.floor(rng() * pendingBegins.length);
        const b = pendingBegins[idx];
        // While an Allow is parked inside mutations.begin() (with current() STILL true on the same decision!),
        // commit a fresh readInteractionSnapshot() flipping requires_review=true ~40% of the time BEFORE resolving begin(),
        // so ONLY dispatch()'s liveSnapshotRevision check stands between it and an unauthorized Allow POST!
        if (b.isAllow && !b.flippedToReviewDuringBegin && b.epochAtStart === oracleEpoch && rng() < 0.40) {
          serverCards.ixA.exists = true;
          serverCards.ixA.conflictEnvelope = false;
          serverCards.ixA.manager = currentScopeManager;
          serverCards.ixA.requiresReview = true;
          nextGetKind = 'ordinary';
          trackTask('readInteractionSnapshot', controller.readInteractionSnapshot(), true);
          await settleMicrotasks();
          const newestGet = pendingGets.pop();
          if (newestGet) {
            newestGet.failGet = false;
            await completeGetItem(newestGet);
            b.flippedToReviewDuringBegin = true;
          }
          if (rng() < 0.25) continue;
        }
        pendingBegins.splice(idx, 1);
        await completeBeginItem(b);
      } else if (r < 0.91) {
        const beforeA = controller.liveObservedCardSnapshots().find((s) => s.id === 'ixA');
        model.selected = rowB;
        const bRow = serializeCard(serverCards.ixB);
        controller.replacePendingDecisions(bRow ? [bRow] : [], rowB, 'm1:sB', currentGeneration, model.scope(), 0);
        oracleCommittedOrder = ++getIdSeq;
        oracleLastSnapshotRev++;
        oracleKnownLive.delete('ixB');
        if (serverCards.ixB.exists && !serverCards.ixB.conflictEnvelope && serverCards.ixB.manager === currentScopeManager) {
          oracleKnownLive.set('ixB', structuredClone(serverCards.ixB));
        }
        const afterA = controller.liveObservedCardSnapshots().find((s) => s.id === 'ixA');
        if (JSON.stringify(afterA) !== JSON.stringify(beforeA)) {
          oracleViolations.push(`seed=${seed}: replacePendingDecisions(sB) clobbered session A live snapshot`);
        }
        metrics.crossSessionPreservedChecks++;
        model.selected = rowA;
        model.pendingDecisions = [];
        model.decision = undefined;
        setPendingTarget('');
      } else if (r < 0.97) {
        // Concurrent race pair: cold cache -> launch ordinary GET (readOrder N), flip server requires_review, launch quick Allow (readOrder N+1);
        // leave both in pendingGets so the PRNG completes them in randomized order (exercises both P0 #1 and P1 #2!).
        controller.clearLiveObservedInteractions();
        resetOracleEpoch();
        serverCards.ixA.exists = true;
        serverCards.ixA.conflictEnvelope = false;
        serverCards.ixA.manager = currentScopeManager;
        serverCards.ixA.requiresReview = false;
        serverCards.ixA.cardRequiresReview = false;
        nextGetKind = 'ordinary';
        trackTask('readInteractionSnapshot', controller.readInteractionSnapshot(), true);
        await settleMicrotasks();
        serverCards.ixA.requiresReview = true;
        model.selected = rowA;
        const targetDec = makeCachedDecisionForA();
        nextGetKind = 'quick';
        trackTask('answer', controller.answer('allow', {}, targetDec, () => true, false), false);
        await settleMicrotasks();
        if (pendingGets.length >= 2 && rng() < 0.5) {
          const quickItem = pendingGets.pop();
          const ordItem = pendingGets.pop();
          ordItem.failGet = false;
          quickItem.failGet = false;
          await completeGetItem(ordItem);
          await completeGetItem(quickItem);
        }
      } else {
        if (rng() < 0.75) {
          controller.clearLiveObservedInteractions();
        } else {
          currentGeneration++;
        }
        resetOracleEpoch();
      }
    }

    // Drain any remaining pending GETs and mutations.begin() barriers cleanly
    while (pendingGets.length > 0 || pendingBegins.length > 0) {
      while (pendingGets.length > 0) {
        await completeGetItem(pendingGets.shift());
      }
      while (pendingBegins.length > 0) {
        const b = pendingBegins.shift();
        const beforeAllows = metrics.allowPosts;
        const onlyRevisionMatchBlocks =
          b.isAllow &&
          b.flippedToReviewDuringBegin &&
          b.epochAtStart === oracleEpoch &&
          b.decisionAtBegin !== undefined &&
          model.decision === b.decisionAtBegin &&
          b.decisionAtBegin.status === 'pending';
        b.resolve();
        await settleMicrotasks();
        if (onlyRevisionMatchBlocks && metrics.allowPosts === beforeAllows) {
          metrics.blockedAtDispatch++;
        }
      }
    }
    await Promise.all(inFlightTasks);
  }

  // Assert ZERO oracle violations across all 64 seeds (no swallowed transport assertions!)
  assert.deepEqual(oracleViolations, [], 'independent reference oracle reported invariant violations');

  // Anti-vacuity checks: verify all critical branches actually executed across the 64 seeds!
  assert.ok(metrics.allowPosts > 0, `expected valid Allow POSTs > 0, got ${metrics.allowPosts}`);
  assert.ok(metrics.denyPosts > 0, `expected valid Deny POSTs > 0, got ${metrics.denyPosts}`);
  assert.ok(metrics.blockedAtDispatch > 0, `expected dispatch-time snapshot-revision blocks > 0, got ${metrics.blockedAtDispatch}`);
  assert.ok(metrics.blockedAtStaleGet > 0, `expected stale-GET-over-requires_review blocks > 0, got ${metrics.blockedAtStaleGet}`);
  assert.ok(metrics.blockedAtReviewTrue > 0, `expected review-blocked Allows > 0, got ${metrics.blockedAtReviewTrue}`);
  assert.ok(metrics.blockedAtOwnershipConflict > 0, `expected ownership-conflict blocks > 0, got ${metrics.blockedAtOwnershipConflict}`);
  assert.ok(metrics.blockedAtMissingLive > 0, `expected missing-live-row blocks > 0, got ${metrics.blockedAtMissingLive}`);
  assert.ok(metrics.staleOrdinaryGetDiscarded > 0, `expected stale GET discards > 0, got ${metrics.staleOrdinaryGetDiscarded}`);
  assert.ok(metrics.newerQuickCommitAfterOrdinary > 0, `expected newer quick GET requires_review=true commits after ordinary GET > 0, got ${metrics.newerQuickCommitAfterOrdinary}`);
  assert.ok(metrics.crossSessionPreservedChecks > 0, `expected cross-session preservation checks > 0`);
});

// ============================================================================
// Round-3 Surgical Verification Fixes (2 P0 + 3 P1)
// ============================================================================

test('R3-1 (P0 #1): newer quick revalidation returning requires_review=true after older safe ordinary GET MUST commit to cache so retries stay blocked', async () => {
  const row = ResourceRow.from({ id: 's1', session_id: 's1', manager: 'personal', machine_id: 'm1' }, 'session');
  let resolveOrdinary;
  let resolveQuick;
  let ordinaryEnteredResolve;
  let quickEnteredResolve;
  const ordinaryEntered = new Promise((r) => { ordinaryEnteredResolve = r; });
  const quickEntered = new Promise((r) => { quickEnteredResolve = r; });
  const ordinaryPromise = new Promise((r) => { resolveOrdinary = r; });
  const quickPromise = new Promise((r) => { resolveQuick = r; });
  let getCount = 0;
  const posts = [];

  const repo = {
    async decisions() {
      getCount++;
      if (getCount === 1) {
        ordinaryEnteredResolve();
        return await ordinaryPromise;
      }
      quickEnteredResolve();
      return await quickPromise;
    },
    async resolve(req, opt) {
      posts.push({ id: req.id, opt });
      return {};
    }
  };
  const { model, controller } = makeControllerFixture(row, repo);
  const cached = InteractionDecision.decodeInteractionDecision({
    id: 'ix-p0-1',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T17:00:00Z'
  });
  cached.machine = 'm1';
  cached.session = 's1';
  model.decision = cached;

  // 1) Ordinary GET starts FIRST (readOrder=1)
  const ordinaryRead = controller.readInteractionSnapshot();
  await ordinaryEntered;

  // 2) Quick Allow starts SECOND -> launches quick revalidation GET (readOrder=2)
  const firstAllow = controller.answer('allow', {}, cached, () => true, false);
  await quickEntered;

  // 3) Older ordinary GET (readOrder=1) finishes FIRST with safe row (requires_review omitted -> false)
  resolveOrdinary([{
    id: 'ix-p0-1',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T17:00:00Z'
  }]);
  await ordinaryRead;
  assert.equal(controller.liveObservedCardSnapshots().find((s) => s.id === 'ix-p0-1')?.requiresReview, false);

  // 4) Newer quick revalidation GET (readOrder=2) finishes SECOND with requires_review=true!
  resolveQuick([{
    id: 'ix-p0-1',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T17:00:00Z',
    requires_review: true
  }]);
  await firstAllow;

  assert.equal(posts.length, 0, 'first Allow must fail closed');
  assert.equal(model.error, 'request_updated');
  const cachedAfter = controller.liveObservedCardSnapshots().find((s) => s.id === 'ix-p0-1');
  assert.equal(cachedAfter?.requiresReview, true, 'newer quick GET MUST commit requires_review=true into cache');

  // 5) Retry quick Allow MUST ALSO fail closed without trusting the older safe ordinary GET!
  model.error = '';
  const getsBeforeRetry = getCount;
  await controller.answer('allow', {}, cached, () => true, false);
  assert.equal(getCount, getsBeforeRetry, 'cached requires_review=true immediately blocks retry');
  assert.equal(posts.length, 0, 'retry must NEVER POST after newer quick GET saw requires_review=true');
  assert.equal(model.error, 'request_updated');
});

test('R3-2 (P0 #2): AgentCardPayload parses data.interaction.created_at and HeadlessHubService.resolveDecision NEVER fabricates missing occurrence on Allow or Question Choice', async () => {
  // AgentCardPayload extracts data.interaction.created_at & data.interaction.createdAt
  const fromDataIx = AgentCardPayload.parseAgentCardPayload({
    cardType: 'approval',
    decisionId: 'dec-data-ix',
    decisionKind: 'permission',
    canApproveInline: true,
    data: { interaction: { created_at: '2026-12-28T17:10:00Z' } }
  });
  assert.equal(fromDataIx.createdAt, '2026-12-28T17:10:00Z');

  const fromDataIxCamel = AgentCardPayload.parseAgentCardPayload({
    cardType: 'question',
    decisionId: 'dec-data-ix-2',
    decisionKind: 'question',
    data: { interaction: { createdAt: '2026-12-28T17:11:00Z' } }
  });
  assert.equal(fromDataIxCamel.createdAt, '2026-12-28T17:11:00Z');

  // HeadlessHubService.resolveDecision with empty/missing occurrence MUST fail closed without fabricating from same-ID live replacement
  const calls = [];
  const svc = Object.create(HeadlessHubService.prototype);
  svc.isDeviceLocked = async () => false;
  svc.openConnection = async () => ({
    profile: { id: 'hub-1', manager: 'personal' },
    host: 'hub.test',
    transport: { close() {} }
  });
  svc.requestJson = async (_conn, path, method = 'GET', body, _op, _target, extraHeaders) => {
    calls.push({ path, method, body, headers: extraHeaders });
    if (path === '/api/v1/interactions') {
      return {
        interactions: [{
          id: 'dec-reused',
          kind: 'permission',
          status: 'open',
          tool_name: 'Read',
          tool_input: { file_path: '/workspace/notes.txt' },
          created_at: '2026-12-28T18:00:00Z'
        }]
      };
    }
    return { ok: true };
  };

  // Missing occurrence on Allow -> fail closed BEFORE any GET or POST!
  await assert.rejects(
    () => svc.resolveDecision('dec-reused', { allow: true }, false, 'hub-1', 'personal', '', false),
    (err) => err instanceof HeadlessHubFailure && err.code === 'xiaoyi_needs_screen'
  );
  assert.equal(calls.length, 0, 'missing occurrence on Allow must fail closed without fabricating from live replacement');

  // Missing occurrence on Question Choice -> fail closed BEFORE any GET or POST!
  await assert.rejects(
    () => svc.resolveDecision('dec-reused', { answers: { q0: 'Yes' } }, false, 'hub-1', 'personal', undefined, false),
    (err) => err instanceof HeadlessHubFailure && err.code === 'xiaoyi_needs_screen'
  );
  assert.equal(calls.length, 0, 'missing occurrence on Question Choice must fail closed');

  // Question Choice WITH mismatched occurrence -> revalidates and fails closed (0 POSTs)!
  await assert.rejects(
    () => svc.resolveDecision('dec-reused', { answers: { q0: 'Yes' } }, false, 'hub-1', 'personal', '2026-12-28T17:00:00Z', false),
    (err) => err instanceof HeadlessHubFailure && err.code === 'xiaoyi_needs_screen'
  );
  assert.deepEqual(calls.map((c) => `${c.method} ${c.path}`), ['GET /api/v1/interactions']);

  // Question Choice WITH matching occurrence -> revalidates and forwards X-Persona-Interaction-Created-At verbatim!
  calls.length = 0;
  await svc.resolveDecision('dec-reused', { answers: { q0: 'Yes' } }, false, 'hub-1', 'personal', '2026-12-28T18:00:00Z', false);
  assert.deepEqual(calls.map((c) => `${c.method} ${c.path}`), [
    'GET /api/v1/interactions',
    'POST /api/v1/interactions/dec-reused/resolve'
  ]);
  assert.equal(calls[1].headers?.['X-Persona-Interaction-Created-At'], '2026-12-28T18:00:00Z');
});

test('R3-3 (P1 #3): refreshDecisions() replacing decision during mutations.begin() reverts operationState, sets request_updated, preserves replacement decision, and prevents ShellHoverDeck false success toast for BOTH Allow and Deny', async () => {
  const deckSrc = readMain('ets/components/ShellHoverDeck.ets');
  const start = deckSrc.indexOf('export struct ShellHoverDeck');
  const end = deckSrc.indexOf('  @Builder hoverDeckPill(');
  const deckBody = deckSrc
    .slice(start, end)
    .replace('export struct ShellHoverDeck', 'class HoverDeckR3Harness')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');
  const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');

  for (const approve of [true, false]) {
    const row = ResourceRow.from({ id: 's1', session_id: 's1', manager: 'personal', machine_id: 'm1' }, 'session');
    row.group = 'hub-1';
    let liveHubRows = [{
      id: 'ix-swap',
      manager: 'personal',
      machine_id: 'm1',
      session_id: 's1',
      kind: 'permission',
      tool_name: 'Read',
      summary: 'Read README',
      created_at: '2026-12-28T17:20:00Z'
    }];
    let beginGateResolve;
    let beginEnteredResolve;
    const beginGate = new Promise((r) => { beginGateResolve = r; });
    const beginEntered = new Promise((r) => { beginEnteredResolve = r; });
    const httpPosts = [];

    const mutations = {
      async begin(path, method, payload, op) {
        beginEnteredResolve();
        await beginGate;
        return { id: op || 'op-swap', state: 'pending', path, method, payload };
      },
      async finish(rec, state) { rec.state = state; }
    };
    const transport = {
      async request(path, method, payload, _op, _max, _timeout, extraHeaders) {
        if (method === 'GET' && path === '/api/v1/interactions') {
          return JSON.stringify({ interactions: structuredClone(liveHubRows) });
        }
        if (method === 'POST') httpPosts.push({ path, payload, headers: extraHeaders });
        return JSON.stringify({ ok: true });
      }
    };
    const repo = makeRealHubRepo(transport, mutations);
    const { model, controller } = makeControllerFixture(row, repo);
    model.answer = (choice, values, expected, admit, fromCard) => controller.answer(choice, values, expected, admit, fromCard);

    await controller.refreshDecisions();
    const initialDec = model.decision;
    assert.ok(initialDec);

    const toasts = [];
    const HoverDeckR3Harness = new Function(
      'Wire', 'util', 'Colors', 'tr', 'trError', 'Haptics', 'toastCenter', 'sessionDisplayTitle',
      'resolveHoverFlexContext', 'collectAllFleetSwarmEntries', 'summarizeActiveFleetSwarms',
      'activeRecordingsStore', 'urgentCallCenter', 'interactionCanSubmit', 'interactionRequiresCardInput',
      'interactionRequiresNonReviewCardInput', 'interactionRequiresFullCardReview', 'interactionSupervisorHeld',
      'payloadRequiresReview', 'interactionOwnerApprovalPhrase', 'interactionIsSecretHandoff',
      'interactionIsSecretRun', 'interactionOutwardWrite', 'interactionIsActionBatchProposal',
      'interactionRawData', 'interactionToolName',
      stripTypeScriptTypes(deckBody + '\n}', { mode: 'transform' }) + '\nreturn HoverDeckR3Harness;'
    )(
      Wire, { generateRandomUUID: () => `op-r3-3-${approve ? 'allow' : 'deny'}` }, { link: '#007aff', danger: '#ff3b30' },
      (k) => k, (k) => k, { tap() {}, success() {}, warning() {}, error() {} },
      { success: (m) => toasts.push({ kind: 'success', m }), error: (m) => toasts.push({ kind: 'error', m }) },
      (t) => t, () => ({ mode: 'approval', queueOverflowCount: 0 }), () => [],
      () => ({ activeCount: 0, workingCount: 0, workerCount: 0 }), { recordings: [] },
      { hasActiveCall: () => false, elapsedSeconds: 0, activeCall: undefined },
      InteractionDecision.interactionCanSubmit, InteractionDecision.interactionRequiresCardInput,
      InteractionDecision.interactionRequiresNonReviewCardInput, InteractionDecision.interactionRequiresFullCardReview,
      InteractionDecision.interactionSupervisorHeld, QuickApprovalMod.payloadRequiresReview,
      InteractionDecision.interactionOwnerApprovalPhrase, InteractionDecision.interactionIsSecretHandoff,
      InteractionDecision.interactionIsSecretRun, InteractionDecision.interactionOutwardWrite,
      InteractionDecision.interactionIsActionBatchProposal, InteractionDecision.interactionRawData,
      InteractionDecision.interactionToolName
    );
    const deck = new HoverDeckR3Harness();
    deck.mounted = true;
    deck.hoverActive = true;
    deck.model = model;
    deck.detailModel = model;
    deck.hoverDecisions = new AgentDecisionQueue();

    const hoverExec = deck.executeHoverQuickApproval(approve, {
      source: 'active',
      row,
      title: 'Session',
      preview: 'Read README',
      decision: initialDec,
      canQuickDecide: true,
      canQuickDeny: true
    });
    await beginEntered;

    // Mid-mutations.begin(): refreshDecisions() replaces model.pendingDecisions with a NEW Decision object carrying requires_review=true!
    liveHubRows = [{
      id: 'ix-swap',
      manager: 'personal',
      machine_id: 'm1',
      session_id: 's1',
      kind: 'permission',
      tool_name: 'Read',
      summary: 'Read README (upgraded)',
      created_at: '2026-12-28T17:20:00Z',
      requires_review: true
    }];
    await controller.refreshDecisions();
    const replacementDec = model.decision;
    assert.notEqual(replacementDec, initialDec, `approve=${approve}: refreshDecisions must install a replacement Decision instance`);

    beginGateResolve();
    await hoverExec;

    assert.equal(httpPosts.length, 0, `approve=${approve}: must NOT fire HTTP POST after decision replacement during mutations.begin()`);
    assert.equal(model.operationState, '', `approve=${approve}: operationState must be reverted out of pending`);
    assert.equal(model.error, 'request_updated', `approve=${approve}: model.error must be set to request_updated`);
    assert.equal(replacementDec.status, 'open', `approve=${approve}: replacement Decision object must stay untouched`);
    assert.equal(toasts.filter((t) => t.kind === 'success').length, 0, `approve=${approve}: ShellHoverDeck must NEVER toast success`);
    assert.equal(toasts.at(-1)?.kind, 'error', `approve=${approve}: ShellHoverDeck must show error toast`);
    assert.equal(toasts.at(-1)?.m, 'request_updated');
  }
});

test('R3-4 (P1 #4): loadChat() passing a discarded stale ordinary readInteractionSnapshot() [] to replacePendingDecisions() preserves newer session snapshots and pending cards', async () => {
  const row = ResourceRow.from({ id: 's1', session_id: 's1', manager: 'personal', machine_id: 'm1' }, 'session');
  let resolveStaleLoadChatGet;
  let resolveNewerQuickGet;
  let staleEnteredResolve;
  let quickEnteredResolve;
  const staleEntered = new Promise((r) => { staleEnteredResolve = r; });
  const quickEntered = new Promise((r) => { quickEnteredResolve = r; });
  const stalePromise = new Promise((r) => { resolveStaleLoadChatGet = r; });
  const quickPromise = new Promise((r) => { resolveNewerQuickGet = r; });
  let getCount = 0;

  const repo = {
    async decisions() {
      getCount++;
      if (getCount === 1) {
        staleEnteredResolve();
        return await stalePromise;
      }
      quickEnteredResolve();
      return await quickPromise;
    },
    async resolve() { return {}; }
  };
  const { model, controller } = makeControllerFixture(row, repo);

  // Seed existing pending card on session s1
  const existingRow = {
    id: 'ix-loadchat',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Bash',
    created_at: '2026-12-28T17:30:00Z'
  };
  controller.replacePendingDecisions([existingRow], row, 'm1:s1', 1, 'hub-1/personal', 0);
  assert.equal(model.pendingDecisions.length, 1);
  // Clear live-observed cache (simulating launch-restored card before live catch-up) so quick Allow triggers fetchLiveCards()
  controller.clearLiveObservedInteractions();

  // Simulate loadChat() (ClientModel.ets:3407-3410): captures attentionReadRevision and starts readInteractionSnapshot() FIRST!
  const loadChatPromise = controller.readInteractionSnapshot();
  await staleEntered;

  // Meanwhile, quick revalidation runs SECOND and commits newer requires_review=true snapshot!
  const allowAttempt = controller.answer('allow', {}, model.decision, () => true, false);
  await quickEntered;
  resolveNewerQuickGet([{ ...existingRow, requires_review: true }]);
  await allowAttempt;
  assert.equal(controller.liveObservedCardSnapshots().find((s) => s.id === 'ix-loadchat')?.requiresReview, true);

  // Now loadChat()'s stale ordinary GET finishes -> readInteractionSnapshot() discards it and returns tagged []!
  resolveStaleLoadChatGet([existingRow]);
  const returnedRows = await loadChatPromise;
  assert.deepEqual(returnedRows, []);

  // loadChat() passes returnedRows straight to replacePendingDecisions() (without checking lastAppliedAttentionRevision):
  // ClientInteractionController MUST recognize the discarded snapshot and leave BOTH pendingDecisions and liveObservedCardSnapshots intact!
  controller.replacePendingDecisions(returnedRows, row, 'm1:s1', 1, 'hub-1/personal', 0);
  assert.equal(model.pendingDecisions.length, 1, 'discarded stale GET must NOT wipe model.pendingDecisions');
  assert.equal(model.pendingDecisions[0].id, 'ix-loadchat');
  assert.equal(
    controller.liveObservedCardSnapshots().find((s) => s.id === 'ix-loadchat')?.requiresReview,
    true,
    'discarded stale GET must NOT wipe newer requires_review=true live snapshot'
  );
});

test('R4-1 (P0 #1): refreshDecisions() -> replacePendingDecisions() preserves originating readOrder instead of minting a fresh readOrder, so a newer quick GET carrying requires_review=true commits and blocks retries', async () => {
  const row = ResourceRow.from({ id: 's1', session_id: 's1', manager: 'personal', machine_id: 'm1' }, 'session');
  let resolveRefresh;
  let resolveQuick;
  let refreshEnteredResolve;
  let quickEnteredResolve;
  const refreshEntered = new Promise((r) => { refreshEnteredResolve = r; });
  const quickEntered = new Promise((r) => { quickEnteredResolve = r; });
  const refreshPromise = new Promise((r) => { resolveRefresh = r; });
  const quickPromise = new Promise((r) => { resolveQuick = r; });
  let getCount = 0;
  const posts = [];

  const repo = {
    async decisions() {
      getCount++;
      if (getCount === 1) {
        refreshEnteredResolve();
        return await refreshPromise;
      }
      quickEnteredResolve();
      return await quickPromise;
    },
    async resolve(req, opt) {
      posts.push({ id: req.id, opt });
      return {};
    }
  };
  const { model, controller } = makeControllerFixture(row, repo);
  const cached = InteractionDecision.decodeInteractionDecision({
    id: 'ix-r4-refresh',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T18:00:00Z'
  });
  cached.machine = 'm1';
  cached.session = 's1';
  model.decision = cached;

  // 1) refreshDecisions() starts FIRST (readOrder=1)
  const refreshTask = controller.refreshDecisions();
  await refreshEntered;

  // 2) Quick Allow starts SECOND -> fetchLiveCards() starts at readOrder=2
  const firstAllow = controller.answer('allow', {}, cached, () => true, false);
  await quickEntered;

  // 3) Older refreshDecisions() (readOrder=1) completes FIRST (safe) and runs replacePendingDecisions()!
  // It MUST preserve readOrder=1 (NOT mint readOrder=3!).
  resolveRefresh([{
    id: 'ix-r4-refresh',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T18:00:00Z'
  }]);
  await refreshTask;
  assert.equal(model.pendingDecisions.length, 1);
  assert.equal(controller.liveObservedCardSnapshots().find((s) => s.id === 'ix-r4-refresh')?.requiresReview, false);

  // 4) Newer quick revalidation GET (readOrder=2) completes SECOND with requires_review=true!
  // Because replacePendingDecisions() did not mint readOrder=3, readOrder=2 >= liveCommittedReadOrder=1 commits requires_review=true!
  resolveQuick([{
    id: 'ix-r4-refresh',
    manager: 'personal',
    machine_id: 'm1',
    session_id: 's1',
    kind: 'permission',
    tool_name: 'Read',
    created_at: '2026-12-28T18:00:00Z',
    requires_review: true
  }]);
  await firstAllow;

  assert.equal(posts.length, 0);
  assert.equal(model.error, 'request_updated');
  assert.equal(
    controller.liveObservedCardSnapshots().find((s) => s.id === 'ix-r4-refresh')?.requiresReview,
    true,
    'newer quick GET (readOrder=2) must NOT be discarded by refreshDecisions() -> replacePendingDecisions()'
  );

  // 5) Retry quick Allow against the refreshed pending decision MUST ALSO fail closed (0 POSTs)!
  model.error = '';
  const getsBeforeRetry = getCount;
  await controller.answer('allow', {}, model.decision, () => true, false);
  assert.equal(getCount, getsBeforeRetry);
  assert.equal(posts.length, 0, 'retry must NEVER send {"allow":true} after newer quick GET returned requires_review=true');
  assert.equal(model.error, 'request_updated');
});
