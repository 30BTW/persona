import test from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'sender-perm:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport' || specifier.endsWith('/platform/HubTransport')) {
      return { url: 'sender-perm:transport', shortCircuit: true };
    }
    if (specifier === '../platform/LocalStore' || specifier.endsWith('/platform/LocalStore')) {
      return { url: 'sender-perm:local', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('../core/')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'sender-perm:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export const util = { generateRandomUUID: () => 'op-synthetic-1' };`
      };
    }
    if (url === 'sender-perm:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '', rawBody = '') {
              super(code);
              this.status = status;
              this.code = code;
              this.resultUnknown = resultUnknown;
              this.resultPending = resultPending;
              this.userMessage = userMessage;
              this.rawBody = rawBody;
            }
          }
          export class EndpointConfig {
            constructor(baseUrl = 'https://hub.example.test', hubId = 'hub-1', token = '', pin = '', managerId = 'work') {
              Object.assign(this, { baseUrl, hubId, token, pin, managerId });
            }
          }
          export class HubTransport {
            constructor(config) { this.config = config; }
            async request(path, method = 'GET', body = '', op = '') {
              const out = await globalThis.__senderPermRequest({ path, method, body: body ? JSON.parse(body) : {}, op });
              return JSON.stringify(out ?? {});
            }
            close() {}
          }
        `
      };
    }
    if (url === 'sender-perm:local') {
      return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    }
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(src), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  draftSha256,
  normalizeDraftLineEndings,
  sha256Hex
} = await import('../entry/src/main/ets/core/DraftSha256.ts');

const {
  parseSenderOptions,
  resolveOutboundSenderState,
  permissionOffersAlways,
  permissionAnsweredEcho,
  isPermissionTextEdited,
  outboundSenderErrorKey
} = await import('../entry/src/main/ets/core/OutboundSenders.ts');

const {
  decodeInteractionDecision,
  interactionSenderOptions,
  interactionHasSenderOptions,
  interactionDefaultSender,
  interactionHasEditableText,
  interactionEditableText,
  interactionVoiceLintReport,
  interactionHasVoiceLintHardBlocks,
  interactionDraftSha256,
  interactionOccurrenceKey,
  interactionSenderState,
  interactionPermissionOffersAlways,
  interactionCanUseOwnerApprovalPhrase,
  interactionPermissionAnsweredEcho,
  interactionRequiresCardInput,
  interactionSessionAllowance,
  interactionResolution,
  interactionHistoryResolution,
  interactionOutboundBodyReview,
  interactionOutboundBodyBlocked,
  interactionOutwardCard,
  TRUNCATED_REVIEW_ACK_KEY
} = await import('../entry/src/main/ets/models/InteractionDecision.ets');
const { interactionOutwardCard: wireInteractionOutwardCard, quickApprovalSnapshotFromWire, canQuickAnswerCard, guardQuickApproval, outwardMessageChannel } = await import('../entry/src/main/ets/core/QuickApprovalGuard.ts');

const { AgentDecisionCard, AgentDecisionQueue } = await import('../entry/src/main/ets/models/AgentDecisionQueue.ets');
const { InteractionHistoryModel } = await import('../entry/src/main/ets/models/InteractionHistory.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { EndpointConfig, HttpFailure } = await import('sender-perm:transport');
const { Decision, ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const DecisionModel = await import('../entry/src/main/ets/models/InteractionDecision.ets');
const OutboundSendersModel = await import('../entry/src/main/ets/core/OutboundSenders.ts');
const { buildApprovalPayload, parseXiaoYiInteraction } = await import('../entry/src/main/ets/core/XiaoYiActions.ts');
const { parseAgentCardPayload, evaluateInteractiveApprovalSafety } = await import('../entry/src/main/ets/core/AgentCardPayload.ts');

function makePermissionDecision(extra = {}) {
  return decodeInteractionDecision({
    id: 'perm-1',
    kind: 'permission',
    status: 'open',
    tool_name: 'messenger_send',
    summary: 'Send update to team group',
    created_at: '2026-12-01T10:00:00Z',
    always_honored: true,
    ...extra
  });
}

const BOT_ENABLED = {
  key: 'bot:release',
  label: 'Release Bot',
  detail: 'Workspace app',
  connector: 'larkcli',
  identity: 'bot',
  chat_scope: 'group',
  available: true,
  hint: 'Recommended for group notifications'
};

const USER_ENABLED_WITH_HINT = {
  key: 'user:personal',
  label: 'Personal Account',
  detail: 'Signed in',
  connector: 'lark',
  identity: 'user',
  chat_scope: 'owner_dm',
  available: true,
  hint: 'Bot cannot post in direct chats'
};

const BOT_DISABLED = {
  key: 'bot:release',
  label: 'Release Bot',
  connector: 'larkcli',
  identity: 'bot',
  chat_scope: 'group',
  available: false,
  unavailable_reason: 'Bot is not a member of this group'
};

test('parses sender_options supporting both disabled:true and available:false plus hint and unavailable_reason', () => {
  const parsed = parseSenderOptions([
    BOT_ENABLED,
    BOT_DISABLED,
    { key: 'user:alt', label: 'Alt User', identity: 'user', disabled: true, unavailable_reason: 'Session expired' }
  ]);
  assert.equal(parsed.length, 3);
  assert.equal(parsed[0].disabled, false);
  assert.equal(parsed[0].available, true);
  assert.equal(parsed[0].hint, 'Recommended for group notifications');
  assert.equal(parsed[1].disabled, true);
  assert.equal(parsed[1].available, false);
  assert.equal(parsed[1].unavailableReason, 'Bot is not a member of this group');
  assert.equal(parsed[2].disabled, true);
  assert.equal(parsed[2].unavailableReason, 'Session expired');
});

test('strict Non-Auto-Promotion: missing, unknown, or disabled default_sender never promotes to user or enables Allow', () => {
  const options = parseSenderOptions([BOT_DISABLED, USER_ENABLED_WITH_HINT]);

  // Disabled default stays selected to surface unavailableReason, canSend remains false (no silent promotion to user).
  const disabledDefault = resolveOutboundSenderState(options, 'bot:release', '');
  assert.equal(disabledDefault.selectedKey, 'bot:release');
  assert.equal(disabledDefault.isSelectedDisabled, true);
  assert.equal(disabledDefault.effectiveKey, '');
  assert.equal(disabledDefault.canSend, false);
  assert.equal(disabledDefault.isPersonalIdentity, false);
  assert.equal(disabledDefault.unavailableReason, 'Bot is not a member of this group');

  // Missing default leaves nothing selected, canSend remains false.
  const emptyDefault = resolveOutboundSenderState(options, '', '');
  assert.equal(emptyDefault.selectedKey, '');
  assert.equal(emptyDefault.effectiveKey, '');
  assert.equal(emptyDefault.needsExplicitPick, true);
  assert.equal(emptyDefault.canSend, false);

  // Unknown default never falls back to user.
  const unknownDefault = resolveOutboundSenderState(options, 'bot:nonexistent', '');
  assert.equal(unknownDefault.selectedKey, '');
  assert.equal(unknownDefault.canSend, false);

  // Explicitly attempting to pick the disabled option is ignored.
  const pickedDisabled = resolveOutboundSenderState(options, '', 'bot:release');
  assert.equal(pickedDisabled.effectiveKey, '');
  assert.equal(pickedDisabled.canSend, false);

  // Decision resolution throws invalid_sender_selection until an available option is explicitly chosen.
  const req = makePermissionDecision({ sender_options: [BOT_DISABLED, USER_ENABLED_WITH_HINT], default_sender: 'bot:release' });
  assert.throws(() => interactionResolution(req, 'allow', {}), /invalid_sender_selection/);
  assert.throws(() => interactionResolution(req, 'allow', { selected_sender: 'bot:release' }), /invalid_sender_selection/);

  const explicitRes = interactionResolution(req, 'allow', { selected_sender: 'user:personal' });
  assert.deepEqual(explicitRes, { allow: true, selected_sender: 'user:personal' });
});

test('independent rendering: personal-send warning and SenderOption.hint never mask each other', () => {
  const options = parseSenderOptions([BOT_ENABLED, USER_ENABLED_WITH_HINT]);
  const state = resolveOutboundSenderState(options, 'bot:release', 'user:personal');
  assert.equal(state.canSend, true);
  assert.equal(state.isPersonalIdentity, true);
  assert.equal(state.hintText, 'Bot cannot post in direct chats');

  // Verify OutboundSenderPicker renders personal warning and hint in two separate independent `if` blocks.
  const pickerSrc = readFileSync(
    new URL('../entry/src/main/ets/components/OutboundSenderPicker.ets', import.meta.url),
    'utf8'
  );
  assert.match(pickerSrc, /if\s*\(this\.state\.isPersonalIdentity\)/);
  assert.match(pickerSrc, /if\s*\(this\.state\.hintText\)/);
  assert.doesNotMatch(pickerSrc, /isPersonalIdentity\s*\?\s*.*hintText|hintText\s*\?\?\s*.*personal_warning/);
  assert.match(pickerSrc, /option\.unavailableReason/);
});

test('always is hidden and quick-allow is disabled whenever sender_options or editable_text is present', async () => {
  const withSenders = makePermissionDecision({ sender_options: [BOT_ENABLED], default_sender: 'bot:release' });
  const withEditable = makePermissionDecision({ editable_text: 'Original message' });
  const ordinary = makePermissionDecision({});

  assert.equal(interactionSessionAllowance(ordinary), true);
  assert.equal(interactionSessionAllowance(withSenders), false);
  assert.equal(interactionSessionAllowance(withEditable), false);
  assert.equal(interactionPermissionOffersAlways(withSenders, undefined, ''), false);
  assert.equal(interactionPermissionOffersAlways(withEditable, undefined, ''), false);
  assert.equal(permissionOffersAlways(true, false, false, false, true), false);
  assert.equal(permissionOffersAlways(false, true, false, false, true), false);
  assert.equal(interactionRequiresCardInput(ordinary), false);
  assert.equal(interactionRequiresCardInput(withSenders), true);
  assert.equal(interactionRequiresCardInput(withEditable), true);

  assert.throws(() => interactionResolution(withSenders, 'allow_session', { selected_sender: 'bot:release' }), /unsupported/);
  assert.throws(() => interactionResolution(withEditable, 'allow_session', {}), /unsupported/);

  // AgentDecisionCard suppresses quick-allow buttons on list/summary/hover cards.
  const stubOwner = { scope: () => 'hub-1:work' };
  const rawBase = {
    id: 'perm-1',
    kind: 'permission',
    status: 'open',
    tool_name: 'messenger_send',
    summary: 'Send update to team group',
    created_at: '2026-12-01T10:00:00Z',
    always_honored: true
  };
  const senderCard = new AgentDecisionCard(stubOwner, 'work', 'm1', 's1', { ...rawBase, sender_options: [BOT_ENABLED], default_sender: 'bot:release' });
  const editableCard = new AgentDecisionCard(stubOwner, 'work', 'm1', 's1', { ...rawBase, editable_text: 'Original message' });
  const ordinaryCard = new AgentDecisionCard(stubOwner, 'work', 'm1', 's1', rawBase);
  assert.deepEqual(ordinaryCard.quickOptions(), ['allow', 'deny']);
  assert.deepEqual(senderCard.quickOptions(), []);
  assert.deepEqual(editableCard.quickOptions(), []);

  // Headless XiaoYi & AgentUI card payloads refuse quick-approve and require opening the screen.
  const xiaoYiBase = {
    id: 'p1', machineId: 'm1', sessionId: 's1', kind: 'permission', status: 'open',
    summary: 'Send', toolName: 'messenger_send', createdAt: '2026-12-01T10:00:00Z',
    delegating: false, muted: false, quiet: false, planThen: '', hasRequiredFields: false
  };
  assert.equal(buildApprovalPayload({ ...xiaoYiBase, hasSenderOptions: true }).kind, 'needs_screen');
  assert.equal(buildApprovalPayload({ ...xiaoYiBase, hasSenderOptions: true }).reason, 'outbound_review_required');
  assert.equal(buildApprovalPayload({ ...xiaoYiBase, hasEditableText: true }).kind, 'needs_screen');
  assert.equal(buildApprovalPayload(xiaoYiBase).kind, 'resolve');
  assert.equal(
    parseAgentCardPayload({ variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, hasSenderOptions: true }).canApproveInline,
    false
  );
  assert.equal(
    parseAgentCardPayload({ variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, hasEditableText: true }).canApproveInline,
    false
  );
  assert.equal(
    parseAgentCardPayload({ variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true }).canApproveInline,
    true
  );

  // HubRepository blocks !fromCard allow on sender_options / editable_text cards with 403 outbound_card_only.
  const calls = [];
  globalThis.__senderPermRequest = async (req) => {
    calls.push(req);
    return { ok: true, resolution: { allow: true, selected_sender: 'bot:release' } };
  };
  const repo = new HubRepository(new EndpointConfig(), undefined);
  await assert.rejects(
    () => repo.resolve(withSenders, 'allow', { selected_sender: 'bot:release' }, '', undefined, false),
    (err) => err instanceof HttpFailure && err.status === 403 && err.code === 'outbound_card_only'
  );
  await assert.rejects(
    () => repo.resolve(withEditable, 'allow', {}, '', undefined, false),
    (err) => err instanceof HttpFailure && err.status === 403 && err.code === 'outbound_card_only'
  );
  assert.equal(calls.length, 0);

  // Card-originated allow succeeds and submits selected_sender.
  const resolved = await repo.resolve(withSenders, 'allow', { selected_sender: 'bot:release' }, '', undefined, true);
  assert.equal(resolved.ok, true);
  assert.equal(calls.length, 1);
  assert.deepEqual(calls[0].body, { allow: true, selected_sender: 'bot:release' });
});

test('editable_text validation, unchanged omission, deny stripping, and owner-phrase gating', () => {
  const req = makePermissionDecision({
    sender_options: [BOT_ENABLED, USER_ENABLED_WITH_HINT],
    default_sender: 'bot:release',
    editable_text: 'Draft report ready',
    owner_proposal: true,
    owner_approval_phrases: ['approve send']
  });

  assert.equal(interactionHasSenderOptions(req), true);
  assert.equal(interactionSenderOptions(req).length, 2);
  assert.equal(interactionDefaultSender(req), 'bot:release');
  assert.equal(interactionHasEditableText(req), true);
  assert.equal(interactionEditableText(req), 'Draft report ready');

  // Unchanged editable text omits edited_text.
  assert.deepEqual(
    interactionResolution(req, 'allow', { selected_sender: 'bot:release', edited_text: 'Draft report ready' }),
    { allow: true, selected_sender: 'bot:release' }
  );

  // Modified text submits edited_text.
  assert.deepEqual(
    interactionResolution(req, 'allow', { selected_sender: 'user:personal', edited_text: 'Updated report ready' }),
    { allow: true, selected_sender: 'user:personal', edited_text: 'Updated report ready' }
  );

  // Whitespace-only edited text blocks Allow.
  assert.throws(
    () => interactionResolution(req, 'allow', { selected_sender: 'bot:release', edited_text: '   \n\t ' }),
    /required/
  );

  // Deny strips BOTH selected_sender and edited_text even if edited text is blank and all senders unavailable.
  const blockedReq = makePermissionDecision({
    sender_options: [BOT_DISABLED],
    default_sender: 'bot:release',
    editable_text: 'Original'
  });
  const denied = interactionResolution(blockedReq, 'deny', {
    selected_sender: 'bot:release',
    edited_text: '   ',
    message: 'Do not post'
  });
  assert.deepEqual(denied, { allow: false, message: 'Do not post' });
  assert.equal('selected_sender' in denied, false);
  assert.equal('edited_text' in denied, false);

  // Owner approval phrase is valid only on default sender + unedited text.
  assert.equal(interactionCanUseOwnerApprovalPhrase(req, 'bot:release', 'Draft report ready'), true);
  assert.equal(interactionCanUseOwnerApprovalPhrase(req, 'user:personal', 'Draft report ready'), false);
  assert.equal(interactionCanUseOwnerApprovalPhrase(req, 'bot:release', 'Edited text'), false);
});

test('occurrence-level UI state key isolates sender choice and edits per card instance', () => {
  const a = makePermissionDecision({ id: 'p-1', machine_id: 'm1', session_id: 's1', created_at: '2026-12-01T10:00:00Z', sender_options: [BOT_ENABLED], default_sender: 'bot:release', editable_text: 'Hello' });
  const otherSession = makePermissionDecision({ id: 'p-1', machine_id: 'm1', session_id: 's2', created_at: '2026-12-01T10:00:00Z', sender_options: [BOT_ENABLED], default_sender: 'bot:release', editable_text: 'Hello' });
  const sameIdNewTime = makePermissionDecision({ id: 'p-1', machine_id: 'm1', session_id: 's1', created_at: '2026-12-01T10:05:00Z', sender_options: [BOT_ENABLED], default_sender: 'bot:release', editable_text: 'Hello' });
  const changedAvail = makePermissionDecision({ id: 'p-1', machine_id: 'm1', session_id: 's1', created_at: '2026-12-01T10:00:00Z', sender_options: [BOT_DISABLED], default_sender: 'bot:release', editable_text: 'Hello' });
  const changedEditable = makePermissionDecision({ id: 'p-1', machine_id: 'm1', session_id: 's1', created_at: '2026-12-01T10:00:00Z', sender_options: [BOT_ENABLED], default_sender: 'bot:release', editable_text: 'Hello v2' });

  const keyA = interactionOccurrenceKey(a);
  assert.notEqual(keyA, interactionOccurrenceKey(otherSession));
  assert.notEqual(keyA, interactionOccurrenceKey(sameIdNewTime));
  assert.notEqual(keyA, interactionOccurrenceKey(changedAvail));
  assert.notEqual(keyA, interactionOccurrenceKey(changedEditable));
});

test('answered echo displays sender label, edited state, always-allowed, or deny reason and honors already:true', async () => {
  const req = makePermissionDecision({
    sender_options: [BOT_ENABLED, USER_ENABLED_WITH_HINT],
    default_sender: 'bot:release',
    editable_text: 'Initial'
  });

  const allowedEdited = permissionAnsweredEcho(
    interactionSenderOptions(req),
    'bot:release',
    { allow: true, selected_sender: 'user:personal', edited_text: 'Revised' }
  );
  assert.deepEqual(allowedEdited, {
    outcomeKey: 'decision_allowed_edited',
    senderLabel: 'Personal Account',
    denyReason: '',
    edited: true,
    always: false
  });

  const alwaysEcho = permissionAnsweredEcho([], '', { allow: true, always: true });
  assert.equal(alwaysEcho.outcomeKey, 'decision_always_allowed');
  assert.equal(alwaysEcho.always, true);

  const deniedEcho = permissionAnsweredEcho(interactionSenderOptions(req), 'bot:release', {
    allow: false,
    message: 'Wrong channel'
  });
  assert.equal(deniedEcho.outcomeKey, 'decision_denied_reason');
  assert.equal(deniedEcho.denyReason, 'Wrong channel');
  assert.equal(deniedEcho.senderLabel, '');

  // Authoritative `already: true` resolution captured on AgentDecisionQueue overrides local submission.
  const rawCardData = {
    id: 'perm-1',
    kind: 'permission',
    status: 'open',
    manager: 'work',
    machine_id: 'm1',
    session_id: 's1',
    tool_name: 'messenger_send',
    summary: 'Send update to team group',
    created_at: '2026-12-01T10:00:00Z',
    sender_options: [BOT_ENABLED, USER_ENABLED_WITH_HINT],
    default_sender: 'bot:release',
    editable_text: 'Initial'
  };
  const queue = new AgentDecisionQueue();
  const agentRow = new ResourceRow('s1', 'Agent', 'session');
  agentRow.machine = 'm1'; agentRow.session = 's1'; agentRow.manager = 'work'; agentRow.group = 'g1';
  const fakeRepo = {
    async decisions() { return [rawCardData]; },
    async resolve() {
      return {
        already: true,
        resolution: { allow: true, selected_sender: 'user:personal', edited_text: 'Resolved elsewhere' }
      };
    }
  };
  const fakeOwner = {
    connected: true,
    profile: { id: 'g1', manager: 'work' },
    connectionGeneration: () => 1,
    scope: () => 'hub-1:work',
    owns: () => true,
    sessions: [agentRow],
    directoryOwners: () => [fakeOwner],
    directoryOwnerFor: () => fakeOwner,
    canApprove: () => true,
    canApproveSession: () => true,
    operationBlocked: () => false,
    viewFor: async () => fakeOwner,
    repo: () => fakeRepo,
    refresh: async () => {}
  };
  await queue.reload(fakeOwner);
  assert.equal(queue.cards.length, 1);
  const card = queue.cards[0];
  await queue.answerForm(fakeOwner, agentRow, card, 'allow', { selected_sender: 'bot:release' }, 'op-1', () => true, true);
  assert.equal(card.request.status, 'resolved');
  const echo = interactionPermissionAnsweredEcho(card.request);
  assert.equal(echo?.outcomeKey, 'decision_allowed_edited');
  assert.equal(echo?.senderLabel, 'Personal Account');

  // History redaction keeps allow/always/selected_sender/edited_text/message while stripping secrets.
  const safeHist = interactionHistoryResolution(card.request);
  assert.deepEqual(safeHist, { allow: true, selected_sender: 'user:personal', edited_text: 'Resolved elsewhere' });

  const histModel = new InteractionHistoryModel();
  assert.ok(histModel);
  assert.equal(outboundSenderErrorKey(400, 'invalid_sender_selection'), 'outbound_error_invalid_sender');
  assert.equal(outboundSenderErrorKey(400, 'invalid_edited_text'), 'outbound_error_edited_text');
  assert.equal(outboundSenderErrorKey(400, '', '{"error":"selected_sender unavailable"}'), 'outbound_error_invalid_sender');
});

test('Pass 1 P0/P1/P2 regressions: ArkTS ForEach slice/key, V2 occurrence monitors & feedback cleanup, resolved footer & owner-phrase forwarding', () => {
  // P0-1: OutboundSenderPicker passes mutable slice() to ForEach and includes full identity fields in keyGenerator + loadFailed retry.
  const pickerSrc = readFileSync(
    new URL('../entry/src/main/ets/components/OutboundSenderPicker.ets', import.meta.url),
    'utf8'
  );
  assert.match(pickerSrc, /ForEach\(\s*this\.state\.options\.slice\(\)/);
  assert.match(pickerSrc, /option\.label/);
  assert.match(pickerSrc, /option\.detail/);
  assert.match(pickerSrc, /option\.chatScope/);
  assert.match(pickerSrc, /this\.optionSelected\(option\)\s*\?\s*'1'\s*:\s*'0'/);
  assert.match(pickerSrc, /this\.state\.loadFailed\s*&&\s*this\.canRetry/);
  assert.match(pickerSrc, /\.constraintSize\(\{\s*minHeight:\s*Tokens\.controlBar\s*\}\)/);

  const outboundCoreSrc = readFileSync(
    new URL('../entry/src/main/ets/core/OutboundSenders.ts', import.meta.url),
    'utf8'
  );
  assert.match(outboundCoreSrc, /return Promise\.reject\(error\);/);

  // P0-2: Wire.ets Decision traces id/machine/session/revision/raw, and InteractionDecisionForm monitors request + isolates editable_text getters & TextArea.onChange.
  const wireSrc = readFileSync(
    new URL('../entry/src/main/ets/models/Wire.ets', import.meta.url),
    'utf8'
  );
  const decisionClassBlock = wireSrc.slice(wireSrc.indexOf('export class Decision'), wireSrc.indexOf('export class DecisionField'));
  assert.match(decisionClassBlock, /@Trace\s+id:/);
  assert.match(decisionClassBlock, /@Trace\s+machine:/);
  assert.match(decisionClassBlock, /@Trace\s+session:/);
  assert.match(decisionClassBlock, /@Trace\s+revision:/);
  assert.match(decisionClassBlock, /@Trace\s+raw:/);

  const formSrc = readFileSync(
    new URL('../entry/src/main/ets/components/InteractionDecisionForm.ets', import.meta.url),
    'utf8'
  );
  assert.match(formSrc, /@Monitor\('request',\s*'request\.id',\s*'request\.raw',\s*'request\.machine',\s*'request\.session'\)/);
  assert.match(formSrc, /@Monitor\('request',\s*'request\.id',\s*'request\.raw'\)\s+resetSkipReason/);
  assert.match(formSrc, /private currentEditedTextDraft\(\): string/);
  assert.match(formSrc, /private isEditingOutboundText\(\): boolean/);
  assert.match(formSrc, /TextArea\(\{\s*text:\s*this\.currentEditedTextDraft\(\)/);
  assert.match(formSrc, /Text\(this\.currentEditedTextDraft\(\)\)/);
  assert.match(formSrc, /if\s*\(this\.activeOccurrenceKey\s*!==\s*interactionOccurrenceKey\(this\.request\)\)\s*\{\s*this\.ensureOccurrenceScoped\(\);\s*return;\s*\}/);

  // P1-1: Cancel & switching away from Deny clear feedback, and permissionHasDenyReason / ordinary Deny ignore hidden feedback.
  assert.match(formSrc, /this\.denyExplaining\s*=\s*false;\s*this\.selected\s*=\s*'';\s*this\.setText\('feedback',\s*''\);/);
  assert.match(formSrc, /private selectActionChoice\(value:\s*string\): void/);
  assert.match(formSrc, /if\s*\(action==='deny'\s*&&\s*!this\.denyExplaining\s*&&\s*this\.textValues\s*&&\s*this\.textValues\['feedback'\]\)\s*this\.setText\('feedback',\s*''\);/);
  assert.match(formSrc, /return\s*\(this\.denyExplaining\s*\|\|\s*this\.selected\s*===\s*'deny'\)\s*&&\s*\(this\.textValues\['feedback'\]\s*\|\|\s*''\)\.trim\(\)\.length\s*>\s*0;/);

  // P2-1: InteractionDecision.ets drops unused `export type` re-export.
  const decisionModelSrc = readFileSync(
    new URL('../entry/src/main/ets/models/InteractionDecision.ets', import.meta.url),
    'utf8'
  );
  assert.doesNotMatch(decisionModelSrc, /export type\s*\{[^}]*OutboundSenderState/);

  // P2-4: ClientInteractionController.ets forwards selectedSender, editedText, denyReason, ackHardBlocks into interactionCanUseOwnerApprovalPhrase.
  const clientSrc = readFileSync(
    new URL('../entry/src/main/ets/models/ClientInteractionController.ets', import.meta.url),
    'utf8'
  );
  assert.match(clientSrc, /interactionCanUseOwnerApprovalPhrase\(decision,\s*selectedSender,\s*editedText,\s*denyReason,\s*ackHardBlocks\)/);

  // P2-5: InteractionDecisionForm.ets responseFooter() guards all 3 branches with status !== 'resolved'.
  const footerStart = formSrc.indexOf('@Builder responseFooter()');
  const footerBlock = formSrc.slice(footerStart, formSrc.indexOf('@Builder formBody()'));
  assert.equal((footerBlock.match(/this\.request\.status\s*!==\s*'resolved'/g) || []).length, 3);
});

test('DraftSha256 matches all cross-platform FIPS 180-4 vectors, LF normalization, and surrogate/U+FFFD UTF-8 parity', () => {
  assert.equal(draftSha256(''), 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855');
  assert.equal(draftSha256('abc'), 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');

  const cjkWant = '61f8655a9b219b9ce122c6c7cd59ad09feac38240699cfec8d0c9b1e81a748ab';
  assert.equal(normalizeDraftLineEndings('第一行\r\n第二行'), '第一行\n第二行');
  assert.equal(normalizeDraftLineEndings('第一行\r第二行'), '第一行\n第二行');
  assert.equal(draftSha256('第一行\r\n第二行'), cjkWant);
  assert.equal(draftSha256('第一行\r第二行'), cjkWant);
  assert.equal(draftSha256('第一行\n第二行'), cjkWant);

  assert.equal(draftSha256('Ship 🚀🎉 now'), 'a7173d6f2f27a86bc92ace6e12ededf9407587403158f09a72c81ddfb7aa0c5d');

  // Block-boundary lengths and lone surrogates match Node TextEncoder (U+FFFD) + crypto SHA-256.
  for (const sample of ['a'.repeat(55), 'b'.repeat(56), 'c'.repeat(64), 'd'.repeat(130), 'hi\ud800there', 'hi\udc00there', 'trail\ud800']) {
    const expected = createHash('sha256').update(new TextEncoder().encode(sample)).digest('hex');
    assert.equal(sha256Hex(sample), expected, `sha256Hex mismatch for length ${sample.length}`);
  }
});

test('outbound voice gate: lenient report parsing, interactionResolution full matrix, CRLF revert, 409 error routing, and guards', async () => {
  const HARD_BLOCK_REPORT = {
    lang: 'en',
    hard_blocks: [
      {
        code: 'POLARITY_FLIP',
        msg: 'Polarity reversed compared to source',
        source_clause: 'Rollout is not ready yet',
        out_clause: 'Rollout is ready now'
      }
    ],
    soft_hints: [{ code: 'EN_MSG_FILLER', msg: 'Trim filler' }],
    auto_fixes: ['cjk_latin_space', 'trailing_period']
  };
  const draft = 'Line one\r\nLine two';
  const expectedSha = draftSha256(draft);

  const lintReq = makePermissionDecision({
    editable_text: draft,
    draft_sha256: expectedSha,
    lint_report: HARD_BLOCK_REPORT,
    owner_proposal: true,
    owner_approval_phrases: ['send it']
  });

  // Lenient parsing retains report, hard blocks, and draft_sha256; future unknown codes fail closed.
  const parsed = interactionVoiceLintReport(lintReq);
  assert.ok(parsed);
  assert.equal(parsed.hard_blocks?.length, 1);
  assert.equal(parsed.soft_hints?.length, 1);
  assert.deepEqual(parsed.auto_fixes, ['cjk_latin_space', 'trailing_period']);
  assert.equal(interactionHasVoiceLintHardBlocks(lintReq), true);
  assert.equal(interactionDraftSha256(lintReq), expectedSha);

  const futureReq = makePermissionDecision({
    lint_report: {
      lang: 'fr',
      hard_blocks: [{ code: 'FUTURE_GUARD', msg: 'Future safety rule' }]
    }
  });
  assert.equal(interactionHasVoiceLintHardBlocks(futureReq), true);
  assert.equal(interactionVoiceLintReport(futureReq)?.hard_blocks?.[0]?.msg, 'Future safety rule');

  const emptyLintReq = makePermissionDecision({ lint_report: { lang: 'en', hard_blocks: [] } });
  assert.equal(interactionVoiceLintReport(emptyLintReq), undefined);
  assert.equal(interactionHasVoiceLintHardBlocks(emptyLintReq), false);

  const malformedLintReq = makePermissionDecision({ lint_report: 'not-an-object' });
  assert.equal(interactionVoiceLintReport(malformedLintReq), undefined);

  // Occurrence key changes when draft_sha256 or hard_blocks change.
  const otherShaReq = makePermissionDecision({
    editable_text: draft,
    draft_sha256: draftSha256('different'),
    lint_report: HARD_BLOCK_REPORT
  });
  const otherBlockReq = makePermissionDecision({
    editable_text: draft,
    draft_sha256: expectedSha,
    lint_report: {
      lang: 'en',
      hard_blocks: [{ code: 'NEW_NUMBER', msg: 'Unexpected number' }]
    }
  });
  assert.notEqual(interactionOccurrenceKey(lintReq), interactionOccurrenceKey(otherShaReq));
  assert.notEqual(interactionOccurrenceKey(lintReq), interactionOccurrenceKey(otherBlockReq));

  // Unedited Allow with hard_blocks requires explicit ack_hard_blocks.
  assert.throws(() => interactionResolution(lintReq, 'allow', {}), /voice_lint_ack_required/);

  // CRLF-normalized revert counts as unchanged: re-locks Allow and rejects edit_reason.
  assert.equal(isPermissionTextEdited(true, 'Line one\r\nLine two', 'Line one\nLine two'), false);
  assert.throws(
    () => interactionResolution(lintReq, 'allow', { edited_text: 'Line one\nLine two' }),
    /voice_lint_ack_required/
  );
  assert.throws(
    () => interactionResolution(lintReq, 'allow', { edited_text: 'Line one\nLine two', ack_hard_blocks: true, edit_reason: 'tone' }),
    /invalid_edit_reason/
  );

  // Unedited Allow with ack_hard_blocks succeeds and carries canonical approved_text_sha256.
  assert.deepEqual(
    interactionResolution(lintReq, 'allow', { ack_hard_blocks: true }),
    { allow: true, ack_hard_blocks: true, approved_text_sha256: expectedSha }
  );

  // Unedited Allow with edit_reason is rejected.
  assert.throws(
    () => interactionResolution(lintReq, 'allow', { ack_hard_blocks: true, edit_reason: 'fact_error' }),
    /invalid_edit_reason/
  );

  // Edited Allow unlocks without ack_hard_blocks, hashes edited text, and accepts valid edit_reason.
  const edited = 'Rollout is not ready yet.';
  assert.deepEqual(
    interactionResolution(lintReq, 'allow', { edited_text: edited, edit_reason: 'fact_error' }),
    { allow: true, edited_text: edited, edit_reason: 'fact_error', approved_text_sha256: draftSha256(edited) }
  );
  // Edited Allow with explicit ack_hard_blocks carries ack_hard_blocks: true (post-relint override).
  assert.deepEqual(
    interactionResolution(lintReq, 'allow', { edited_text: edited, ack_hard_blocks: true }),
    { allow: true, edited_text: edited, ack_hard_blocks: true, approved_text_sha256: draftSha256(edited) }
  );
  // Edited Allow with unknown edit_reason fails.
  assert.throws(
    () => interactionResolution(lintReq, 'allow', { edited_text: edited, edit_reason: 'not_a_reason' }),
    /invalid_edit_reason/
  );

  // Soft-hints-only card omits ack_hard_blocks even if passed, and still encodes approved_text_sha256.
  const softOnlyReq = makePermissionDecision({
    editable_text: 'Short note',
    draft_sha256: draftSha256('Short note'),
    lint_report: { lang: 'en', soft_hints: [{ code: 'EMOJI', msg: 'Avoid emoji' }] }
  });
  assert.deepEqual(
    interactionResolution(softOnlyReq, 'allow', { ack_hard_blocks: true }),
    { allow: true, approved_text_sha256: draftSha256('Short note') }
  );

  // Card with draft_sha256 but no editable_text falls back to draft_sha256; card with neither editable_text nor draft_sha256 omits approved_text_sha256.
  const hashOnlyReq = makePermissionDecision({
    draft_sha256: expectedSha,
    lint_report: HARD_BLOCK_REPORT
  });
  assert.deepEqual(
    interactionResolution(hashOnlyReq, 'allow', { ack_hard_blocks: true }),
    { allow: true, ack_hard_blocks: true, approved_text_sha256: expectedSha }
  );
  assert.deepEqual(
    interactionResolution(futureReq, 'allow', { ack_hard_blocks: true }),
    { allow: true, ack_hard_blocks: true }
  );

  // Deny strips ack_hard_blocks, approved_text_sha256, selected_sender, edited_text, and keeps valid edit_reason.
  const denied = interactionResolution(lintReq, 'deny', {
    selected_sender: 'bot:release',
    edited_text: 'ignored',
    ack_hard_blocks: true,
    message: 'Needs rewrite',
    edit_reason: 'overstepped'
  });
  assert.deepEqual(denied, { allow: false, message: 'Needs rewrite', edit_reason: 'overstepped' });
  assert.equal('ack_hard_blocks' in denied, false);
  assert.equal('approved_text_sha256' in denied, false);
  assert.throws(() => interactionResolution(lintReq, 'deny', { edit_reason: 'bogus' }), /invalid_edit_reason/);

  // Dismiss never includes edit_reason, ack_hard_blocks, or approved_text_sha256.
  assert.deepEqual(
    interactionResolution(lintReq, 'dismiss', { ack_hard_blocks: true, edit_reason: 'tone' }),
    { dismiss: true }
  );

  // Always is hidden & rejected whenever hard_blocks exist (even without sender_options or editable_text).
  assert.equal(interactionSessionAllowance(futureReq), false);
  assert.equal(interactionPermissionOffersAlways(futureReq, undefined, ''), false);
  assert.equal(permissionOffersAlways(false, false, false, false, true, true), false);
  assert.throws(() => interactionResolution(futureReq, 'allow_session', {}), /unsupported/);

  // Ordinary Always rejects edit_reason and never emits voice-gate fields.
  const plainSessionReq = makePermissionDecision({ session_id: 's1' });
  assert.throws(() => interactionResolution(plainSessionReq, 'allow_session', { edit_reason: 'tone' }), /invalid_edit_reason/);
  assert.deepEqual(interactionResolution(plainSessionReq, 'allow_session', {}), { allow: true, always: true });

  // Owner approval phrase requires ackHardBlocks when hard_blocks exist.
  assert.equal(interactionCanUseOwnerApprovalPhrase(lintReq, '', draft, '', false), false);
  assert.equal(interactionCanUseOwnerApprovalPhrase(lintReq, '', draft, '', true), true);
  assert.equal(interactionCanUseOwnerApprovalPhrase(lintReq, '', edited, '', true), false);

  // HTTP 409 approved_text_mismatch, 400 voice-gate errors, and local Error messages route BEFORE status === 400.
  assert.equal(outboundSenderErrorKey(409, 'approved_text_mismatch'), 'approved_text_mismatch');
  assert.equal(outboundSenderErrorKey(400, 'voice_lint_ack_required'), 'voice_lint_ack_required');
  assert.equal(outboundSenderErrorKey(400, 'invalid_edit_reason'), 'invalid_edit_reason');
  assert.equal(outboundSenderErrorKey(0, '', '', 'voice_lint_ack_required'), 'voice_lint_ack_required');
  assert.equal(outboundSenderErrorKey(0, '', '', 'invalid_edit_reason'), 'invalid_edit_reason');
  assert.equal(outboundSenderErrorKey(0, '', '', 'approved_text_mismatch'), 'approved_text_mismatch');
  const connectionSrc = readFileSync(
    new URL('../entry/src/main/ets/models/ClientConnectionController.ets', import.meta.url),
    'utf8'
  );
  assert.match(connectionSrc, /outboundSenderErrorKey\(0,\s*'',\s*'',\s*error\.message\)/);

  // AgentDecisionCard.quickOptions returns [] on hard-block-only cards.
  assert.equal(interactionRequiresCardInput(futureReq), true);
  const stubOwner = { scope: () => 'hub-1:work' };
  const hardBlockCard = new AgentDecisionCard(stubOwner, 'work', 'm1', 's1', {
    id: 'perm-hb',
    kind: 'permission',
    status: 'open',
    tool_name: 'messenger_send',
    summary: 'Send update',
    created_at: '2026-12-01T10:00:00Z',
    lint_report: HARD_BLOCK_REPORT
  });
  assert.deepEqual(hardBlockCard.quickOptions(), []);

  // HubRepository blocks !fromCard allow on hard-block-only cards with 403 outbound_card_only, allows Deny and fromCard=true.
  const calls = [];
  globalThis.__senderPermRequest = async (req) => {
    calls.push(req);
    return { ok: true };
  };
  const repo = new HubRepository(new EndpointConfig(), undefined);
  await assert.rejects(
    () => repo.resolve(hashOnlyReq, 'allow', { ack_hard_blocks: true }, '', undefined, false),
    (err) => err instanceof HttpFailure && err.status === 403 && err.code === 'outbound_card_only'
  );
  assert.equal(calls.length, 0);
  await repo.resolve(hashOnlyReq, 'deny', { edit_reason: 'other' }, '', undefined, false);
  assert.deepEqual(calls[0].body, { allow: false, edit_reason: 'other' });
  await repo.resolve(hashOnlyReq, 'allow', { ack_hard_blocks: true }, '', undefined, true);
  assert.deepEqual(calls[1].body, { allow: true, ack_hard_blocks: true, approved_text_sha256: expectedSha });

  // XiaoYi safety guards block inline approval on hasVoiceLintHardBlocks or lint_report.hard_blocks.
  const xiaoYiBase = {
    id: 'p1', machineId: 'm1', sessionId: 's1', kind: 'permission', status: 'open',
    summary: 'Send', toolName: 'messenger_send', createdAt: '2026-12-01T10:00:00Z',
    delegating: false, muted: false, quiet: false, planThen: '', hasRequiredFields: false
  };
  assert.deepEqual(
    buildApprovalPayload({ ...xiaoYiBase, hasVoiceLintHardBlocks: true }),
    { kind: 'needs_screen', reason: 'outbound_review_required' }
  );
  const blockedByFlag = parseAgentCardPayload({
    variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, hasVoiceLintHardBlocks: true
  });
  assert.equal(blockedByFlag.canApproveInline, false);
  assert.equal(blockedByFlag.safetyReason, 'requires_review');
  const blockedByReport = parseAgentCardPayload({
    variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, lint_report: HARD_BLOCK_REPORT
  });
  assert.equal(blockedByReport.canApproveInline, false);
  assert.equal(blockedByReport.safetyReason, 'requires_review');

  // HeadlessHubService parses lint_report.hard_blocks into hasVoiceLintHardBlocks.
  const headlessSrc = readFileSync(
    new URL('../entry/src/main/ets/xiaoyi/HeadlessHubService.ets', import.meta.url),
    'utf8'
  );
  assert.match(headlessSrc, /Wire\.object\(data,\s*'lint_report'\)/);
  assert.match(headlessSrc, /Wire\.rows\(lintReport,\s*'hard_blocks'\)\.length\s*>\s*0/);

  // VoiceLintBanner & InteractionDecisionForm UI wiring + deny_send edit_reason forwarding.
  const bannerSrc = readFileSync(
    new URL('../entry/src/main/ets/components/VoiceLintBanner.ets', import.meta.url),
    'utf8'
  );
  assert.match(bannerSrc, /@ComponentV2/);
  assert.match(bannerSrc, /Colors\.dangerWash/);
  assert.match(bannerSrc, /Colors\.danger/);
  assert.match(bannerSrc, /Tokens\.touch/);
  assert.match(bannerSrc, /ForEach\(\s*this\.hardBlocks\(\)\.slice\(\)/);
  assert.match(bannerSrc, /ForEach\(\s*this\.softHints\(\)\.slice\(\)/);
  assert.match(bannerSrc, /ForEach\(\s*this\.autoFixes\(\)\.slice\(\)/);
  assert.match(bannerSrc, /Disclosure\(/);
  assert.match(bannerSrc, /voice_lint_auto_fix_cjk_latin_space/);
  assert.match(bannerSrc, /voice_lint_auto_fix_trailing_period/);

  const formSrc = readFileSync(
    new URL('../entry/src/main/ets/components/InteractionDecisionForm.ets', import.meta.url),
    'utf8'
  );
  assert.match(formSrc, /VoiceLintBanner\(/);
  assert.match(formSrc, /@Local\s+private\s+ackHardBlocks:\s*boolean\s*=\s*false;/);
  assert.match(formSrc, /@Local\s+private\s+editReason:\s*string\s*=\s*'';/);
  assert.match(formSrc, /if\s*\(action\s*!==\s*'deny'\s*&&\s*!this\.shouldShowEditReasonChips\(\)\)\s*this\.editReason\s*=\s*'';/);
  assert.match(formSrc, /const\s+editReason\s*=\s*this\.currentEditReason\(\);[\s\S]*if\s*\(editReason\)\s*payload\['edit_reason'\]\s*=\s*editReason;[\s\S]*this\.submitFromCard\('deny',\s*payload\)/);

  // All 4 locale JSONs share identical key sets and accurate non-inverted cjk_latin_space labels.
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const maps = new Map();
  for (const loc of locales) {
    const parsedJson = JSON.parse(readFileSync(
      new URL(`../entry/src/main/resources/${loc}/element/outbound_senders_items.json`, import.meta.url),
      'utf8'
    ));
    maps.set(loc, new Map(parsedJson.string.map((e) => [e.name, e.value])));
  }
  const baseKeys = [...maps.get('base').keys()].sort();
  for (const loc of locales) {
    assert.deepEqual([...maps.get(loc).keys()].sort(), baseKeys, `${loc} keys must match base`);
  }
  assert.match(maps.get('base').get('voice_lint_auto_fix_cjk_latin_space'), /Removed extra spacing/);
  assert.match(maps.get('zh_CN').get('voice_lint_auto_fix_cjk_latin_space'), /已去掉中英文与数字间的多余空格/);
  assert.match(maps.get('ja_JP').get('voice_lint_auto_fix_cjk_latin_space'), /文字と英数字の間のスペースを取り除きました/);
});

test('outbound body completeness gate: truncation, textless content, missing body and preview-less cards', () => {
  const full = makePermissionDecision({ message_preview: { body: 'First paragraph.\n\nLast marker ZEBRA.' } });
  const fullReview = interactionOutboundBodyReview(full);
  assert.equal(fullReview.blocked, false);
  assert.match(fullReview.body, /Last marker ZEBRA\./);
  assert.deepEqual(interactionResolution(full, 'allow', {}), { allow: true });

  const truncated = makePermissionDecision({
    message_preview: { body: 'cut prefix', truncated: true, truncation_reason: 'preview_cap', original_runes: 9001, attachments: ['a.pdf'] }
  });
  const truncatedReview = interactionOutboundBodyReview(truncated);
  assert.equal(truncatedReview.blocked, true);
  assert.equal(truncatedReview.truncated, true);
  assert.equal(truncatedReview.truncationReason, 'preview_cap');
  assert.equal(truncatedReview.originalRunes, 9001);
  assert.equal(truncatedReview.reviewableTruncation, true);
  assert.equal(truncatedReview.attachments.length, 1);
  assert.throws(() => interactionResolution(truncated, 'allow', {}), /outbound_body_incomplete/);
  assert.throws(() => interactionResolution(truncated, 'allow_session', {}), /outbound_body_incomplete/);
  assert.deepEqual(interactionResolution(truncated, 'deny', {}), { allow: false });
  // Explicit in-card review of the full visible text and notice unlocks Allow, never Always.
  const reviewed = interactionResolution(truncated, 'allow', { [TRUNCATED_REVIEW_ACK_KEY]: true });
  assert.deepEqual(reviewed, { allow: true });
  assert.equal(TRUNCATED_REVIEW_ACK_KEY in reviewed, false);
  assert.throws(() => interactionResolution(truncated, 'allow_session', { [TRUNCATED_REVIEW_ACK_KEY]: true }), /outbound_body_incomplete/);
  const emptyTruncation = makePermissionDecision({ message_preview: { body: '  ', truncated: true, truncation_reason: 'preview_cap' } });
  assert.equal(interactionOutboundBodyReview(emptyTruncation).reviewableTruncation, false);
  assert.throws(() => interactionResolution(emptyTruncation, 'allow', { [TRUNCATED_REVIEW_ACK_KEY]: true }), /outbound_body_incomplete/);

  // A complete editable draft supersedes the cut preview.
  const edited = makePermissionDecision({
    editable_text: 'Complete draft',
    message_preview: { body: 'cut prefix', truncated: true }
  });
  assert.equal(interactionOutboundBodyReview(edited).blocked, false);
  assert.deepEqual(interactionResolution(edited, 'allow', {}), { allow: true });

  const attachmentsOnly = makePermissionDecision({
    message_preview: { attachments: ['quarterly-report.pdf', 'budget.xlsx'] }
  });
  const attachReview = interactionOutboundBodyReview(attachmentsOnly);
  assert.equal(attachReview.blocked, false);
  assert.equal(attachReview.textless, true);
  assert.deepEqual(attachReview.attachments, ['quarterly-report.pdf', 'budget.xlsx']);
  assert.deepEqual(interactionResolution(attachmentsOnly, 'allow', {}), { allow: true });

  const subjectOnly = makePermissionDecision({ message_preview: { subject: 'Weekly digest', body: '' } });
  const subjectReview = interactionOutboundBodyReview(subjectOnly);
  assert.equal(subjectReview.blocked, false);
  assert.equal(subjectReview.textless, true);
  assert.equal(subjectReview.subject, 'Weekly digest');

  const missing = makePermissionDecision({ message_preview: { body: '   ' } });
  assert.equal(interactionOutboundBodyReview(missing).blocked, true);
  assert.equal(interactionOutboundBodyBlocked(missing), true);
  assert.throws(() => interactionResolution(missing, 'allow', {}), /outbound_body_incomplete/);

  // Outward cards without a preview and without a non-blank editable draft fail closed.
  const previewLess = makePermissionDecision({ outward_write: true, tool_name: 'larkcli', summary: 'lark-cli file send' });
  const previewLessReview = interactionOutboundBodyReview(previewLess);
  assert.equal(previewLessReview.blocked, true);
  assert.equal(previewLessReview.missingPreview, true);
  assert.equal(previewLessReview.reasonKey, 'permission_body_missing');
  assert.equal(interactionOutboundBodyBlocked(previewLess), true);
  assert.throws(() => interactionResolution(previewLess, 'allow', {}), /outbound_body_incomplete/);
  assert.throws(() => interactionResolution(previewLess, 'allow', { [TRUNCATED_REVIEW_ACK_KEY]: true }), /outbound_body_incomplete/);
  assert.deepEqual(interactionResolution(previewLess, 'deny', {}), { allow: false });
  // Blank editable text does not complete an outward card.
  const blankEditable = makePermissionDecision({ tool_name: 'message_send', editable_text: '   \n\t' });
  assert.equal(interactionOutboundBodyReview(blankEditable).blocked, true);
  // A non-blank editable draft is itself the complete body.
  const editableOnly = makePermissionDecision({ tool_name: 'message_send', editable_text: 'Full draft' });
  assert.equal(interactionOutboundBodyReview(editableOnly).blocked, false);
  const classOnly = makePermissionDecision({ decision_class: 'outward', tool_name: 'Bash', summary: 'ordinary extension write' });
  assert.equal(interactionOutwardCard(classOnly), false);
  assert.equal(interactionOutboundBodyReview(classOnly), null);
  assert.deepEqual(interactionResolution(classOnly, 'allow', {}), { allow: true });

  // Owner reply uses the same gate.
  const phraseCard = (preview) => makePermissionDecision({
    owner_proposal: true, owner_approval_phrases: ['approve send'],
    message_preview: preview
  });
  assert.equal(interactionCanUseOwnerApprovalPhrase(phraseCard({ body: 'Full body' })), true);
  assert.equal(interactionCanUseOwnerApprovalPhrase(phraseCard({ body: 'cut', truncated: true })), false);
});

test('permission form shares the body gate and renders the standard preview in the message area', () => {
  const formSrc = readFileSync(
    new URL('../entry/src/main/ets/components/InteractionDecisionForm.ets', import.meta.url),
    'utf8'
  );
  assert.match(formSrc, /!interactionOutboundBodyBlocked\(this\.request,\s*this\.currentAckTruncatedReview\(\)\)/);
  assert.match(formSrc, /interactionOutboundBodyReview\(this\.request\)/);
  assert.match(formSrc, /permissionOutboundPreviewSection\(\)/);
  assert.match(formSrc, /interaction\.permission\.outbound_body/);
  assert.match(formSrc, /interaction\.permission\.outbound_target/);
  assert.match(formSrc, /interaction\.permission\.outbound_mentions/);
  assert.match(formSrc, /interaction\.permission\.outbound_reply/);
  assert.match(formSrc, /interaction\.permission\.outbound_sender_readonly/);
  assert.match(formSrc, /interaction\.permission\.outbound_truncation_notice/);
  assert.match(formSrc, /interaction\.permission\.truncated_review/);
  assert.match(formSrc, /permissionOutboundPreviewSection[\s\S]*outbound_attachments/);
  assert.match(formSrc, /TRUNCATED_REVIEW_ACK_KEY/);
});

test('outbound preview decodes target, mentions, reply, sender, attachments and truncation metadata for editable and non-editable cards', () => {
  const basePreview = {
    channel: 'larkx_send',
    target_name: 'Ops room',
    target_id: 'oc_1',
    target_kind: 'group',
    mentions: ['@all', ' Alex ', '@Sam'],
    reply_preview: 'Alex: see below',
    sender_label: 'Persona Bot',
    sender_identity: 'bot',
    sender_key: 'larkcli:bot',
    attachments: ['a.pdf', ' b.xlsx '],
    body: 'Full body',
    truncated: true,
    truncation_reason: 'preview_cap',
    original_runes: 8001
  };
  const editable = makePermissionDecision({ tool_name: 'larkx_send', outward_write: true, editable_text: 'Edited body', message_preview: basePreview });
  const review = interactionOutboundBodyReview(editable);
  assert.equal(review.targetName, 'Ops room');
  assert.equal(review.targetId, 'oc_1');
  assert.equal(review.targetKind, 'group');
  assert.deepEqual(review.mentions, ['@all', 'Alex', '@Sam']);
  assert.equal(review.replyPreview, 'Alex: see below');
  assert.equal(review.senderLabel, 'Persona Bot');
  assert.equal(review.senderIdentity, 'bot');
  assert.equal(review.senderKey, 'larkcli:bot');
  assert.deepEqual(review.attachments, ['a.pdf', 'b.xlsx']);
  assert.equal(review.truncated, true);
  assert.equal(review.truncationReason, 'preview_cap');
  assert.equal(review.originalRunes, 8001);
  assert.equal(review.blocked, false);
  assert.equal(review.hasEditableDraft, true);
  assert.deepEqual(interactionResolution(editable, 'allow', {}), { allow: true });

  const structuredReply = makePermissionDecision({
    tool_name: 'mail_send', outward_write: true,
    message_preview: { body: 'Hello', reply_preview: { sender: 'Alex', text: 'See below' }, attachments: ['a.pdf'] }
  });
  assert.equal(interactionOutboundBodyReview(structuredReply).replyPreview, 'Alex: See below');

  const cut = makePermissionDecision({ tool_name: 'larkx_send', outward_write: true, message_preview: basePreview });
  const cutReview = interactionOutboundBodyReview(cut);
  assert.equal(cutReview.blocked, true);
  assert.equal(cutReview.reviewableTruncation, true);
  assert.throws(() => interactionResolution(cut, 'allow', {}), /outbound_body_incomplete/);
  assert.deepEqual(interactionResolution(cut, 'allow', { [TRUNCATED_REVIEW_ACK_KEY]: true }), { allow: true });
  assert.equal(interactionOutboundBodyBlocked(cut, false), true);
  assert.equal(interactionOutboundBodyBlocked(cut, true), false);
});

test('shared interactionOutwardCard mirrors server IsOutwardCard across eight channels, outward flag, preview and non-blank editable draft', async () => {
  const channels = ['message_send', 'larkx_send', 'larkx_send_dm', 'larkx_edit', 'mail_send', 'collab_send', 'mcp_outward', 'larkcli'];
  for (const channel of channels) {
    assert.equal(outwardMessageChannel(' ' + channel.toUpperCase() + ' '), true, channel);
    assert.equal(interactionOutwardCard(makePermissionDecision({ tool_name: channel })), true, channel);
    const blocked = makePermissionDecision({ tool_name: channel });
    assert.equal(interactionOutboundBodyReview(blocked).blocked, true, channel);
    assert.throws(() => interactionResolution(blocked, 'allow', {}), /outbound_body_incomplete/, channel);
    const snap = quickApprovalSnapshotFromWire({
      id: 'ix-' + channel, manager: 'work', machine_id: 'm1', session_id: 's1', kind: 'permission', status: 'open', tool_name: channel
    });
    assert.equal(snap.requiresInput, true, channel);
    assert.equal(canQuickAnswerCard('ix-' + channel, undefined, true, false, [snap]), false, channel);
    assert.equal(canQuickAnswerCard('ix-' + channel, undefined, false, false, [snap]), true, channel);
  }
  assert.equal(outwardMessageChannel('Bash'), false);
  assert.equal(wireInteractionOutwardCard({ tool_name: 'Bash', outward_write: true }), true);
  assert.equal(wireInteractionOutwardCard({ tool_name: 'Bash', message_preview: { body: '' } }), true);
  assert.equal(wireInteractionOutwardCard({ tool_name: 'Bash', editable_text: ' draft ' }), true);
  assert.equal(wireInteractionOutwardCard({ tool_name: 'Bash', editable_text: '   ' }), false);
  assert.equal(wireInteractionOutwardCard({ tool_name: 'Read' }), false);
  assert.equal(interactionOutwardCard(makePermissionDecision({ tool_name: 'Bash', outward_write: true })), true);
  assert.equal(interactionOutwardCard(makePermissionDecision({ tool_name: 'Bash', message_preview: { body: '' } })), true);
  assert.equal(interactionOutwardCard(makePermissionDecision({ tool_name: 'Bash', editable_text: '  ' })), false);

  const stubOwner = { scope: () => 'hub-1:work' };
  const previewCard = new AgentDecisionCard(stubOwner, 'work', 'm1', 's1', {
    id: 'perm-out', kind: 'permission', status: 'open', tool_name: 'larkx_send', summary: 'Send', created_at: '2026-12-01T10:00:00Z',
    message_preview: { body: 'Full body' }
  });
  const channelCard = new AgentDecisionCard(stubOwner, 'work', 'm1', 's1', {
    id: 'perm-ch', kind: 'permission', status: 'open', tool_name: 'mail_send', summary: 'Send', created_at: '2026-12-01T10:00:00Z'
  });
  assert.deepEqual(previewCard.quickOptions(), ['deny']);
  assert.deepEqual(channelCard.quickOptions(), ['deny']);

  await assert.rejects(
    () => guardQuickApproval({
      id: 'ix-out', body: { allow: true }, payloadIsOutwardCard: true,
      fetchLiveCards: async () => [], resolve: async () => 'done'
    }),
    /needs_in_app_confirmation/
  );
  assert.equal(await guardQuickApproval({
    id: 'ix-out', body: { allow: false }, payloadIsOutwardCard: true,
    fetchLiveCards: async () => [], resolve: async () => 'denied'
  }), 'denied');

  const cardWithChannel = parseAgentCardPayload({
    variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, toolName: 'message_send'
  });
  assert.equal(cardWithChannel.canApproveInline, false);
  assert.equal(buildApprovalPayload({ ...{
    id: 'p1', machineId: 'm1', sessionId: 's1', kind: 'permission', status: 'open', summary: 'Send',
    toolName: 'message_send', createdAt: '2026-12-01T10:00:00Z', delegating: false, muted: false, quiet: false,
    planThen: '', hasRequiredFields: false
  } }).kind, 'needs_screen');

  const parsedOutward = parseXiaoYiInteraction({
    id: 'xy-out', kind: 'permission', status: 'open', tool_name: 'Bash', message_preview: { body: 'Preview' }
  });
  assert.equal(parsedOutward.requiresAppReview, true);
  assert.equal(buildApprovalPayload(parsedOutward).kind, 'needs_screen');
  const parsedEditable = parseXiaoYiInteraction({
    id: 'xy-edit', kind: 'permission', status: 'open', tool_name: 'Bash', editable_text: 'draft'
  });
  assert.equal(parsedEditable.hasEditableText, true);
  assert.equal(parsedEditable.requiresAppReview, true);
  const parsedPreview = parseXiaoYiInteraction({
    id: 'xy-preview', kind: 'permission', status: 'open', tool_name: 'Bash', message_preview: {}
  });
  assert.equal(parsedPreview.requiresAppReview, true);
  assert.equal(buildApprovalPayload(parsedPreview).kind, 'needs_screen');
});

test('inbox suggestion fold and read-only editable preview expose one inline expand, with new copy in every locale', () => {
  const assistantSrc = readFileSync(
    new URL('../entry/src/main/ets/components/AssistantApprovalCard.ets', import.meta.url), 'utf8'
  );
  assert.match(assistantSrc, /@Local\s+private\s+suggestionExpanded:\s*boolean\s*=\s*false;/);
  const suggestion = assistantSrc.slice(assistantSrc.indexOf('inboxSuggestion()'), assistantSrc.indexOf('@Builder unsupported'));
  assert.match(suggestion, /foldCardText\(/);
  assert.match(suggestion, /maxLines:\s*5/);
  assert.match(suggestion, /text:\s*this\.suggestionExpanded\s*\?\s*this\.formatFeedMarkdown\([^]*?:\s*foldCardText\([^]*?maxLines:\s*5\s*\}\s*\)\.text/);
  const suggestionDisclosure = suggestion.match(/Disclosure\(\{\s*open:\s*this\.suggestionExpanded,\s*kind:\s*'full',\s*viewId:\s*'assistant\.suggestion\.details\.'\s*\+\s*Wire\.text\(this\.item,\s*'id'\),\s*onToggle:\s*\(\):\s*void\s*=>\s*\{\s*Haptics\.selection\(\);\s*this\.suggestionExpanded\s*=\s*!this\.suggestionExpanded;\s*\}\s*\}\)/g) || [];
  assert.equal(suggestionDisclosure.length, 1);
  assert.match(assistantSrc, /@Monitor\('item'\)\s*itemChanged\(\): void \{[^]*?this\.suggestionExpanded\s*=\s*false;[^]*?\}/);

  const formSrc = readFileSync(
    new URL('../entry/src/main/ets/components/InteractionDecisionForm.ets', import.meta.url), 'utf8'
  );
  assert.match(formSrc, /@Local\s+private\s+editablePreviewExpanded:\s*boolean\s*=\s*false;/);
  assert.match(formSrc, /@Local\s+private\s+ackTruncatedReview:\s*boolean\s*=\s*false;/);
  const markdownExpanded = formSrc.match(/MarkdownText\(\{[^]*?text:\s*this\.readOnly\s*&&\s*this\.currentEditablePreviewExpanded\(\)\s*\?\s*this\.renderOutwardMarkdown\(this\.currentEditedTextDraft\(\)\)\s*:\s*foldCardText\(this\.renderOutwardMarkdown\(this\.currentEditedTextDraft\(\)\),\s*\{\s*maxLines:\s*4\s*\}\)\.text[^]*?\}\)/);
  assert.ok(markdownExpanded, 'markdown read-only editable preview must switch from 4-line fold to full text');
  assert.match(formSrc, /if\s*\(this\.readOnly\s*&&\s*this\.currentEditablePreviewExpanded\(\)\)\s*\{\s*Text\(this\.isOutwardApproval\(\)\s*\?\s*this\.renderOutwardPlain\(this\.currentEditedTextDraft\(\)\)\s*:\s*this\.currentEditedTextDraft\(\)\)[^]*?\.id\('interaction\.permission\.editable_preview\.expanded'\)/);
  assert.match(formSrc, /foldCardText\(this\.isOutwardApproval\(\)\s*\?\s*this\.renderOutwardPlain\(this\.currentEditedTextDraft\(\)\)\s*:\s*this\.currentEditedTextDraft\(\),\s*\{\s*maxLines:\s*4\s*\}\)\.text[^]*?\.maxLines\(4\)[^]*?\.id\('interaction\.permission\.editable_preview\.folded'\)/);
  const toggles = formSrc.match(/Disclosure\(\{\s*open:\s*this\.currentEditablePreviewExpanded\(\),\s*kind:\s*'full',\s*viewId:\s*'interaction\.permission\.editable_preview\.toggle',\s*onToggle:\s*\(\)\s*=>\s*\{\s*Haptics\.tap\(\);\s*this\.ensureOccurrenceScoped\(\);\s*this\.editablePreviewExpanded\s*=\s*!this\.currentEditablePreviewExpanded\(\);\s*\}\s*\}\)/g) || [];
  assert.equal(toggles.length, 2, 'both markdown and plain read-only editable preview branches need one full expand disclosure');
  const resetForm = formSrc.match(/^  private resetForm\(\): void \{[^]*?^  \}/m);
  assert.ok(resetForm);
  assert.match(resetForm[0], /this\.ackTruncatedReview\s*=\s*false;/);
  assert.match(resetForm[0], /this\.editablePreviewExpanded\s*=\s*false;/);

  const required = [
    'permission_body_to', 'permission_body_mentions', 'permission_body_reply', 'permission_body_sender',
    'permission_body_truncated_meta', 'permission_body_truncated_meta_unknown_length',
    'permission_body_truncated_editable', 'permission_body_truncated_review',
    'permission_truncation_reason_transport_cap', 'permission_truncation_reason_preview_cap',
    'permission_truncation_reason_summary_cap', 'permission_truncation_reason_card_cap',
    'permission_truncation_reason_unknown'
  ];
  const maps = new Map();
  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const parsed = JSON.parse(readFileSync(
      new URL(`../entry/src/main/resources/${loc}/element/outbound_senders_items.json`, import.meta.url), 'utf8'
    ));
    maps.set(loc, new Map(parsed.string.map((entry) => [entry.name, entry.value])));
  }
  const baseKeys = [...maps.get('base').keys()].sort();
  for (const loc of ['en_US', 'zh_CN', 'ja_JP']) {
    assert.deepEqual([...maps.get(loc).keys()].sort(), baseKeys, `${loc} keys must match base`);
  }
  for (const key of required) {
    for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
      assert.ok(String(maps.get(loc).get(key) || '').trim().length > 0, `${loc} missing ${key}`);
    }
  }
});


function formMethod(source, name) {
  const match = source.match(new RegExp(`^  private (?:async )?${name}\\([^]*?^  \\}`, 'm'));
  assert.ok(match, `missing InteractionDecisionForm.${name}`);
  return match[0];
}

function createFormHarness() {
  const source = readFileSync(
    new URL('../entry/src/main/ets/components/InteractionDecisionForm.ets', import.meta.url), 'utf8'
  );
  const names = [
    'resetForm', 'refreshApprovalExplanation', 'ensureOccurrenceScoped', 'permissionSenderState',
    'currentEditedTextDraft', 'currentAckHardBlocks', 'currentAckTruncatedReview', 'currentEditablePreviewExpanded',
    'supportsVoiceEditReason', 'shouldShowEditReasonChips', 'currentEditReason', 'permissionHardBlockSatisfied',
    'permissionTextEdited', 'permissionEditedTextBlank', 'permissionHasDenyReason', 'canRespond',
    'permissionAllowed', 'answerValues'
  ];
  const methods = names.map((name) => formMethod(source, name));
  const requestChanged = source.match(/^  @Monitor\('request'[^\n]*requestChanged\(\): void \{ this\.resetForm\(\); \}$/m);
  assert.ok(requestChanged, 'missing one-line requestChanged monitor');
  const classSource = `class Form {\n${methods.join('\n')}\n${requestChanged[0].replace(/^  @Monitor\([^)]*\)\s*/, '')}\n}`;
  const bindings = {
    Wire,
    tr: (key) => key,
    ...OutboundSendersModel,
    ...DecisionModel
  };
  const Form = new Function(
    ...Object.keys(bindings),
    stripTypeScriptTypes(classSource, { mode: 'transform' }) + '\nreturn Form;'
  )(...Object.values(bindings));
  const form = new Form();
  Object.assign(form, {
    request: null,
    readOnly: false,
    busy: false,
    explainMounted: false,
    selected: 'allow',
    textValues: {},
    questionPicks: {},
    formValues: {},
    questionOptions: {},
    senderChoice: '',
    editedTextDraft: '',
    editingOutboundText: false,
    ackHardBlocks: false,
    ackTruncatedReview: false,
    editablePreviewExpanded: false,
    editReason: '',
    activeOccurrenceKey: '',
    denyExplaining: false,
    detailsOpen: false,
    reviewReportExpanded: false,
    reviewReportExpandedUid: '',
    aiExplanation: '',
    aiExplanationKey: '',
    aiExplanationSeq: 0,
    admission: () => true,
    taskQueue: undefined,
    taskCard: undefined,
    taskAgent: undefined,
    model: {
      connected: false,
      demo: false,
      language: 'en',
      profile: {},
      rosterDefaultId: '',
      canApprove: () => true
    }
  });
  return form;
}

function truncatedOutwardCard(id, preview = {}) {
  return makePermissionDecision({
    id,
    tool_name: 'larkx_send',
    outward_write: true,
    message_preview: {
      body: 'cut prefix',
      truncated: true,
      truncation_reason: 'preview_cap',
      original_runes: 9001,
      ...preview
    }
  });
}

function editableOutwardCard(id, text) {
  return makePermissionDecision({
    id,
    tool_name: 'larkx_send',
    outward_write: true,
    editable_text: text
  });
}

test('interactionOccurrenceKey includes normalized preview body and truncation metadata so same-id preview changes rotate the key', () => {
  const base = truncatedOutwardCard('key-card', { body: 'Line one\r\nLine two' });
  const lf = truncatedOutwardCard('key-card', { body: 'Line one\nLine two' });
  assert.equal(interactionOccurrenceKey(base), interactionOccurrenceKey(lf), 'line endings normalize to LF');
  assert.notEqual(interactionOccurrenceKey(base), interactionOccurrenceKey(truncatedOutwardCard('key-card', { body: 'Line one\nChanged' })));
  assert.notEqual(interactionOccurrenceKey(base), interactionOccurrenceKey(truncatedOutwardCard('key-card', { body: 'Line one\nLine two', truncation_reason: 'summary_cap' })));
  assert.notEqual(interactionOccurrenceKey(base), interactionOccurrenceKey(truncatedOutwardCard('key-card', { body: 'Line one\nLine two', original_runes: 12000 })));
  assert.notEqual(interactionOccurrenceKey(base), interactionOccurrenceKey(truncatedOutwardCard('key-card', { body: 'Line one\nLine two', truncated: false, truncation_reason: '' })));
  const missing = makePermissionDecision({ id: 'key-card', tool_name: 'larkx_send', outward_write: true });
  const plain = makePermissionDecision({ id: 'key-card', tool_name: 'Bash' });
  assert.notEqual(interactionOccurrenceKey(missing), interactionOccurrenceKey(plain), 'missingPreview is part of the key');
  assert.notEqual(interactionOccurrenceKey(missing), interactionOccurrenceKey(base));
});

test('InteractionDecisionForm synchronously resets truncation review ack across card id, preview body and truncation metadata changes', () => {
  const cardA = truncatedOutwardCard('trunc-card', { body: 'cut body A' });
  const cardB = truncatedOutwardCard('other-card', { body: 'cut body B' });
  const sameIdNewBody = truncatedOutwardCard('trunc-card', { body: 'cut body A updated' });
  const sameIdNewReason = truncatedOutwardCard('trunc-card', { body: 'cut body A updated', truncation_reason: 'summary_cap' });
  const sameIdMissingPreview = makePermissionDecision({ id: 'trunc-card', tool_name: 'larkx_send', outward_write: true });

  const form = createFormHarness();
  form.request = cardA;
  form.resetForm();
  assert.equal(form.currentAckTruncatedReview(), false);
  assert.equal(form.permissionAllowed(), false);
  form.ackTruncatedReview = true;
  assert.equal(form.currentAckTruncatedReview(), true);
  assert.equal(form.permissionAllowed(), true);
  assert.equal(form.answerValues()[TRUNCATED_REVIEW_ACK_KEY], true);

  // D1(a): different request id.
  form.request = cardB;
  assert.equal(form.currentAckTruncatedReview(), false, 'sync getter must drop stale ack before requestChanged');
  form.requestChanged();
  assert.equal(form.ackTruncatedReview, false);
  assert.equal(form.permissionAllowed(), false);
  assert.equal(TRUNCATED_REVIEW_ACK_KEY in form.answerValues(), false);

  // D1(b): same request id, updated preview body.
  form.request = cardA;
  form.resetForm();
  form.ackTruncatedReview = true;
  assert.equal(form.currentAckTruncatedReview(), true);
  form.request = sameIdNewBody;
  assert.equal(form.currentAckTruncatedReview(), false, 'same id with new preview body must rotate synchronously');
  form.requestChanged();
  assert.equal(form.ackTruncatedReview, false);
  assert.equal(form.permissionAllowed(), false);
  assert.equal(TRUNCATED_REVIEW_ACK_KEY in form.answerValues(), false);

  // D1(b): same request id and body, updated truncation_reason.
  form.request = sameIdNewBody;
  form.resetForm();
  form.ackTruncatedReview = true;
  form.request = sameIdNewReason;
  assert.equal(form.currentAckTruncatedReview(), false, 'same id with new truncation reason must rotate synchronously');
  form.requestChanged();
  assert.equal(form.ackTruncatedReview, false);
  assert.equal(form.permissionAllowed(), false);
  assert.equal(TRUNCATED_REVIEW_ACK_KEY in form.answerValues(), false);

  // Same id preview removed must also reset and stay fail-closed.
  form.request = cardA;
  form.resetForm();
  form.ackTruncatedReview = true;
  form.request = sameIdMissingPreview;
  assert.equal(form.currentAckTruncatedReview(), false, 'same id missing-preview transition must rotate synchronously');
  form.requestChanged();
  assert.equal(form.ackTruncatedReview, false);
  assert.equal(form.permissionAllowed(), false);
  assert.equal(TRUNCATED_REVIEW_ACK_KEY in form.answerValues(), false);

  // ensureOccurrenceScoped also clears the stored ack when a stale callback runs after a card switch.
  form.request = cardA;
  form.resetForm();
  form.ackTruncatedReview = true;
  form.request = cardB;
  assert.equal(form.currentAckTruncatedReview(), false);
  form.ensureOccurrenceScoped();
  assert.equal(form.ackTruncatedReview, false);
  assert.equal(form.permissionAllowed(), false);
  assert.equal(TRUNCATED_REVIEW_ACK_KEY in form.answerValues(), false);
});

test('InteractionDecisionForm resets read-only editable preview expansion across new id and same-id editable updates', () => {
  const cardA = editableOutwardCard('edit-card', 'Editable preview A');
  const cardB = editableOutwardCard('edit-other', 'Editable preview B');
  const sameId = editableOutwardCard('edit-card', 'Editable preview A updated');

  const form = createFormHarness();
  form.readOnly = true;
  form.request = cardA;
  form.resetForm();
  form.editablePreviewExpanded = true;
  assert.equal(form.currentEditablePreviewExpanded(), true);

  // D2(a): different request id.
  form.request = cardB;
  assert.equal(form.currentEditablePreviewExpanded(), false, 'sync getter must drop stale expansion before requestChanged');
  form.requestChanged();
  assert.equal(form.editablePreviewExpanded, false);

  // D2(b): same id with new editable_text/raw.
  form.request = cardA;
  form.resetForm();
  form.readOnly = true;
  form.editablePreviewExpanded = true;
  assert.equal(form.currentEditablePreviewExpanded(), true);
  form.request = sameId;
  assert.equal(form.currentEditablePreviewExpanded(), false);
  form.requestChanged();
  assert.equal(form.editablePreviewExpanded, false);

  form.request = cardA;
  form.resetForm();
  form.readOnly = true;
  form.editablePreviewExpanded = true;
  form.request = cardB;
  assert.equal(form.currentEditablePreviewExpanded(), false);
  form.ensureOccurrenceScoped();
  assert.equal(form.editablePreviewExpanded, false);
});

test('AssistantActivityCards itemChanged resets inbox suggestion expansion on item replacement', () => {
  const source = readFileSync(
    new URL('../entry/src/main/ets/components/AssistantApprovalCard.ets', import.meta.url), 'utf8'
  );
  const itemChanged = source.match(/@Monitor\('item'\)\s*itemChanged\(\): void \{[^]*?^  \}/m);
  assert.ok(itemChanged, 'missing itemChanged');
  const updateReceiptView = source.match(/^  private updateReceiptView\(\): void \{[^]*?^  \}/m);
  assert.ok(updateReceiptView, 'missing updateReceiptView');
  const classSource = `class Activity {
    messageActionRevision = 0;
    suggestionExpanded = false;
    item = {};
    ${itemChanged[0].replace(/^@Monitor\('item'\)\s*/, '')}
    ${updateReceiptView[0]}
  }`;
  const Activity = new Function(
    'Wire',
    stripTypeScriptTypes(classSource, { mode: 'transform' }) + '\nreturn Activity;'
  )(Wire);
  const view = new Activity();
  view.item = { id: 'suggestion-1', kind: 'inbox_suggestion', body: { text: 'first suggestion' } };
  view.suggestionExpanded = true;
  assert.equal(view.suggestionExpanded, true);
  view.item = { id: 'suggestion-2', kind: 'inbox_suggestion', body: { text: 'second suggestion' } };
  view.itemChanged();
  assert.equal(view.suggestionExpanded, false);
  assert.equal(view.messageActionRevision, 1);
});

function interactionFormSource() {
  return readFileSync(
    new URL('../entry/src/main/ets/components/InteractionDecisionForm.ets', import.meta.url),
    'utf8'
  );
}

function compileFormHandler(form, pattern, label, hapticsStub = { selection() {}, tap() {} }) {
  const source = interactionFormSource();
  const match = source.match(pattern);
  assert.ok(match, `missing ${label}`);
  const factory = new Function('Haptics', `return function handler(checked) {${match[1]}};`);
  const handler = factory(hapticsStub);
  return (...args) => handler.call(form, ...args);
}

function truncatedReviewAckHandler(form) {
  return compileFormHandler(
    form,
    /\.onChange\(\(checked: boolean\) => \{([^{}]*)\}\)\s*\.id\('interaction\.permission\.truncated_review'\)/,
    'truncated review Checkbox.onChange handler'
  );
}

function editablePreviewExpandHandler(form) {
  return compileFormHandler(
    form,
    /viewId:\s*'interaction\.permission\.editable_preview\.toggle',\s*onToggle:\s*\(\)\s*=>\s*\{([^{}]*)\}/,
    'editable preview expand onToggle handler'
  );
}

test('truncated review confirmation row uses native Checkbox.onChange bound id, accessibility and selected state', () => {
  const formSrc = interactionFormSource();
  const boxAt = formSrc.indexOf("Checkbox({ name: 'interaction.permission.truncated_review_box' })");
  assert.ok(boxAt > 0, 'missing native truncated review Checkbox');
  const rowId = "interaction.permission.truncated_review_row')";
  const rowEnd = formSrc.indexOf(rowId, boxAt);
  assert.ok(rowEnd > boxAt, 'missing truncated review row id');
  const block = formSrc.slice(boxAt, rowEnd + rowId.length);
  assert.match(block, /\.select\(this\.currentAckTruncatedReview\(\)\)/);
  assert.match(block, /\.accessibilityText\(tr\('permission_body_truncated_review'\)\)/);
  assert.match(block, /\.accessibilitySelected\(this\.currentAckTruncatedReview\(\)\)/);
  assert.match(block, /\.enabled\(this\.canRespond\(\)\)/);
  assert.match(
    block,
    /\.onChange\(\(checked: boolean\) => \{\s*if \(!this\.canRespond\(\)\) return;\s*Haptics\.selection\(\);\s*this\.ensureOccurrenceScoped\(\);\s*this\.ackTruncatedReview = checked;\s*\}\)\s*\.id\('interaction\.permission\.truncated_review'\)/
  );
  assert.doesNotMatch(block, /hitTestBehavior|accessibilityLevel\('no'\)|accessibilityGroup\(/);
  assert.doesNotMatch(block, /\.onClick\(/);
  assert.match(
    block,
    /\.opacity\(this\.canRespond\(\) \? 1 : 0\.58\)\s*\.enabled\(this\.canRespond\(\)\)\s*\.id\('interaction\.permission\.truncated_review_row'\)/
  );
});

test('truncated review Checkbox.onChange handler keeps canRespond guard, occurrence reset order and reset on request change', () => {
  const form = createFormHarness();
  const toggle = truncatedReviewAckHandler(form);
  const cardA = truncatedOutwardCard('cb-card', { body: 'cut body A' });
  const cardB = truncatedOutwardCard('cb-other', { body: 'cut body B' });

  form.request = cardA;
  form.resetForm();
  assert.equal(form.permissionAllowed(), false);

  form.busy = true;
  toggle(true);
  assert.equal(form.currentAckTruncatedReview(), false, 'canRespond guard blocks ack while busy');
  assert.equal(form.permissionAllowed(), false);
  form.busy = false;

  toggle(true);
  assert.equal(form.currentAckTruncatedReview(), true);
  assert.equal(form.permissionAllowed(), true);
  toggle(false);
  assert.equal(form.currentAckTruncatedReview(), false);
  assert.equal(form.permissionAllowed(), false);

  toggle(true);
  assert.equal(form.currentAckTruncatedReview(), true);
  form.request = cardB;
  toggle(false);
  assert.equal(form.ackTruncatedReview, false);
  assert.equal(form.currentAckTruncatedReview(), false);
  assert.equal(form.activeOccurrenceKey, interactionOccurrenceKey(cardB));

  form.request = cardA;
  form.resetForm();
  toggle(true);
  assert.equal(form.ackTruncatedReview, true);
  form.request = cardB;
  toggle(true);
  assert.equal(form.ackTruncatedReview, true);
  assert.equal(form.currentAckTruncatedReview(), true);
  assert.equal(form.activeOccurrenceKey, interactionOccurrenceKey(cardB));

  form.requestChanged();
  assert.equal(form.ackTruncatedReview, false);
  assert.equal(form.currentAckTruncatedReview(), false);
});

test('nested data.interaction outward markers fail closed across wire guard, XiaoYi safety, snapshot and quick approval', async () => {
  const nestedOutwardCases = [
    { data: { interaction: { tool_name: 'larkx_send' } } },
    { data: { interaction: { toolName: 'message_send' } } },
    { data: { interaction: { outward_write: true } } },
    { data: { interaction: { outwardWrite: true } } },
    { data: { interaction: { message_preview: { body: 'Preview' } } } },
    { data: { interaction: { messagePreview: { body: 'Preview' } } } },
    { data: { interaction: { editable_text: 'Draft body' } } },
    { data: { interaction: { editableText: 'Draft body' } } },
    { interaction: { card: { tool_name: 'mail_send' } } },
    { data: { card: { outward_write: true } } },
    { card: { message_preview: { body: 'Preview' } } },
    { data: { interaction: { card: { editable_text: 'Draft' } } } }
  ];
  for (const payload of nestedOutwardCases) {
    const label = JSON.stringify(payload);
    assert.equal(wireInteractionOutwardCard(payload), true, label);
    const safety = evaluateInteractiveApprovalSafety(
      { variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, ...payload },
      'approval', 'p1', 'permission', true
    );
    assert.equal(safety.canApproveInline, false, label);
    assert.equal(safety.blockedReason, 'requires_review', label);
    const card = parseAgentCardPayload({
      variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, ...payload
    });
    assert.equal(card.canApproveInline, false, label);
    assert.equal(card.safetyReason, 'requires_review', label);
    assert.equal(
      parseXiaoYiInteraction({ id: 'xy-nested', kind: 'permission', status: 'open', ...payload }).requiresAppReview,
      true,
      label
    );
    const snap = quickApprovalSnapshotFromWire({
      id: 'ix-nested', manager: 'work', machine_id: 'm1', session_id: 's1', kind: 'permission', status: 'open', ...payload
    });
    assert.ok(snap, label);
    assert.equal(snap.requiresInput, true, label);
    assert.equal(canQuickAnswerCard('ix-nested', undefined, true, false, [snap]), false, label);
    await assert.rejects(
      () => guardQuickApproval({
        id: 'ix-nested', body: { allow: true }, payloadIsOutwardCard: wireInteractionOutwardCard(payload),
        fetchLiveCards: async () => [], resolve: async () => 'done'
      }),
      /needs_in_app_confirmation/,
      label
    );
  }

  const nonOutwardCases = [
    { data: { interaction: { tool_name: 'Bash' } } },
    { data: { interaction: { tool_name: 'Read', editable_text: '   ' } } },
    { data: { interaction: {} } },
    { data: { interaction: { tool_name: 'Bash', summary: 'ordinary command' } } },
    { interaction: { tool_name: 'Bash' } },
    { data: { tool_name: 'Bash' } }
  ];
  for (const payload of nonOutwardCases) {
    const label = JSON.stringify(payload);
    assert.equal(wireInteractionOutwardCard(payload), false, label);
    const safety = evaluateInteractiveApprovalSafety(
      { variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, ...payload },
      'approval', 'p1', 'permission', true
    );
    assert.equal(safety.canApproveInline, true, label);
    const card = parseAgentCardPayload({
      variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, ...payload
    });
    assert.equal(card.canApproveInline, true, label);
    assert.equal(
      parseXiaoYiInteraction({ id: 'xy-plain', kind: 'permission', status: 'open', ...payload }).requiresAppReview,
      false,
      label
    );
  }

  assert.equal(interactionOutwardCard(makePermissionDecision({ data: { interaction: { tool_name: 'larkx_send' } } })), true);
  assert.equal(interactionOutwardCard(makePermissionDecision({ data: { interaction: { tool_name: 'Bash' } } })), false);
});

function mulberry32(seed) {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6D2B79F5) >>> 0;
    let value = state;
    value = Math.imul(value ^ (value >>> 15), value | 1);
    value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
    return ((value ^ (value >>> 14)) >>> 0) / 4294967296;
  };
}

const LOCAL_REVIEW_KEYS = [
  TRUNCATED_REVIEW_ACK_KEY,
  'ack_truncated_review',
  'truncated_review_ack',
  'truncated_review_acknowledged',
  'truncatedReviewAck'
];

function assertNoLocalReviewKeys(payload, context) {
  for (const key of LOCAL_REVIEW_KEYS) {
    assert.equal(Object.prototype.hasOwnProperty.call(payload, key), false, `${context}: leaked top-level ${key}`);
  }
  const serialized = JSON.stringify(payload);
  for (const key of LOCAL_REVIEW_KEYS) {
    assert.equal(serialized.includes(`"${key}"`), false, `${context}: leaked nested ${key}`);
  }
}

test('fixed-seed occurrence-scoped approval state machine preserves reset, fail-closed approval and wire payload invariants', () => {
  const form = createFormHarness();
  const toggleAck = truncatedReviewAckHandler(form);
  const toggleExpand = editablePreviewExpandHandler(form);
  const cards = [
    truncatedOutwardCard('model-trunc', { body: 'cut body A' }),
    truncatedOutwardCard('model-trunc', { body: 'cut body A rewritten' }),
    truncatedOutwardCard('model-trunc', { body: 'cut body A', truncation_reason: 'summary_cap' }),
    truncatedOutwardCard('model-trunc', { body: 'cut body A', original_runes: 12000 }),
    truncatedOutwardCard('model-other', { body: 'cut body B' }),
    makePermissionDecision({ id: 'model-missing', tool_name: 'larkx_send', outward_write: true }),
    editableOutwardCard('model-edit', 'Draft A'),
    editableOutwardCard('model-edit', 'Draft A updated'),
    makePermissionDecision({ id: 'model-plain', tool_name: 'Bash', summary: 'Read file' }),
    makePermissionDecision({
      id: 'model-trunc-edit', tool_name: 'larkx_send', outward_write: true, editable_text: 'Complete draft',
      message_preview: { body: 'cut', truncated: true, truncation_reason: 'preview_cap', original_runes: 500 }
    })
  ];

  for (const seed of [0x51203, 0x40625, 0x20261231]) {
    const random = mulberry32(seed);
    const pick = (size) => Math.floor(random() * size);
    form.request = cards[0];
    form.resetForm();
    let expectedAck = false;
    let expectedExpanded = false;

    const checkInvariants = (step, op) => {
      const context = `seed=${seed} step=${step} op=${op}`;
      const request = form.request;
      assert.equal(form.activeOccurrenceKey, interactionOccurrenceKey(request), `${context}: active occurrence key`);
      assert.equal(form.currentAckTruncatedReview(), expectedAck, `${context}: ack getter`);
      assert.equal(form.currentEditablePreviewExpanded(), expectedExpanded, `${context}: expand getter`);
      assert.equal(form.ackTruncatedReview, expectedAck, `${context}: stored ack`);
      assert.equal(form.editablePreviewExpanded, expectedExpanded, `${context}: stored expand`);
      const values = form.answerValues();
      if (!form.currentAckTruncatedReview()) {
        assert.equal(TRUNCATED_REVIEW_ACK_KEY in values, false, `${context}: unacked payload carries local key`);
      }
      const review = interactionOutboundBodyReview(request);
      if (review && review.blocked && !review.reviewableTruncation) {
        assert.equal(form.permissionAllowed(), false, `${context}: blocked non-reviewable card approves`);
        assert.throws(() => interactionResolution(request, 'allow', values), /outbound_body_incomplete/, context);
      }
      if (review && review.reviewableTruncation) {
        if (!form.currentAckTruncatedReview()) {
          assert.equal(form.permissionAllowed(), false, `${context}: unacked truncated card approves`);
          assert.throws(() => interactionResolution(request, 'allow', values), /outbound_body_incomplete/, context);
        } else {
          assert.equal(form.permissionAllowed(), true, `${context}: acked truncated card must be approvable`);
          assert.equal(values[TRUNCATED_REVIEW_ACK_KEY], true, `${context}: acked values must carry local key`);
          const wire = interactionResolution(request, 'allow', values);
          assert.equal(wire.allow, true, `${context}: acked allow wire`);
          assertNoLocalReviewKeys(wire, `${context} acked allow`);
        }
        assert.equal(interactionPermissionOffersAlways(request, undefined, ''), false, `${context}: truncated card offers always`);
        assert.throws(() => interactionResolution(request, 'allow_session', values), /outbound_body_incomplete/, context);
        assert.throws(
          () => interactionResolution(request, 'allow_session', { [TRUNCATED_REVIEW_ACK_KEY]: true }),
          /outbound_body_incomplete/,
          context
        );
      }
      if (interactionOutwardCard(request)) {
        assert.throws(
          () => interactionResolution(request, 'allow_session', values),
          /unsupported|outbound_body_incomplete/,
          `${context}: outward allow_session`
        );
      }
      const denyWire = interactionResolution(request, 'deny', { [TRUNCATED_REVIEW_ACK_KEY]: true });
      assert.equal(denyWire.allow, false, `${context}: deny wire`);
      assertNoLocalReviewKeys(denyWire, `${context} deny`);
      try {
        const allowWire = interactionResolution(request, 'allow', values);
        assertNoLocalReviewKeys(allowWire, `${context} allow`);
      } catch (err) {
        assert.match(
          String(err && err.message ? err.message : err),
          /outbound_body_incomplete|required|unsupported|voice_lint_ack_required|invalid_sender_selection/,
          context
        );
      }
    };

    for (let step = 0; step < 220; step++) {
      const roll = pick(100);
      let op = '';
      if (roll < 18) {
        op = 'switch';
        let next = pick(cards.length);
        if (cards[next] === form.request) next = (next + 1) % cards.length;
        form.request = cards[next];
        form.requestChanged();
        expectedAck = false;
        expectedExpanded = false;
      } else if (roll < 34) {
        op = 'stale-switch';
        let next = pick(cards.length);
        if (cards[next] === form.request) next = (next + 1) % cards.length;
        form.request = cards[next];
        const nextKey = interactionOccurrenceKey(form.request);
        const changed = nextKey !== form.activeOccurrenceKey;
        if (changed) {
          assert.equal(form.currentAckTruncatedReview(), false, `seed=${seed} step=${step}: stale ack getter`);
          assert.equal(form.currentEditablePreviewExpanded(), false, `seed=${seed} step=${step}: stale expand getter`);
          assert.equal(TRUNCATED_REVIEW_ACK_KEY in form.answerValues(), false, `seed=${seed} step=${step}: stale ack payload`);
        }
        form.ensureOccurrenceScoped();
        if (changed) {
          expectedAck = false;
          expectedExpanded = false;
        }
      } else if (roll < 46) {
        op = 'reset';
        form.requestChanged();
        expectedAck = false;
        expectedExpanded = false;
      } else if (roll < 62) {
        op = 'ack-toggle';
        const checked = random() < 0.5;
        const canRespond = form.canRespond();
        toggleAck(checked);
        if (canRespond) expectedAck = checked;
      } else if (roll < 74) {
        op = 'expand-toggle';
        toggleExpand();
        expectedExpanded = !expectedExpanded;
      } else if (roll < 88) {
        op = 'approve-attempt';
        const request = form.request;
        const values = form.answerValues();
        if (form.permissionAllowed()) {
          const wire = interactionResolution(request, 'allow', values);
          assertNoLocalReviewKeys(wire, `seed=${seed} step=${step} approve`);
        } else {
          assert.throws(
            () => interactionResolution(request, 'allow', values),
            /outbound_body_incomplete|required|unsupported|voice_lint_ack_required|invalid_sender_selection/,
            `seed=${seed} step=${step} approve blocked`
          );
        }
      } else {
        op = 'ensure';
        form.ensureOccurrenceScoped();
      }
      checkInvariants(step, op);
    }
  }
});
