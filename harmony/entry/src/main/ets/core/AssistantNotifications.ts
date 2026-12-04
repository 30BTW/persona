/**
 * Pure TypeScript Unified Assistant Notifications Center & 120s Push Intercept Merge,
 * aligned with `apple/Shared/AssistantNotifications.swift`, `web/src/lib/notifications-timeline.ts`,
 * and `server/internal/assistantwire/notifications.go`.
 * Zero ArkUI dependencies so host `node --test` suites can import directly.
 */

import type {
  PushInterceptDestination,
  PushInterceptRecord
} from './PushIntercepts';
import { resolvePushInterceptDestination } from './PushIntercepts';
import { extractRecordingIdFromRelatedKey } from './SupervisionFleet';

export type HeldPushRecord = PushInterceptRecord;

export interface NotificationAck {
  readonly state: string;
  readonly at?: string;
}

export interface NotificationRecord {
  readonly id: string;
  readonly kind: string;
  readonly source?: string;
  readonly title: string;
  readonly body?: string;
  readonly at: string;
  readonly machine_id?: string;
  readonly session_id?: string;
  readonly conversation_title?: string;
  readonly todo_id?: string;
  readonly task_id?: string;
  readonly task_title?: string;
  readonly run_id?: string;
  readonly run_status?: string;
  readonly recording_id?: string;
  readonly related_key?: string;
  readonly space?: string;
  readonly held?: boolean;
  readonly held_reason?: string;
  readonly push_id?: string;
  readonly push_level?: string;
  readonly delivery_failed?: boolean;
  readonly delivery_outcome?: string;
  readonly delivery_reason?: string;
  readonly delivery_followup_sent?: boolean;
  readonly delivery_suppress_wake?: boolean;
  readonly fallback_channel?: string;
  readonly fallback_status?: string;
  readonly fallback_reason?: string;
  readonly ack: NotificationAck;
}

export type AssistantNotificationsFilter = 'unhandled' | 'handled' | 'all';

export type AssistantNotificationDestination =
  | { readonly kind: 'session'; readonly group: string; readonly machineId: string; readonly sessionId: string }
  | { readonly kind: 'todo'; readonly todoId: string }
  | { readonly kind: 'task_run'; readonly taskId: string; readonly runId?: string }
  | { readonly kind: 'url'; readonly url: string };

export interface NotificationDeliveryBadge {
  readonly tone: 'danger' | 'warning' | 'neutral';
  readonly labelKey: string;
  readonly detail: string;
}

export interface NotificationFallbackBadge {
  readonly tone: 'positive' | 'danger' | 'neutral';
  readonly channel: string;
  readonly labelKey: string;
  readonly detail: string;
}

export interface AssistantNotificationEntry {
  readonly id: string;
  readonly record?: NotificationRecord;
  readonly intercept?: HeldPushRecord;
  readonly timestampMs: number;
  readonly title: string;
  readonly summary: string;
  readonly extraLines: string[];
  readonly sourceLabel: string;
  readonly isHandled: boolean;
  readonly canAck: boolean;
  readonly isRoutine: boolean;
  readonly runStatus: string;
  readonly heldReasonKey: string;
  readonly deliveryBadge?: NotificationDeliveryBadge;
  readonly fallbackBadge?: NotificationFallbackBadge;
  readonly destination: AssistantNotificationDestination | null;
  readonly recordingId?: string;
}

export interface MergeNotificationsInput {
  readonly notifications: readonly NotificationRecord[];
  readonly intercepts: readonly HeldPushRecord[];
  readonly includeIntercepts: boolean;
  readonly nowMs?: number;
  readonly defaultMachineId?: string;
  readonly knownTodoIds?: readonly string[];
  readonly shownManager?: string;
  readonly defaultManager?: string;
  readonly sameDay?: (aMs: number, bMs: number) => boolean;
}

export const NOTIFICATION_DEDUP_WINDOW_MS = 120 * 1000;

export const HELD_REASON_KEYS: Readonly<Record<string, string>> = {
  'decision_gate_not_owner_action': 'notif_held_not_owner_action',
  'decision_gate_quote_unverified': 'notif_held_quote_unverified',
  'decision_gate_quote_used': 'notif_held_quote_used',
  'ln_p1_held': 'notif_held_briefing',
  'ln_p2_silent': 'notif_held_silent',
  'ln_dedup_12h': 'notif_held_dedup_12h',
  'attn_fragment_batch': 'notif_held_fragment_batch',
  'attn_immersive_held': 'notif_held_immersive',
  'attn_quiet_held': 'notif_held_quiet',
  'attn_deep_deferred': 'notif_held_deep_deferred'
};

function str(rec: Record<string, Object>, key: string): string | undefined {
  const v = rec[key];
  return typeof v === 'string' ? v : undefined;
}

function boolOpt(rec: Record<string, Object>, key: string): boolean | undefined {
  const v = rec[key];
  return typeof v === 'boolean' ? v : undefined;
}

function trimmed(value: string | undefined): string {
  return (value || '').trim();
}

function oneLine(value: string | undefined): string {
  return (value || '').trim().split(/\s+/).filter((part: string) => !!part).join(' ');
}

function defaultSameLocalDay(aMs: number, bMs: number): boolean {
  const da = new Date(aMs);
  const db = new Date(bMs);
  return da.getFullYear() === db.getFullYear() &&
    da.getMonth() === db.getMonth() &&
    da.getDate() === db.getDate();
}

function relatedTodoId(relatedKey: string | undefined): string {
  const clean = trimmed(relatedKey);
  if (!clean.startsWith('todo:')) return '';
  const rest = clean.slice('todo:'.length);
  const at = rest.indexOf('@');
  const colon = rest.indexOf(':');
  let cut = rest.length;
  if (at >= 0) cut = Math.min(cut, at);
  if (colon >= 0) cut = Math.min(cut, colon);
  return trimmed(rest.slice(0, cut));
}

export function assistantNotificationsPath(limit: number = 150): string {
  const safeLimit = Number.isInteger(limit) && limit > 0 ? Math.min(limit, 500) : 150;
  return '/api/v1/assistant/notifications?limit=' + String(safeLimit);
}

export function assistantNotificationAckPath(id: string): string {
  return '/api/v1/assistant/notifications/' + encodeURIComponent(id) + '/ack';
}

export function buildNotificationAckPayload(state: 'handled' | 'unhandled'): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['state'] = state;
  return payload;
}

export function heldReasonExplanationKey(held: boolean | undefined, reason?: string): string {
  if (held !== true) return '';
  const code = trimmed(reason);
  return HELD_REASON_KEYS[code] || 'notif_held_generic';
}

export function parseNotificationRecord(raw: Object | undefined | null): NotificationRecord | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const rec = raw as Record<string, Object>;
  const id = trimmed(str(rec, 'id'));
  if (!id) return null;

  const rawAck = rec['ack'];
  let ack: NotificationAck = { state: 'unhandled' };
  if (rawAck && typeof rawAck === 'object' && !Array.isArray(rawAck)) {
    const ackObj = rawAck as Record<string, Object>;
    const ackState = trimmed(str(ackObj, 'state')) || 'unhandled';
    const ackAt = trimmed(str(ackObj, 'at'));
    ack = ackAt ? { state: ackState, at: ackAt } : { state: ackState };
  }

  return {
    id,
    kind: trimmed(str(rec, 'kind')) || 'notify_user',
    source: str(rec, 'source'),
    title: str(rec, 'title') ?? '',
    body: str(rec, 'body'),
    at: str(rec, 'at') ?? '',
    machine_id: str(rec, 'machine_id'),
    session_id: str(rec, 'session_id'),
    conversation_title: str(rec, 'conversation_title'),
    todo_id: str(rec, 'todo_id'),
    task_id: str(rec, 'task_id'),
    task_title: str(rec, 'task_title'),
    run_id: str(rec, 'run_id'),
    run_status: str(rec, 'run_status'),
    recording_id: str(rec, 'recording_id'),
    related_key: str(rec, 'related_key'),
    space: str(rec, 'space'),
    held: boolOpt(rec, 'held'),
    held_reason: str(rec, 'held_reason'),
    push_id: str(rec, 'push_id'),
    push_level: str(rec, 'push_level'),
    delivery_failed: boolOpt(rec, 'delivery_failed'),
    delivery_outcome: str(rec, 'delivery_outcome'),
    delivery_reason: str(rec, 'delivery_reason'),
    delivery_followup_sent: boolOpt(rec, 'delivery_followup_sent'),
    delivery_suppress_wake: boolOpt(rec, 'delivery_suppress_wake'),
    fallback_channel: str(rec, 'fallback_channel'),
    fallback_status: str(rec, 'fallback_status'),
    fallback_reason: str(rec, 'fallback_reason'),
    ack
  };
}

export function parseAssistantNotificationsResponse(raw: Record<string, Object>): NotificationRecord[] {
  const rows = Array.isArray(raw['notifications']) ? (raw['notifications'] as Object[]) : [];
  const out: NotificationRecord[] = [];
  for (const item of rows) {
    const parsed = parseNotificationRecord(item);
    if (parsed) out.push(parsed);
  }
  return out;
}

export function parseNotificationAckResponse(raw: Record<string, Object>): NotificationRecord | null {
  return parseNotificationRecord(raw['notification']);
}

export function resolveDeliveryBadge(record: NotificationRecord): NotificationDeliveryBadge | undefined {
  const outcome = trimmed(record.delivery_outcome).toLowerCase();
  const detail = trimmed(record.delivery_reason);
  if (record.delivery_failed !== true && (!outcome || outcome === 'accepted')) {
    return undefined;
  }
  if (outcome === 'refused') {
    return { tone: 'danger', labelKey: 'notif_delivery_refused', detail };
  }
  if (outcome === 'unknown') {
    return { tone: 'warning', labelKey: 'notif_delivery_unknown', detail };
  }
  if (outcome === 'pending') {
    return { tone: 'neutral', labelKey: 'notif_delivery_pending', detail };
  }
  return { tone: 'danger', labelKey: 'notif_delivery_failed', detail };
}

export function resolveFallbackBadge(record: NotificationRecord): NotificationFallbackBadge | undefined {
  const channel = trimmed(record.fallback_channel);
  const status = trimmed(record.fallback_status).toLowerCase();
  const detail = trimmed(record.fallback_reason);
  if (!channel && !status) return undefined;
  if (status === 'sent') {
    return { tone: 'positive', channel, labelKey: 'notif_fallback_sent', detail };
  }
  if (status === 'failed') {
    return { tone: 'danger', channel, labelKey: 'notif_fallback_failed', detail };
  }
  if (status === 'not_configured') {
    return { tone: 'neutral', channel, labelKey: 'notif_fallback_not_configured', detail };
  }
  return channel ? { tone: 'neutral', channel, labelKey: 'notif_fallback_generic', detail } : undefined;
}

export function resolveNotificationDestination(
  record: NotificationRecord,
  defaultMachineId: string = ''
): AssistantNotificationDestination | null {
  const sessionId = trimmed(record.session_id);
  const machineId = trimmed(record.machine_id) || trimmed(defaultMachineId);
  if (sessionId && machineId) {
    return { kind: 'session', group: '', machineId, sessionId };
  }
  const todoId = trimmed(record.todo_id);
  if (todoId) {
    return { kind: 'todo', todoId };
  }
  const taskId = trimmed(record.task_id);
  const runId = trimmed(record.run_id);
  if (taskId || runId) {
    return { kind: 'task_run', taskId, runId: runId || undefined };
  }
  return null;
}

function normalizeInterceptRecord(rec: HeldPushRecord): HeldPushRecord {
  const recObj = rec as Object as Record<string, Object>;
  return {
    at: rec.at || '',
    level: rec.level || '',
    reason: rec.reason || '',
    summary: rec.summary || '',
    title: rec.title || str(recObj, 'title') || '',
    body: rec.body || '',
    manager: rec.manager || '',
    machine_id: rec.machine_id || '',
    session_id: rec.session_id || '',
    todo_id: rec.todo_id || '',
    related_key: rec.related_key || '',
    url: rec.url || '',
    group: rec.group || '',
    also: Array.isArray(rec.also) ? rec.also : []
  };
}

function toNotificationDestination(target: PushInterceptDestination | null): AssistantNotificationDestination | null {
  if (!target) return null;
  if (target.kind === 'todo' && target.todoId) {
    return { kind: 'todo', todoId: target.todoId };
  }
  if (target.kind === 'session' && target.machineId && target.sessionId) {
    return { kind: 'session', group: target.group || '', machineId: target.machineId, sessionId: target.sessionId };
  }
  if (target.kind === 'url' && target.url) {
    return { kind: 'url', url: target.url };
  }
  return null;
}

interface HeldNotifRef {
  readonly record: NotificationRecord;
  readonly timestampMs: number;
  readonly reason: string;
  readonly title: string;
  readonly body: string;
}

function isInterceptCovered(
  title: string,
  body: string,
  intercept: HeldPushRecord,
  timestampMs: number,
  reason: string,
  heldNotifs: readonly HeldNotifRef[]
): boolean {
  const recSession = trimmed(intercept.session_id);
  const recMachine = trimmed(intercept.machine_id);
  const recTodo = trimmed(intercept.todo_id) || relatedTodoId(intercept.related_key);

  for (const notif of heldNotifs) {
    if (Math.abs(notif.timestampMs - timestampMs) > NOTIFICATION_DEDUP_WINDOW_MS) continue;
    if (notif.reason && notif.reason !== reason) continue;

    const notifSession = trimmed(notif.record.session_id);
    const notifMachine = trimmed(notif.record.machine_id);
    const notifTodo = trimmed(notif.record.todo_id);

    if (recSession && notifSession) {
      if (recSession !== notifSession) continue;
      if (recMachine && notifMachine && recMachine !== notifMachine) continue;
    }
    if (recTodo && notifTodo && recTodo !== notifTodo) continue;

    const sameSession = !!recSession && recSession === notifSession &&
      (!recMachine || !notifMachine || recMachine === notifMachine);
    const sameTodo = !!recTodo && recTodo === notifTodo;
    const sameTarget = sameSession || sameTodo;

    if (title && notif.title && title === notif.title) {
      return true;
    }
    if (sameTarget && body && notif.body) {
      if (body === notif.body) return true;
      if (body.endsWith('…') && notif.body.startsWith(body.slice(0, -1))) return true;
    }
  }
  return false;
}

export function notificationsEntriesFromRecords(
  records: readonly NotificationRecord[],
  defaultMachineId: string = ''
): AssistantNotificationEntry[] {
  const seen = new Set<string>();
  const out: AssistantNotificationEntry[] = [];
  for (const rec of records) {
    const id = trimmed(rec.id);
    if (!id || seen.has(id)) continue;
    seen.add(id);
    const parsedMs = Date.parse(rec.at);
    const timestampMs = Number.isFinite(parsedMs) ? parsedMs : Number.NEGATIVE_INFINITY;
    const title = trimmed(rec.title) || trimmed(rec.task_title) || trimmed(rec.conversation_title) || '';
    const summary = trimmed(rec.body);
    const sourceLabel = trimmed(rec.conversation_title) || trimmed(rec.task_title) || trimmed(rec.space);
    out.push({
      id,
      record: rec,
      timestampMs,
      title,
      summary,
      extraLines: [],
      sourceLabel,
      isHandled: rec.ack?.state === 'handled',
      canAck: true,
      isRoutine: rec.kind === 'routine_push',
      runStatus: trimmed(rec.run_status),
      heldReasonKey: heldReasonExplanationKey(rec.held, rec.held_reason),
      deliveryBadge: resolveDeliveryBadge(rec),
      fallbackBadge: resolveFallbackBadge(rec),
      destination: resolveNotificationDestination(rec, defaultMachineId),
      recordingId: trimmed(rec.recording_id).toLowerCase() || extractRecordingIdFromRelatedKey(rec.related_key) || undefined
    });
  }
  return sortNotificationEntries(out);
}

export function sortNotificationEntries(entries: readonly AssistantNotificationEntry[]): AssistantNotificationEntry[] {
  return entries.slice().sort((a: AssistantNotificationEntry, b: AssistantNotificationEntry) => {
    if (a.timestampMs !== b.timestampMs) return b.timestampMs - a.timestampMs;
    if (a.id === b.id) return 0;
    return a.id > b.id ? -1 : 1;
  });
}

/**
 * Merges `/api/v1/assistant/notifications` with today's `/api/v1/push/intercepts` when Low-Distraction Mode
 * is enabled, omitting intercepts covered within 120 seconds by a held assistant notification.
 */
export function mergeNotificationsAndIntercepts(input: MergeNotificationsInput): AssistantNotificationEntry[] {
  const defaultMachine = trimmed(input.defaultMachineId);
  const out = notificationsEntriesFromRecords(input.notifications, defaultMachine);
  if (!input.includeIntercepts || input.intercepts.length === 0) {
    return out;
  }

  const nowMs = input.nowMs ?? Date.now();
  const sameDay = input.sameDay || defaultSameLocalDay;
  const knownTodoIds = input.knownTodoIds || [];
  const heldNotifs: HeldNotifRef[] = [];
  for (const rec of input.notifications) {
    if (rec.held !== true) continue;
    const ms = Date.parse(rec.at);
    if (!Number.isFinite(ms)) continue;
    heldNotifs.push({
      record: rec,
      timestampMs: ms,
      reason: trimmed(rec.held_reason).toLowerCase(),
      title: oneLine(rec.title),
      body: oneLine(rec.body)
    });
  }

  const shownMgr = trimmed(input.shownManager);
  const defaultMgr = trimmed(input.defaultManager);
  const targetMgr = shownMgr || defaultMgr;
  const occurrences = new Map<string, number>();

  for (const rawRec of input.intercepts) {
    const rec = normalizeInterceptRecord(rawRec);
    const reason = trimmed(rec.reason).toLowerCase();
    if (!reason) continue;
    if (rec.level && rec.level !== 'P0' && rec.level !== 'P1' && rec.level !== 'P2') continue;
    const ms = Date.parse(rec.at);
    if (!Number.isFinite(ms) || !sameDay(ms, nowMs)) continue;

    const recMgr = trimmed(rec.manager);
    if (recMgr && targetMgr && recMgr !== targetMgr) continue;

    const primary = [oneLine(rec.title), oneLine(rec.summary)].find((item: string) => item.length > 0) || '';
    const bodyText = oneLine(rec.body);
    const alsoTitles = (rec.also || []).map((item: string) => oneLine(item)).filter((item: string) => item.length > 0);

    const primaryCovered = isInterceptCovered(primary, bodyText, rec, ms, reason, heldNotifs);
    const remainingAlso = alsoTitles.filter((extra: string) =>
      !isInterceptCovered(extra, '', rec, ms, reason, heldNotifs)
    );

    if (primaryCovered && remainingAlso.length === 0) {
      continue;
    }

    let displayTitle = '';
    let displaySummary = '';
    let extraLines: string[] = [];
    if (primaryCovered) {
      displayTitle = remainingAlso[0] || '';
      displaySummary = '';
      extraLines = remainingAlso.slice(1);
    } else if (primary) {
      displayTitle = primary;
      displaySummary = bodyText && bodyText !== primary ? bodyText : '';
      extraLines = remainingAlso;
    } else {
      displayTitle = bodyText;
      displaySummary = '';
      extraLines = remainingAlso;
    }

    const base = [rec.at, rec.level, rec.reason, rec.related_key || '', rec.manager || ''].join('\u001e');
    const count = occurrences.get(base) ?? 0;
    occurrences.set(base, count + 1);
    const rowId = count === 0 ? 'intercept:' + base : 'intercept:' + base + '#' + String(count);

    out.push({
      id: rowId,
      intercept: rec,
      timestampMs: ms,
      title: displayTitle,
      summary: displaySummary,
      extraLines,
      sourceLabel: '',
      isHandled: false,
      canAck: false,
      isRoutine: false,
      runStatus: '',
      heldReasonKey: heldReasonExplanationKey(true, rec.reason),
      destination: toNotificationDestination(resolvePushInterceptDestination(rec, knownTodoIds)),
      recordingId: extractRecordingIdFromRelatedKey(rec.related_key) || undefined
    });
  }

  return sortNotificationEntries(out);
}

export function filterNotifications(
  entries: readonly AssistantNotificationEntry[],
  filter: AssistantNotificationsFilter
): AssistantNotificationEntry[] {
  if (filter === 'unhandled') return entries.filter((item: AssistantNotificationEntry) => !item.isHandled);
  if (filter === 'handled') return entries.filter((item: AssistantNotificationEntry) => item.isHandled);
  return entries.slice();
}

export function countUnhandledNotifications(entries: readonly AssistantNotificationEntry[]): number {
  let count = 0;
  for (const entry of entries) {
    if (!entry.isHandled) count++;
  }
  return count;
}

export function assistantNotificationConcernsManager(
  eventManager: string | undefined,
  shownManager: string | undefined,
  defaultManager: string | undefined
): boolean {
  const shown = trimmed(shownManager) || trimmed(defaultManager);
  const target = trimmed(eventManager) || trimmed(defaultManager);
  return shown === target;
}

export function formatNotificationRelativeTime(timestampMs: number, nowMs: number = Date.now()): string {
  if (!Number.isFinite(timestampMs)) return '';
  const d = new Date(timestampMs);
  const now = new Date(nowMs);
  if (
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate()
  ) {
    return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
  }
  return (
    String(d.getMonth() + 1).padStart(2, '0') +
    '-' +
    String(d.getDate()).padStart(2, '0') +
    ' ' +
    String(d.getHours()).padStart(2, '0') +
    ':' +
    String(d.getMinutes()).padStart(2, '0')
  );
}
