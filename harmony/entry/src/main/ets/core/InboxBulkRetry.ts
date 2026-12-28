/**
 * Pure domain logic for Inbox Bulk Retry Failed (`POST /api/v1/inbox/bulk` with `action: "retry"`).
 *
 * Aligns with `server/internal/assistant/inbox/bulkretry/retry.go` and `apple/Persona/App/InboxBulk.swift`:
 * - Eligibility checks match server `bulkretry.eligible` and iOS `InboxBulk.isRetryable`.
 * - Targets come from eligible selected items when a selection exists, else eligible visible items.
 * - Items are grouped strictly by manager (`X-Persona-Manager`) and chunked into `<= 1000`-ID batches.
 * - Confirmation is required when retrying 10 or more items (`INBOX_BULK_RETRY_CONFIRM_THRESHOLD = 10`).
 *
 * Zero ArkUI or `@kit.*` imports so host `node --test` suites can import directly.
 */

import type { InboxBulkReply } from './InboxActions';

export const INBOX_BULK_RETRY_CONFIRM_THRESHOLD: number = 10;
export const INBOX_BULK_RETRY_BATCH_SIZE: number = 1000;

export interface InboxRetryRowLike {
  readonly key: string;
  readonly id: string;
  readonly manager: string;
  readonly data: Record<string, Object>;
}

export interface InboxRetryBatch {
  readonly manager: string;
  readonly ids: string[];
}

export interface InboxRetrySummary {
  readonly queued: number;
  readonly unchanged: number;
  readonly skipped: number;
  readonly failed: number;
  readonly totalRequested: number;
  readonly failure: string;
  readonly allFailed: boolean;
}

export interface InboxRetryToast {
  readonly message: string;
  readonly isError: boolean;
}

function asObj(raw: Object | undefined | null): Record<string, Object> {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {};
  return raw as Record<string, Object>;
}

function asStr(obj: Record<string, Object>, key: string): string {
  const value = obj[key];
  return typeof value === 'string' ? value : '';
}

function asBool(obj: Record<string, Object>, key: string): boolean {
  return obj[key] === true;
}

/**
 * Whether an inbox item has a retryable handling failure.
 * Mirrors Go `bulkretry.eligible` and Apple `InboxBulk.isRetryable`.
 */
export function isInboxItemRetryable(data: Record<string, Object> | undefined | null): boolean {
  const obj = asObj(data);
  if (asStr(obj, 'done_at').trim() || asBool(obj, 'done_at') || asBool(obj, 'done')) return false;
  if (Object.keys(asObj(obj['suggestion'])).length > 0) return false;
  if (asBool(obj, 'externally_routed')) return false;

  const handling = asObj(obj['handling']);
  const handlingState = asStr(handling, 'state').trim();
  const agent = asObj(obj['agent']);
  const agentState = asStr(agent, 'state').trim();
  const agentWake = asBool(agent, 'wake');

  const working =
    handlingState === 'looking' ||
    handlingState === 'agent' ||
    agentWake ||
    agentState === 'running' ||
    agentState === 'queued';
  if (working) return false;

  if (Object.keys(handling).length > 0) {
    return handlingState === 'failed';
  }
  return asStr(obj, 'now').trim() === 'failed' || agentState === 'failed';
}

/**
 * Selects deduplicated retryable targets from the active scope:
 * - When `hasSelection` is true, evaluates ONLY `selected`.
 * - Otherwise evaluates `visible`.
 */
export function selectInboxRetryTargets<T extends InboxRetryRowLike>(
  visible: readonly T[],
  selected: readonly T[],
  hasSelection: boolean
): T[] {
  const source: readonly T[] = hasSelection ? selected : visible;
  const seen = new Set<string>();
  const out: T[] = [];
  for (let i = 0; i < source.length; i++) {
    const row = source[i];
    const id = (row.id || '').trim();
    if (!id || !isInboxItemRetryable(row.data)) continue;
    const dedupeKey = row.key || JSON.stringify([(row.manager || '').trim(), id]);
    if (seen.has(dedupeKey)) continue;
    seen.add(dedupeKey);
    out.push(row);
  }
  return out;
}

export function needsInboxRetryConfirm(count: number): boolean {
  return count >= INBOX_BULK_RETRY_CONFIRM_THRESHOLD;
}

/**
 * Groups retryable rows strictly by manager and chunks each manager's IDs into
 * sequential batches of at most `batchSize` (default `1000`, matching server limit).
 * Items from different managers are never mixed into the same batch.
 */
export function buildInboxRetryBatches(
  targets: readonly InboxRetryRowLike[],
  defaultManager: string = '',
  batchSize: number = INBOX_BULK_RETRY_BATCH_SIZE
): InboxRetryBatch[] {
  const limit = batchSize >= 1 ? Math.trunc(batchSize) : INBOX_BULK_RETRY_BATCH_SIZE;
  const fallbackManager = (defaultManager || '').trim();
  const managerOrder: string[] = [];
  const byManager = new Map<string, string[]>();
  const seenByManager = new Map<string, Set<string>>();

  for (let i = 0; i < targets.length; i++) {
    const row = targets[i];
    const id = (row.id || '').trim();
    if (!id) continue;
    const manager = (row.manager || fallbackManager).trim();
    let list = byManager.get(manager);
    let seen = seenByManager.get(manager);
    if (!list || !seen) {
      list = [];
      seen = new Set<string>();
      byManager.set(manager, list);
      seenByManager.set(manager, seen);
      managerOrder.push(manager);
    }
    if (seen.has(id)) continue;
    seen.add(id);
    list.push(id);
  }

  const out: InboxRetryBatch[] = [];
  for (let m = 0; m < managerOrder.length; m++) {
    const manager = managerOrder[m];
    const ids = byManager.get(manager) || [];
    for (let i = 0; i < ids.length; i += limit) {
      out.push({ manager, ids: ids.slice(i, i + limit) });
    }
  }
  return out;
}

/**
 * Builds the `X-Persona-Manager` override header for a retry batch so transport
 * default headers never override the target manager.
 */
export function inboxRetryRequestManagerHeaders(
  targetManager: string,
  defaultOwner: string = ''
): Record<string, string> {
  const clean = (targetManager || '').trim();
  const cleanDefault = (defaultOwner || '').trim();
  const headers: Record<string, string> = {};
  if (!clean || (cleanDefault && clean === cleanDefault)) {
    headers['X-Persona-Manager'] = '';
    return headers;
  }
  headers['X-Persona-Manager'] = clean;
  return headers;
}

/**
 * Aggregates per-manager batch responses and any request-level failures into a single summary.
 */
export function summarizeInboxBulkRetry(
  batches: readonly InboxRetryBatch[],
  replies: readonly InboxBulkReply[],
  lostIds: readonly string[],
  firstError: string = ''
): InboxRetrySummary {
  let queued = 0;
  let unchanged = 0;
  let skipped = 0;
  let failed = lostIds.length;
  for (let i = 0; i < replies.length; i++) {
    const reply = replies[i];
    queued += reply.changed.length > 0 ? reply.changed.length : reply.ids.length;
    unchanged += reply.unchanged.length;
    skipped += reply.skipped.length;
    failed += reply.failed.length;
  }
  let totalRequested = 0;
  for (let i = 0; i < batches.length; i++) {
    totalRequested += batches[i].ids.length;
  }
  const cleanError = (firstError || '').trim();
  const allFailed = replies.length === 0 && totalRequested > 0;
  return {
    queued,
    unchanged,
    skipped,
    failed,
    totalRequested,
    failure: cleanError,
    allFailed
  };
}

/**
 * Formats the localized outcome toast for a bulk retry run (never offers Undo).
 */
export function formatInboxRetryToast(
  summary: InboxRetrySummary,
  tr: (key: string) => string,
  trError: (code: string) => string
): InboxRetryToast {
  if (summary.allFailed) {
    const reason = trError(summary.failure || 'failed');
    return {
      message: tr('inbox_retry_failed_error')
        .replace('{count}', String(summary.totalRequested))
        .replace('{reason}', reason),
      isError: true
    };
  }
  const base = tr('inbox_retry_failed_summary')
    .replace('{queued}', String(summary.queued))
    .replace('{unchanged}', String(summary.unchanged))
    .replace('{skipped}', String(summary.skipped))
    .replace('{failed}', String(summary.failed));
  if (summary.failure) {
    return {
      message: tr('inbox_retry_failed_partial')
        .replace('{summary}', base)
        .replace('{reason}', trError(summary.failure)),
      isError: true
    };
  }
  return {
    message: base,
    isError: summary.failed > 0
  };
}
