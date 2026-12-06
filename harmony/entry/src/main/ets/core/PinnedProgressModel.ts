/**
 * Pure TypeScript models and parsers for Main Chat Pinned Progress Card & Task Carryover
 * (`45e9dc604a`, `ddfb55aa9e`, `f0d27a8683` — matching `PinnedCard.swift`, `view.schema.json`, `Handoff.tsx`).
 */

export interface PinnedViewCount {
  readonly label: string;
  readonly count: number;
  readonly color: string;
}

export interface PinnedProgressView {
  readonly id: string;
  readonly conversation: string;
  readonly version: number;
  readonly title: string;
  readonly status: string;
  readonly pin: string;
  readonly needsLook: boolean;
  readonly counts: readonly PinnedViewCount[];
  readonly sections: readonly Record<string, Object>[];
  readonly view: Record<string, Object>;
}

export interface CarryoverTaskSummary {
  readonly itemId: string;
  readonly todoId: string;
  readonly title: string;
  readonly status: 'needs_you' | 'working' | 'done' | 'starting' | 'failed';
  readonly wake: string;
  readonly reason: string;
  readonly machineId: string;
  readonly sessionId: string;
  readonly agentTitle: string;
}

function asRec(raw: Object | undefined | null): Record<string, Object> {
  return raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, Object>) : {};
}

function asStr(raw: Record<string, Object>, key: string, fallback: string = ''): string {
  const v = raw[key];
  return typeof v === 'string' ? v.trim() : fallback;
}

function asInt(raw: Record<string, Object>, key: string, fallback: number = 0): number {
  const v = raw[key];
  return typeof v === 'number' && Number.isSafeInteger(v) ? v : fallback;
}

/** Parses up to 4 non-zero `View.counts` summaries matching `PinnedCard.swift` and `progress/card.go`. */
export function parsePinnedViewCounts(rawCounts: Object | undefined): PinnedViewCount[] {
  if (!Array.isArray(rawCounts)) return [];
  const out: PinnedViewCount[] = [];
  for (let i = 0; i < rawCounts.length && out.length < 4; i++) {
    const rec = asRec(rawCounts[i] as Object);
    const label = asStr(rec, 'label');
    const count = rec['count'];
    const color = asStr(rec, 'color', 'muted').toLowerCase();
    if (!label || typeof count !== 'number' || !Number.isFinite(count) || Math.trunc(count) <= 0) continue;
    out.push({
      label,
      count: Math.trunc(count),
      color
    });
  }
  return out;
}

const TASK_SECTION_ORDER: Record<string, number> = {
  needs_you: 0,
  your_call: 0,
  decisions: 0,
  no_reply: 1,
  waiting: 1,
  unsure: 1,
  in_progress: 2,
  working: 2,
  running: 2,
  to_sort: 3,
  confirm: 3,
  done: 5,
  completed: 5
};

interface RankedSectionEntry {
  rec: Record<string, Object>;
  rank: number;
  idx: number;
}

function inferSectionBucket(section: Record<string, Object>, index: number = -1): number {
  const explicitKey = asStr(section, 'key').toLowerCase();
  if (index === 0 && explicitKey === 'status') return -1;
  const candidates = [
    asStr(section, 'id').toLowerCase(),
    explicitKey,
    asStr(section, 'state').toLowerCase(),
    asStr(section, 'status').toLowerCase(),
    asStr(section, 'kind').toLowerCase()
  ];
  for (let i = 0; i < candidates.length; i++) {
    const key = candidates[i];
    if (key && Object.prototype.hasOwnProperty.call(TASK_SECTION_ORDER, key)) {
      return TASK_SECTION_ORDER[key];
    }
  }
  const icon = asStr(section, 'icon').toLowerCase();
  const color = asStr(section, 'color').toLowerCase();
  if (color === 'accent' || icon === 'bell' || icon === 'questionmark') return 0;
  if (color === 'caution') return 1;
  if (color === 'progress' || icon === 'bolt' || icon === 'play') return 2;
  if (color === 'positive' || icon === 'check' || icon === 'checkmark') return 5;
  return 4;
}

/**
 * Extracts header status text from a leading section keyed `'status'` (`PinnedCard.swift:16-22`).
 * Reads only declared text items inside `sections[0]` when `key === 'status'`.
 */
export function extractLeadingStatusText(sections: readonly Object[] | undefined): string {
  if (!Array.isArray(sections) || sections.length === 0) return '';
  const first = asRec(sections[0]);
  if (asStr(first, 'key') !== 'status') return '';
  const items = first['items'];
  if (!Array.isArray(items)) return '';
  for (let i = 0; i < items.length; i++) {
    const item = asRec(items[i] as Object);
    const itemType = asStr(item, 'type');
    if (itemType && itemType !== 'text') continue;
    const text = asStr(item, 'text');
    if (text) return text;
  }
  return '';
}

/** Removes only a leading section keyed `'status'` (`withoutLeadingStatus` parity with iOS/Web). */
export function withoutLeadingStatusSections(sections: readonly Object[] | undefined): Object[] {
  if (!Array.isArray(sections) || sections.length === 0) return [];
  const first = asRec(sections[0]);
  return asStr(first, 'key') === 'status' ? (sections.slice(1) as Object[]) : (sections.slice() as Object[]);
}

/** Returns a shallow clone of `view` without a leading `'status'` section when rendered in an open pinned body. */
export function withoutLeadingStatusView(view: Record<string, Object>): Record<string, Object> {
  const rawSections = view['sections'];
  if (!Array.isArray(rawSections) || rawSections.length === 0) return view;
  const first = asRec(rawSections[0] as Object);
  if (asStr(first, 'key') !== 'status') return view;
  const copy: Record<string, Object> = {};
  for (const key of Object.keys(view)) copy[key] = view[key];
  copy['sections'] = rawSections.slice(1) as Object;
  return copy;
}

/** Returns true only when the active pinned card's `id` changed (version ticks keep open disclosure state). */
export function shouldResetPinnedExpanded(previousCardId: string, nextCardId: string): boolean {
  return previousCardId !== nextCardId;
}

/**
 * Reorders task-progress view sections into canonical order (`status` header -> `needs_you` ->
 * `waiting` -> `in_progress` -> other active -> `done`) while preserving relative order within each bucket.
 */
export function orderTaskViewSections(sections: readonly Object[] | undefined): Record<string, Object>[] {
  if (!Array.isArray(sections)) return [];
  const wrapped: RankedSectionEntry[] = sections
    .map((raw: Object, idx: number): RankedSectionEntry => ({
      rec: asRec(raw),
      rank: inferSectionBucket(asRec(raw), idx),
      idx
    }));
  wrapped.sort((a, b) => (a.rank !== b.rank ? a.rank - b.rank : a.idx - b.idx));
  return wrapped.map((w) => w.rec);
}

/** Returns a shallow clone of `viewRecord` with sorted task sections if any exist. */
export function normalizeTaskViewRecord(viewRecord: Record<string, Object>): Record<string, Object> {
  const rawSections = viewRecord['sections'];
  if (!Array.isArray(rawSections) || rawSections.length <= 1) return viewRecord;
  const sorted = orderTaskViewSections(rawSections as Object[]);
  const copy: Record<string, Object> = {};
  for (const key of Object.keys(viewRecord)) {
    copy[key] = viewRecord[key];
  }
  copy['sections'] = sorted as Object;
  return copy;
}

/** Merges incoming views snapshot into existing map while honoring pin uniqueness (`pin === 'top'`). */
export function mergePinnedAwareViews(
  existing: Record<string, Object>,
  incomingViews: Record<string, Object>,
  conversationId: string
): Record<string, Object> {
  const next: Record<string, Object> = {};
  for (const key of Object.keys(existing)) {
    next[key] = existing[key];
  }
  for (const key of Object.keys(incomingViews)) {
    const incoming = asRec(incomingViews[key]);
    const incomingId = asStr(incoming, 'id');
    const conv = asStr(incoming, 'conversation');
    const version = incoming['version'];
    if (incomingId !== key || (conv && conversationId && conv !== conversationId) ||
      typeof version !== 'number' || !Number.isSafeInteger(version) || version <= 0) {
      continue;
    }
    const previous = asRec(next[key]);
    const prevVersion = asInt(previous, 'version', 0);
    const prevPin = asStr(previous, 'pin');
    const nextPin = asStr(incoming, 'pin');
    const prevNeedsLook = previous['needs_look'] === true;
    const nextNeedsLook = incoming['needs_look'] === true;
    const pinOrLookChangedAtSameVersion = Object.keys(previous).length > 0 &&
      prevVersion === version && (prevPin !== nextPin || prevNeedsLook !== nextNeedsLook);
    if (!Object.keys(previous).length || prevVersion < version || pinOrLookChangedAtSameVersion) {
      const normalized = normalizeTaskViewRecord(incoming);
      if (nextPin === 'top') {
        for (const otherKey of Object.keys(next)) {
          if (otherKey === key) continue;
          const other = asRec(next[otherKey]);
          if (asStr(other, 'pin') === 'top') {
            const retired: Record<string, Object> = {};
            for (const f of Object.keys(other)) {
              if (f !== 'pin') retired[f] = other[f];
            }
            next[otherKey] = retired;
          }
        }
      }
      next[key] = normalized;
    }
  }
  return next;
}

/** Extracts the active `pin === 'top'` progress view for `conversationId`, or null when absent/blocked. */
export function selectPinnedTopView(
  views: Record<string, Object>,
  conversationId: string,
  blockedKeys: readonly string[] = []
): PinnedProgressView | null {
  let best: PinnedProgressView | null = null;
  for (const key of Object.keys(views)) {
    if (blockedKeys.includes(key)) continue;
    const rec = asRec(views[key]);
    if (asStr(rec, 'pin') !== 'top') continue;
    const conv = asStr(rec, 'conversation');
    if (conv && conversationId && conv !== conversationId) continue;
    const version = asInt(rec, 'version', 0);
    if (best && best.version > version) continue;
    const bodyView = Object.keys(asRec(rec['view'])).length > 0 ? asRec(rec['view']) : rec;
    const title = asStr(bodyView, 'title') || asStr(rec, 'title');
    const rawSections = Array.isArray(bodyView['sections']) ? (bodyView['sections'] as Object[]) : undefined;
    const status = extractLeadingStatusText(rawSections) ||
      asStr(rec, 'status') ||
      asStr(bodyView, 'status') ||
      asStr(bodyView, 'subtitle');
    const counts = parsePinnedViewCounts(rec['counts'] ?? bodyView['counts']);
    const sections = orderTaskViewSections(rawSections);
    best = {
      id: asStr(rec, 'id', key),
      conversation: conv,
      version,
      title,
      status,
      pin: 'top',
      needsLook: rec['needs_look'] === true,
      counts,
      sections,
      view: bodyView
    };
  }
  return best;
}

/** Identifies `'task'` carryover feed cards marked `reason: "handover"` (`f0d27a8683`). */
export function isHandoverTaskFeedItem(item: Record<string, Object>): boolean {
  if (asStr(item, 'kind') !== 'task') return false;
  if (asStr(item, 'reason') === 'handover') return true;
  const body = asRec(item['body']);
  return asStr(body, 'reason') === 'handover';
}

/** Projects a handover `'task'` feed item alongside the live `todos` list for compact timeline display. */
export function projectCarryoverTask(
  item: Record<string, Object>,
  todos: readonly Record<string, Object>[]
): CarryoverTaskSummary {
  const body = asRec(item['body']);
  const itemId = asStr(item, 'id');
  const todoId = asStr(item, 'ref') || asStr(body, 'todo_id') || asStr(body, 'id');
  const liveTodo = todoId ? todos.find((t) => asStr(t, 'id') === todoId) : undefined;
  const title = (liveTodo ? asStr(liveTodo, 'title') : '') || asStr(body, 'title') || asStr(item, 'title');
  const wake = asStr(body, 'wake', asStr(item, 'wake', 'created'));
  const reason = asStr(item, 'reason') || asStr(body, 'reason') || 'handover';

  let machineId = '';
  let sessionId = '';
  let agentTitle = '';
  const agentsRaw = liveTodo && Array.isArray(liveTodo['agents']) ? (liveTodo['agents'] as Object[]) : [];
  if (agentsRaw.length > 0) {
    const first = asRec(agentsRaw[agentsRaw.length - 1]);
    machineId = asStr(first, 'machine_id');
    sessionId = asStr(first, 'session_id');
    agentTitle = asStr(first, 'title');
  }

  let status: CarryoverTaskSummary['status'] = 'starting';
  if (liveTodo) {
    const doneAt = asStr(liveTodo, 'done_at');
    const state = asStr(liveTodo, 'state').toLowerCase();
    const startErr = asStr(liveTodo, 'start_error');
    if (doneAt || state === 'done') status = 'done';
    else if (startErr || state === 'error' || state === 'failed') status = 'failed';
    else if (liveTodo['needs_you'] === true || state === 'needs_you' || state === 'waiting') status = 'needs_you';
    else if (agentsRaw.length > 0 || state === 'working' || state === 'running') status = 'working';
  } else if (asStr(body, 'start_error')) {
    status = 'failed';
  }

  return {
    itemId,
    todoId,
    title,
    status,
    wake,
    reason,
    machineId,
    sessionId,
    agentTitle
  };
}
