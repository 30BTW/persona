/**
 * Pure TypeScript state, routing, filtering, and notice presentation helpers for folding
 * Assistant Notifications into the Inbox `History` tab (`#23116`, aligned with `#23035` and `#23097`).
 * Zero ArkUI dependencies so host `node --test` suites can import directly.
 */

import type {
  AssistantNotificationEntry,
  AssistantNotificationsFilter
} from './AssistantNotifications.ts';

export type InboxWorkspaceTab = 'inbox' | 'history';

export type HistoryStatusFilter = AssistantNotificationsFilter;

export const DEFAULT_HISTORY_FILTER: HistoryStatusFilter = 'all';

export const HISTORY_FILTER_OPTIONS: readonly HistoryStatusFilter[] = ['all', 'unhandled', 'handled'];

export interface InboxHistoryRequest {
  readonly tab: InboxWorkspaceTab;
  readonly focus?: string;
  readonly token: number;
}

export interface InboxHistoryRouteTarget {
  readonly tab: InboxWorkspaceTab;
  readonly focus?: string;
}

export type InboxNoticeTone = 'neutral' | 'danger';

export interface InboxTodoForwardPresentation {
  readonly status: string;
  readonly labelKey: string;
  readonly reasonKey: string;
  readonly rawReason: string;
  readonly tone: InboxNoticeTone;
}

const TODO_FORWARD_STATUS_KEYS: Readonly<Record<string, string>> = {
  'forwarded': 'inbox_forward_forwarded',
  'queued': 'inbox_forward_queued',
  'resumed': 'inbox_forward_resumed',
  'fallback': 'inbox_forward_fallback',
  'failed': 'inbox_forward_failed'
};

const TODO_FORWARD_REASON_KEYS: Readonly<Record<string, string>> = {
  'parked': 'inbox_forward_reason_parked',
  'no bound agent on to-do': 'inbox_forward_reason_unlinked',
  'no_live_agent': 'inbox_forward_reason_unavailable',
  'no usable bound agent': 'inbox_forward_reason_unavailable',
  'stopped': 'inbox_forward_reason_stopped',
  'the bound Agent is stopped': 'inbox_forward_reason_stopped',
  'offline': 'inbox_forward_reason_offline'
};

function trimmed(value: string | undefined | null): string {
  return (value || '').trim();
}

function decodeSegment(raw: string): string {
  try {
    return decodeURIComponent(raw.replace(/\+/g, '%20')).trim();
  } catch (_) {
    return raw.trim();
  }
}

function parseQueryMap(search: string): Map<string, string> {
  const out = new Map<string, string>();
  const clean = search.startsWith('?') ? search.slice(1) : search;
  if (!clean) return out;
  for (const pair of clean.split('&')) {
    if (!pair) continue;
    const eq = pair.indexOf('=');
    const key = decodeSegment(eq >= 0 ? pair.slice(0, eq) : pair);
    const val = decodeSegment(eq >= 0 ? pair.slice(eq + 1) : '');
    if (key && !out.has(key)) out.set(key, val);
  }
  return out;
}

export function defaultInboxTab(): InboxWorkspaceTab {
  return 'inbox';
}

export function resolveInboxTabOnNavigation(request?: InboxHistoryRequest | null): InboxWorkspaceTab {
  return request && request.tab === 'history' ? 'history' : 'inbox';
}

export function shouldShowInboxSearchAndActions(tab: InboxWorkspaceTab): boolean {
  return tab === 'inbox';
}

export function resolveInboxHistoryXiaoYiDestination(
  dest: string,
  focus?: string
): InboxHistoryRouteTarget | null {
  const cleanDest = trimmed(dest).toLowerCase();
  const cleanFocus = trimmed(focus);
  if (cleanDest === 'notifications' || cleanDest === 'inbox_history' || cleanDest === 'inbox-history') {
    return cleanFocus ? { tab: 'history', focus: cleanFocus } : { tab: 'history' };
  }
  if (cleanDest === 'inbox') {
    return { tab: 'inbox' };
  }
  return null;
}

/**
 * Parses `/notifications`, `/notifications/<id>`, `/inbox?view=history&focus=<id>`,
 * `/inbox`, and `persona://open?...` variants targeting Inbox or Inbox › History.
 */
export function parseInboxHistoryRoute(raw: string): InboxHistoryRouteTarget | null {
  const value = trimmed(raw);
  if (!value || /[\u0000-\u001f\u007f]/.test(value)) return null;

  const hashIdx = value.indexOf('#');
  const withoutHash = hashIdx >= 0 ? value.slice(0, hashIdx) : value;
  const queryIdx = withoutHash.indexOf('?');
  const pathPart = queryIdx >= 0 ? withoutHash.slice(0, queryIdx) : withoutHash;
  const searchPart = queryIdx >= 0 ? withoutHash.slice(queryIdx + 1) : '';
  const query = parseQueryMap(searchPart);

  if (/^persona:\/\//i.test(pathPart)) {
    const rest = pathPart.slice('persona://'.length);
    const slashIdx = rest.indexOf('/');
    const host = (slashIdx >= 0 ? rest.slice(0, slashIdx) : rest).toLowerCase();
    if (host !== 'open') return null;
    const subSegments = (slashIdx >= 0 ? rest.slice(slashIdx + 1) : '')
      .split('/')
      .filter((part: string) => part.length > 0);
    const focusParam = trimmed(query.get('focus'));
    const destParam = trimmed(query.get('dest')).toLowerCase();
    const viewParam = trimmed(query.get('view')).toLowerCase();

    if (subSegments[0]?.toLowerCase() === 'notifications' && subSegments.length <= 2) {
      const pathFocus = subSegments[1] ? decodeSegment(subSegments[1]) : '';
      const focus = focusParam || pathFocus;
      return focus ? { tab: 'history', focus } : { tab: 'history' };
    }
    if (destParam === 'inbox' && viewParam === 'history') {
      return focusParam ? { tab: 'history', focus: focusParam } : { tab: 'history' };
    }
    if (destParam) {
      return resolveInboxHistoryXiaoYiDestination(destParam, focusParam);
    }
    if (subSegments[0]?.toLowerCase() === 'inbox' && subSegments.length === 1) {
      return viewParam === 'history'
        ? (focusParam ? { tab: 'history', focus: focusParam } : { tab: 'history' })
        : { tab: 'inbox' };
    }
    return null;
  }

  let pathname = pathPart;
  if (/^https?:\/\//i.test(pathPart)) {
    const schemeEnd = pathPart.indexOf('://') + 3;
    const nextSlash = pathPart.indexOf('/', schemeEnd);
    pathname = nextSlash >= 0 ? pathPart.slice(nextSlash) : '/';
  } else if (!pathPart.startsWith('/')) {
    return null;
  }

  const segments = pathname.split('/').filter((part: string) => part.length > 0);
  if (segments.length === 0) return null;

  const root = segments[0].toLowerCase();
  if (root === 'notifications' && segments.length <= 2) {
    const focus = trimmed(query.get('focus')) || (segments[1] ? decodeSegment(segments[1]) : '');
    return focus ? { tab: 'history', focus } : { tab: 'history' };
  }
  if (root === 'inbox' && segments.length === 1) {
    const view = trimmed(query.get('view')).toLowerCase();
    if (view === 'history') {
      const focus = trimmed(query.get('focus'));
      return focus ? { tab: 'history', focus } : { tab: 'history' };
    }
    return { tab: 'inbox' };
  }
  return null;
}

/**
 * Unresolved Needs-You cards and waiting decisions live in Needs-You / Inbox, never in History.
 */
export function isWaitingNeedsYouHistoryEntry(
  entry: AssistantNotificationEntry,
  waitingIds: ReadonlySet<string>
): boolean {
  const rec = entry.record;
  const kind = trimmed(rec?.kind).toLowerCase();
  if (!entry.isHandled && (kind === 'needs_user' || kind === 'interaction')) {
    return true;
  }
  if (waitingIds.size === 0) return false;
  if (waitingIds.has(entry.id)) return true;
  if (rec) {
    if (waitingIds.has(rec.id)) return true;
    if ((kind === 'needs_user' || kind === 'interaction') && rec.todo_id && waitingIds.has(rec.todo_id)) {
      return true;
    }
  }
  return false;
}

export function excludeWaitingNeedsYouEntries(
  entries: readonly AssistantNotificationEntry[],
  waitingIds?: ReadonlySet<string>
): AssistantNotificationEntry[] {
  const waiting = waitingIds || new Set<string>();
  return entries.filter((entry: AssistantNotificationEntry) => !isWaitingNeedsYouHistoryEntry(entry, waiting));
}

/**
 * Filters History rows for `All | Unhandled | Handled`:
 * - Unresolved Needs-You cards are excluded from all views so nothing appears twice.
 * - Held pushes (`intercept` / `!canAck`) appear ONLY under `'all'`, never `'unhandled'` or `'handled'`.
 */
export function filterHistoryEntries(
  entries: readonly AssistantNotificationEntry[],
  filter: HistoryStatusFilter,
  waitingIds?: ReadonlySet<string>
): AssistantNotificationEntry[] {
  const visible = excludeWaitingNeedsYouEntries(entries, waitingIds);
  if (filter === 'unhandled') {
    return visible.filter((entry: AssistantNotificationEntry) => !entry.isHandled && !entry.intercept && entry.canAck);
  }
  if (filter === 'handled') {
    return visible.filter((entry: AssistantNotificationEntry) => entry.isHandled);
  }
  return visible;
}

export function resolveFocusedHistoryEntryId(
  entries: readonly AssistantNotificationEntry[],
  focus: string | undefined | null
): string {
  const target = trimmed(focus);
  if (!target) return '';
  const match = entries.find((entry: AssistantNotificationEntry) =>
    entry.id === target || entry.record?.id === target
  );
  return match ? match.id : '';
}

/**
 * Normal fallback, parked, scheduled, and Inbox relay notices use neutral chrome;
 * only explicit failed deliveries use danger styling (#23097).
 */
export function classifyInboxNoticeTone(status: string): InboxNoticeTone {
  const normalized = trimmed(status).toLowerCase();
  if (normalized === 'failed' || normalized === 'refused' || normalized === 'delivery_failed') {
    return 'danger';
  }
  return 'neutral';
}

export function resolveTodoForwardPresentation(
  rawForward: Object | undefined | null
): InboxTodoForwardPresentation | null {
  if (!rawForward || typeof rawForward !== 'object' || Array.isArray(rawForward)) {
    return null;
  }
  const rec = rawForward as Record<string, Object>;
  const rawStatus = typeof rec['status'] === 'string' ? trimmed(rec['status'] as string).toLowerCase() : '';
  if (!rawStatus) return null;
  const labelKey = TODO_FORWARD_STATUS_KEYS[rawStatus];
  if (!labelKey) return null;

  const rawReason = typeof rec['reason'] === 'string' ? trimmed(rec['reason'] as string) : '';
  const reasonKey = rawReason ? (TODO_FORWARD_REASON_KEYS[rawReason] || '') : '';
  return {
    status: rawStatus,
    labelKey,
    reasonKey,
    rawReason,
    tone: classifyInboxNoticeTone(rawStatus)
  };
}
