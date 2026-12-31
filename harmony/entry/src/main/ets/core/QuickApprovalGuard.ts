/**
 * Pure TypeScript fail-closed guard for `requires_review` full-card gating (#44443)
 * and launch-restored/cached interaction revalidation before quick Allow/Approve (#44641).
 * Keeps quick Deny available while blocking quick Allow/Approve outside the full card.
 * Zero ArkUI or platform imports.
 */

export const QUICK_APPROVAL_NEEDS_CONFIRMATION: string = 'needs_in_app_confirmation';
export const INTERACTION_INPUT_CATEGORY: string = 'INTERACTION_INPUT';

/** The eight outward message channels, mirrored from server `proto.OutwardMessageChannel`. */
export const OUTWARD_MESSAGE_CHANNELS: readonly string[] = [
  'message_send',
  'larkx_send',
  'larkx_send_dm',
  'larkx_edit',
  'mail_send',
  'collab_send',
  'mcp_outward',
  'larkcli'
];

/** Mirrors server `proto.OutwardMessageChannel`: trims and lowercases the channel name. */
export function outwardMessageChannel(channel: string): boolean {
  const clean = (channel || '').trim().toLowerCase();
  return clean.length > 0 && OUTWARD_MESSAGE_CHANNELS.includes(clean);
}

export interface QuickApprovalCardSnapshot {
  id: string;
  createdAt?: string;
  manager?: string;
  machine?: string;
  session?: string;
  canSubmit: boolean;
  supervisorHeld?: boolean;
  readOnlyBlocked?: boolean;
  requiresInput: boolean;
  requiresReview?: boolean;
  reviewStateEstablished?: boolean;
  authoritativeLive?: boolean;
  group?: string;
}

export interface WireInteractionOwnership {
  manager: string;
  machine: string;
  session: string;
}

export interface QuickApprovalSnapshotOptions {
  readOnlyBlocked?: boolean;
  group?: string;
  /**
   * True ONLY when decoded directly from an authoritative live `GET /api/v1/interactions` Hub
   * response in this process. Real Go Hubs serialize `requires_review` with `omitempty` (omitting
   * `false` and emitting `true`), so an authoritative live row establishes review state even when
   * `requires_review` is omitted on the wire; cached/restored/push payloads must leave this false.
   */
  authoritativeLive?: boolean;
}

export interface QuickApprovalGuardOptions<T> {
  id: string;
  group?: string;
  manager?: string;
  machine?: string;
  session?: string;
  occurrence?: string;
  body: Record<string, Object>;
  payloadRequiresReview?: boolean;
  payloadIsOutwardCard?: boolean;
  liveLoaded?: readonly QuickApprovalCardSnapshot[];
  fetchLiveCards: () => Promise<readonly QuickApprovalCardSnapshot[]>;
  resolve: (body: Record<string, Object>) => Promise<T>;
}

function asRecord(value: Object | null | undefined): Record<string, Object> | null {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null;
  return value as Record<string, Object>;
}

function readStr(obj: Record<string, Object> | null, key: string): string {
  if (!obj) return '';
  const value = obj[key];
  return typeof value === 'string' ? (value as string) : '';
}

function hasPreviewObject(obj: Record<string, Object> | null, snakeKey: string, camelKey: string): boolean {
  if (!obj) return false;
  if (Object.keys(obj).includes(snakeKey)) {
    const value = obj[snakeKey];
    return value !== undefined && value !== null;
  }
  if (Object.keys(obj).includes(camelKey)) {
    const value = obj[camelKey];
    return value !== undefined && value !== null;
  }
  return false;
}

function recordIsOutwardCard(obj: Record<string, Object> | null): boolean {
  if (!obj) return false;
  if (readBoolLoose(obj, 'outward_write') || readBoolLoose(obj, 'outwardWrite')) return true;
  if (hasPreviewObject(obj, 'message_preview', 'messagePreview')) return true;
  if (readStr(obj, 'editable_text').trim().length > 0 || readStr(obj, 'editableText').trim().length > 0) return true;
  return outwardMessageChannel(readStr(obj, 'tool_name') || readStr(obj, 'toolName'));
}

/**
 * Mirrors server `proto.Interaction.IsOutwardCard`: `outward_write`, a present `message_preview`, a non-blank
 * `editable_text`, or one of the eight outward channels. Reads a wire row, its nested `interaction`, or a
 * camelCase card map, and is fail-closed when any layer marks the card outward.
 */
export function interactionOutwardCard(payload: Record<string, Object> | null | undefined): boolean {
  const root = asRecord(payload);
  if (!root) return false;
  if (recordIsOutwardCard(root)) return true;
  const interaction = asRecord(root['interaction']);
  if (interaction && recordIsOutwardCard(interaction)) return true;
  const data = asRecord(root['data']);
  if (data && recordIsOutwardCard(data)) return true;
  const nestedInteraction = data ? asRecord(data['interaction']) : null;
  if (nestedInteraction && recordIsOutwardCard(nestedInteraction)) return true;
  const card = asRecord(root['card']);
  if (card && recordIsOutwardCard(card)) return true;
  const interactionCard = interaction ? asRecord(interaction['card']) : null;
  if (interactionCard && recordIsOutwardCard(interactionCard)) return true;
  const dataCard = data ? asRecord(data['card']) : null;
  if (dataCard && recordIsOutwardCard(dataCard)) return true;
  const nestedInteractionCard = nestedInteraction ? asRecord(nestedInteraction['card']) : null;
  if (nestedInteractionCard && recordIsOutwardCard(nestedInteractionCard)) return true;
  return false;
}

function readBoolStrict(obj: Record<string, Object> | null, key: string): boolean | undefined {
  if (!obj) return undefined;
  const value = obj[key];
  if (typeof value === 'boolean') return value as boolean;
  return undefined;
}

function readBoolLoose(obj: Record<string, Object> | null, key: string): boolean {
  if (!obj) return false;
  const value = obj[key];
  return value === true || value === 'true' || value === '1';
}

function recordHasRequiresReview(obj: Record<string, Object> | null): boolean {
  if (!obj) return false;
  if (readBoolLoose(obj, 'requires_review') || readBoolLoose(obj, 'requiresReview')) return true;
  const card = asRecord(obj['card']);
  if (card && (readBoolLoose(card, 'requires_review') || readBoolLoose(card, 'requiresReview'))) return true;
  return false;
}

function recordEstablishesReviewState(obj: Record<string, Object> | null): boolean {
  if (!obj) return false;
  if (readBoolStrict(obj, 'requires_review') !== undefined || readBoolStrict(obj, 'requiresReview') !== undefined) {
    return true;
  }
  const card = asRecord(obj['card']);
  if (card && (readBoolStrict(card, 'requires_review') !== undefined || readBoolStrict(card, 'requiresReview') !== undefined)) {
    return true;
  }
  return false;
}

/**
 * Check BOTH top-level `requires_review` AND nested `card.requires_review`
 * across outer envelope, `interaction`, and `data` wrappers.
 */
export function payloadRequiresReview(payload: Object | null | undefined): boolean {
  const root = asRecord(payload);
  if (!root) return false;
  if (recordHasRequiresReview(root)) return true;
  const interaction = asRecord(root['interaction']);
  if (recordHasRequiresReview(interaction)) return true;
  const data = asRecord(root['data']);
  if (recordHasRequiresReview(data)) return true;
  const nestedInteraction = data ? asRecord(data['interaction']) : null;
  if (recordHasRequiresReview(nestedInteraction)) return true;
  return false;
}

/**
 * Whether a live-fetched payload affirmatively carries a boolean `requires_review`
 * (top-level or on `card`), matching iOS `requiresReview != nil || card?.requiresReview != nil`.
 */
export function payloadEstablishesReviewState(payload: Object | null | undefined): boolean {
  const root = asRecord(payload);
  if (!root) return false;
  if (recordEstablishesReviewState(root)) return true;
  const interaction = asRecord(root['interaction']);
  if (recordEstablishesReviewState(interaction)) return true;
  const data = asRecord(root['data']);
  if (recordEstablishesReviewState(data)) return true;
  const nestedInteraction = data ? asRecord(data['interaction']) : null;
  if (recordEstablishesReviewState(nestedInteraction)) return true;
  return false;
}

/**
 * Returns `true` ONLY for quick-approve payloads (`allow: true` or `approve: true`).
 * Quick Deny (`allow: false`) and Plan Reject (`approve: false`) return `false`.
 */
export function isQuickApprovePayload(body: Record<string, Object> | null | undefined): boolean {
  if (!body || typeof body !== 'object' || Array.isArray(body)) return false;
  return body['allow'] === true || body['approve'] === true;
}

/** Returns `true` for quick-approve option names; `false` for `'deny'` / `'reject'`. */
export function isQuickApproveChoice(choice: string): boolean {
  return choice === 'allow' || choice === 'approve' || choice === 'allow_session' || choice === 'allow_always';
}

/**
 * Downgrade notification category to `INTERACTION_INPUT` (no quick-Allow action; tap opens session)
 * whenever `requires_review` (top-level or `card.requires_review`) is set.
 */
export function notificationCategoryForPayload(
  rawCategory: string,
  payload: Object | null | undefined
): string {
  const clean = (rawCategory || '').trim();
  if (!payloadRequiresReview(payload)) return clean;
  if (!clean || clean === 'INTERACTION_PERMISSION' || clean === 'INTERACTION_PLAN') {
    return INTERACTION_INPUT_CATEGORY;
  }
  return clean;
}

/** Parse a raw JSON push payload string and resolve its notification category without throwing. */
export function notificationCategoryForRawJson(
  rawCategory: string,
  rawJson: string
): string {
  const clean = (rawCategory || '').trim();
  const trimmed = (rawJson || '').trim();
  if (!trimmed.startsWith('{')) return clean;
  try {
    const decoded = JSON.parse(trimmed) as Object;
    return notificationCategoryForPayload(clean, decoded);
  } catch (err) {
    void err;
    return clean;
  }
}

function hasRequiredField(obj: Record<string, Object> | null): boolean {
  if (!obj) return false;
  const fields = obj['fields'];
  if (!Array.isArray(fields)) return false;
  const list = fields as Object[];
  for (let i = 0; i < list.length; i++) {
    const item = asRecord(list[i]);
    if (item && !readBoolLoose(item, 'optional')) return true;
  }
  return false;
}

function hasNonEmptyArray(obj: Record<string, Object> | null, key: string): boolean {
  if (!obj) return false;
  const value = obj[key];
  return Array.isArray(value) && (value as Object[]).length > 0;
}

function hasHardBlocks(obj: Record<string, Object> | null): boolean {
  if (!obj) return false;
  const report = asRecord(obj['lint_report']);
  return hasNonEmptyArray(report, 'hard_blocks');
}

function hasOptionPreview(obj: Record<string, Object> | null): boolean {
  if (!obj) return false;
  const questions = obj['questions'];
  if (!Array.isArray(questions)) return false;
  const qList = questions as Object[];
  for (let i = 0; i < qList.length; i++) {
    const q = asRecord(qList[i]);
    if (!q) continue;
    if (readStr(q, 'body').trim().length > 0) return true;
    const opts = q['options'];
    if (!Array.isArray(opts)) continue;
    const oList = opts as Object[];
    for (let j = 0; j < oList.length; j++) {
      const opt = asRecord(oList[j]);
      if (opt && readStr(opt, 'preview').trim().length > 0) return true;
    }
  }
  return false;
}

function readUniqueField(obj: Record<string, Object> | null, primaryKey: string, aliasKey: string): string | null {
  if (!obj) return '';
  const primary = readStr(obj, primaryKey).trim();
  const alias = readStr(obj, aliasKey).trim();
  if (primary && alias && primary !== alias) return null;
  return primary || alias;
}

function mergeOwnershipField(
  outer: Record<string, Object>,
  nested: Record<string, Object> | null,
  primaryKey: string,
  aliasKey: string
): string | null {
  const outerVal = readUniqueField(outer, primaryKey, aliasKey);
  if (outerVal === null) return null;
  const nestedVal = readUniqueField(nested, primaryKey, aliasKey);
  if (nestedVal === null) return null;
  if (outerVal && nestedVal && outerVal !== nestedVal) return null;
  return outerVal || nestedVal;
}

/**
 * Decode `(manager, machine, session)` ownership from an interaction wire row.
 * Returns `null` (fail-closed) whenever envelope and nested `interaction` fields (or alias keys)
 * are both non-empty and disagree.
 */
export function resolveStrictWireOwnership(row: Record<string, Object> | null | undefined): WireInteractionOwnership | null {
  const outer = asRecord(row);
  if (!outer) return null;
  const rawNested = asRecord(outer['interaction']);
  const nested = rawNested && Object.keys(rawNested).length > 0 ? rawNested : null;
  const manager = mergeOwnershipField(outer, nested, 'manager', 'manager_id');
  if (manager === null) return null;
  const machine = mergeOwnershipField(outer, nested, 'machine_id', 'machine');
  if (machine === null) return null;
  const session = mergeOwnershipField(outer, nested, 'session_id', 'session');
  if (session === null) return null;
  return { manager, machine, session };
}

/**
 * Decode a raw `/api/v1/interactions` wire row into a normalized `QuickApprovalCardSnapshot`.
 * Returns `null` when the row is malformed, lacks an `id`, or has conflicting envelope vs nested
 * `(manager, machine, session)` ownership.
 */
export function quickApprovalSnapshotFromWire(
  row: Record<string, Object>,
  options?: QuickApprovalSnapshotOptions
): QuickApprovalCardSnapshot | null {
  const ownership = resolveStrictWireOwnership(row);
  if (!ownership) return null;
  const nested = asRecord(row['interaction']);
  const data = nested && Object.keys(nested).length > 0 ? nested : row;
  const id = readStr(data, 'id') || readStr(row, 'id');
  if (!id) return null;
  const kind = readStr(data, 'kind') || readStr(row, 'kind');
  const outerStatus = readStr(row, 'status');
  const innerStatus = readStr(data, 'status');
  const status = outerStatus || innerStatus || 'open';
  const createdAt = readStr(data, 'created_at') || readStr(row, 'created_at');
  const manager = ownership.manager;
  const machine = ownership.machine;
  const session = ownership.session;
  const delegating = readBoolLoose(data, 'delegating') || readBoolLoose(row, 'delegating');
  const supervisorHeld = delegating && kind !== 'question';
  const isOpen = !!id && (status === 'open' || status === 'pending');
  const requiresReview = payloadRequiresReview(row);
  const reviewStateEstablished = payloadEstablishesReviewState(row);
  const authoritativeLive = options?.authoritativeLive === true;
  const tool = readStr(data, 'tool_name').trim();
  const planThen = readStr(data, 'plan_then').trim();
  const contextView = asRecord(data['context_view']);
  const hasContextView = Boolean(contextView && Object.keys(contextView).length > 0);

  const requiresInput =
    requiresReview ||
    interactionOutwardCard(row) ||
    interactionOutwardCard(data) ||
    tool === 'secret_handoff' ||
    tool === 'secret_run' ||
    readBoolLoose(data, 'requires_input') ||
    readBoolLoose(row, 'requires_input') ||
    readBoolLoose(data, 'owner_proposal') ||
    readBoolLoose(data, 'outward_write') ||
    readBoolLoose(row, 'outward_write') ||
    readBoolLoose(data, 'display_only') ||
    readBoolLoose(row, 'display_only') ||
    hasRequiredField(data) ||
    hasRequiredField(row) ||
    hasNonEmptyArray(data, 'sender_options') ||
    hasNonEmptyArray(row, 'sender_options') ||
    typeof data['editable_text'] === 'string' ||
    typeof row['editable_text'] === 'string' ||
    hasHardBlocks(data) ||
    hasHardBlocks(row) ||
    (kind === 'plan' && !!planThen && planThen !== 'acceptEdits' && planThen !== 'default') ||
    (kind === 'question' && (hasContextView || hasOptionPreview(data)));

  const readOnlyBlocked =
    options?.readOnlyBlocked === true ||
    readBoolLoose(data, 'terminal_only') ||
    readBoolLoose(row, 'terminal_only');

  const snapshot: QuickApprovalCardSnapshot = {
    id: id,
    canSubmit: isOpen && !supervisorHeld,
    supervisorHeld: supervisorHeld,
    readOnlyBlocked: readOnlyBlocked,
    requiresInput: requiresInput,
    requiresReview: requiresReview,
    reviewStateEstablished: reviewStateEstablished,
    authoritativeLive: authoritativeLive
  };
  if (createdAt) snapshot.createdAt = createdAt;
  if (manager) snapshot.manager = manager;
  if (machine) snapshot.machine = machine;
  if (session) snapshot.session = session;
  if (options?.group) snapshot.group = options.group;
  return snapshot;
}

/**
 * Mirrors iOS `NotificationActions.answerable`:
 * - Blocks quick Allow/Approve when `payloadHasRequiresReview` is true.
 * - Rejects mismatched `occurrence` (`createdAt`), unsubmittable/supervisor-held cards,
 *   read-only blocked cards, and (for quick Approve only) cards requiring in-app input/review.
 * - Preserves quick Deny (`isApprove === false`) even on `requires_review` / `requiresInput` cards.
 */
export function canQuickAnswerCard(
  id: string,
  occurrence: string | undefined,
  isApprove: boolean,
  payloadHasRequiresReview: boolean,
  cards: readonly QuickApprovalCardSnapshot[]
): boolean {
  if (isApprove && payloadHasRequiresReview) return false;
  for (let i = 0; i < cards.length; i++) {
    const card = cards[i];
    if (card.id !== id) continue;
    if (occurrence && card.createdAt !== occurrence) return false;
    if (!card.canSubmit || card.supervisorHeld === true) return false;
    if (card.readOnlyBlocked === true) return false;
    if (isApprove && (card.requiresInput || card.requiresReview === true)) return false;
  }
  return true;
}

/**
 * Returns `true` ONLY when `matchingLiveLoaded` is non-empty AND every matching live-observed
 * card came from an authoritative live Hub response in this process (or affirmatively carries an
 * explicit boolean `requires_review` without being marked non-authoritative).
 */
export function establishesReviewState(matchingLiveLoaded: readonly QuickApprovalCardSnapshot[]): boolean {
  if (matchingLiveLoaded.length === 0) return false;
  for (let i = 0; i < matchingLiveLoaded.length; i++) {
    const card = matchingLiveLoaded[i];
    if (card.authoritativeLive === false) return false;
    if (card.authoritativeLive !== true && card.reviewStateEstablished !== true) return false;
  }
  return true;
}

function matchesGuardTarget<T>(card: QuickApprovalCardSnapshot, options: QuickApprovalGuardOptions<T>): boolean {
  if (card.id !== options.id) return false;
  if (options.group !== undefined && card.group !== undefined && card.group !== options.group) return false;
  if (options.manager !== undefined && options.manager !== '' && card.manager !== undefined && card.manager !== '' && card.manager !== options.manager) {
    return false;
  }
  if (options.machine !== undefined && options.machine !== '' && card.machine !== options.machine) return false;
  if (options.session !== undefined && options.session !== '' && card.session !== options.session) return false;
  return true;
}

/**
 * Revalidation gate before sending `POST /api/v1/interactions/{id}/resolve` from quick-action surfaces.
 * Quick Deny (`allow: false` / `approve: false`) bypasses revalidation and resolves directly.
 * Quick Allow/Approve revalidates against live `GET /api/v1/interactions` whenever the exact
 * occurrence is not already live-verified in `liveLoaded`, and FAILS CLOSED if the live
 * interaction is missing, foreign-owned, non-authoritative, or blocks quick approval.
 * Because the Go Hub serializes `requires_review` with `omitempty` (omitting `false`, emitting `true`),
 * an authoritative live row from `GET /api/v1/interactions` with `requires_review` omitted is valid `false`.
 */
export async function guardQuickApproval<T>(options: QuickApprovalGuardOptions<T>): Promise<T> {
  if (isQuickApprovePayload(options.body)) {
    if (options.payloadRequiresReview === true || options.payloadIsOutwardCard === true) {
      throw new Error(QUICK_APPROVAL_NEEDS_CONFIRMATION);
    }
    const loaded = options.liveLoaded || [];
    const matchingLoaded: QuickApprovalCardSnapshot[] = [];
    for (let i = 0; i < loaded.length; i++) {
      const card = loaded[i];
      if (!matchesGuardTarget(card, options)) continue;
      if (options.occurrence !== undefined && card.createdAt !== options.occurrence) continue;
      matchingLoaded.push(card);
    }
    if (matchingLoaded.length > 0 && !canQuickAnswerCard(options.id, options.occurrence, true, false, matchingLoaded)) {
      throw new Error(QUICK_APPROVAL_NEEDS_CONFIRMATION);
    }
    if (!establishesReviewState(matchingLoaded)) {
      const liveCards = await options.fetchLiveCards();
      const matchingLive: QuickApprovalCardSnapshot[] = [];
      for (let i = 0; i < liveCards.length; i++) {
        const card = liveCards[i];
        if (!matchesGuardTarget(card, options)) continue;
        matchingLive.push(card);
      }
      if (
        matchingLive.length === 0 ||
        !establishesReviewState(matchingLive) ||
        !canQuickAnswerCard(options.id, options.occurrence, true, false, matchingLive)
      ) {
        throw new Error(QUICK_APPROVAL_NEEDS_CONFIRMATION);
      }
    }
  }
  return await options.resolve(options.body);
}
