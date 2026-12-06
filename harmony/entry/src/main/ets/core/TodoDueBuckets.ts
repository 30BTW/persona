/**
 * Pure-TS helpers for hub-provided To-do Due Buckets (`overdue`, `due_today`, `later`),
 * bounded `next_boundary` refresh timing, and older-hub client fallback projection.
 *
 * Intentionally avoids redeclaring generated wire schema types from `TodoBoardWire.ets`.
 */

export const DUE_BOUNDARY_GRACE_MS: number = 1000;
export const DUE_BOUNDARY_RETRY_MS: number = 60000;
export const DUE_BOUNDARY_MAX_TRIES: number = 3;
export const DUE_BOUNDARY_MAX_STEP_MS: number = 6 * 60 * 60 * 1000;

export interface DueBucketGroupInput {
  readonly key: string;
  readonly totalCount: number;
  readonly visibleCount: number;
  readonly todoIds: readonly string[];
}

export interface DueBucketItemMeta {
  readonly id: string;
  readonly hasDue: boolean;
  readonly done: boolean;
  readonly failedStart: boolean;
  readonly someday?: boolean;
  readonly dueAtMs: number;
  readonly dueEndMs: number;
}

export interface DueProjectedBucket {
  readonly key: string;
  readonly titleKey: string;
  readonly displayCount: number;
  readonly ids: readonly string[];
}

export interface DueBucketProjectionOutcome {
  readonly buckets: readonly DueProjectedBucket[];
  readonly bucketedIds: readonly string[];
  readonly undatedIds: readonly string[];
  readonly undatedCount: number;
  readonly usedServerBuckets: boolean;
}

export function dueBucketTitleKey(key: string): string {
  if (key === 'overdue') return 'todo_due_group_overdue';
  if (key === 'due_today') return 'todo_due_group_due_today';
  if (key === 'later') return 'todo_due_group_later';
  return key;
}

export function parseDueBoundaryMs(raw: string | undefined): number | undefined {
  const trimmed = (raw || '').trim();
  if (!trimmed) return undefined;
  const ms = Date.parse(trimmed);
  return Number.isFinite(ms) ? ms : undefined;
}

/**
 * Computes the next wait duration (in ms) before refreshing after `boundaryIso`:
 * - > 6h remaining: step by 6h and re-check clock without hammering the hub
 * - 0..6h remaining: wake 1s (`DUE_BOUNDARY_GRACE_MS`) after the boundary
 * - <= 0 remaining: 1s grace on `tried === 0`, then 60s retry up to `DUE_BOUNDARY_MAX_TRIES`, then stop (`undefined`)
 */
export function computeDueBoundaryWaitMs(
  boundaryIso: string | undefined,
  nowMs: number,
  tried: number
): number | undefined {
  const boundaryMs = parseDueBoundaryMs(boundaryIso);
  if (boundaryMs === undefined) return undefined;
  const left = boundaryMs - nowMs;
  if (left > DUE_BOUNDARY_MAX_STEP_MS) return DUE_BOUNDARY_MAX_STEP_MS;
  if (left > 0) return left + DUE_BOUNDARY_GRACE_MS;
  if (tried <= 0) return DUE_BOUNDARY_GRACE_MS;
  if (tried < DUE_BOUNDARY_MAX_TRIES) return DUE_BOUNDARY_RETRY_MS;
  return undefined;
}

/**
 * Joins hub-authored `board.due.groups` against the loaded/filtered rows in exact hub order.
 * Skips unknown bucket keys, empty buckets, duplicate IDs, and invisible IDs.
 * Uses hub `totalCount` when `!narrowed`, otherwise the visible row count.
 */
export function projectDueBuckets(
  groups: readonly DueBucketGroupInput[],
  knownKeys: readonly string[],
  items: readonly DueBucketItemMeta[],
  narrowed: boolean
): DueBucketProjectionOutcome {
  const known = new Set<string>(knownKeys);
  const byId = new Map<string, DueBucketItemMeta>();
  for (const item of items) {
    if (item.id) byId.set(item.id, item);
  }

  const seen = new Set<string>();
  const buckets: DueProjectedBucket[] = [];
  const bucketedIds: string[] = [];
  const undatedIds: string[] = [];

  for (const group of groups) {
    if (!known.has(group.key)) continue;
    const ids: string[] = [];
    for (const id of group.todoIds) {
      if (!id || seen.has(id)) continue;
      const item = byId.get(id);
      if (!item) continue;
      seen.add(id);
      ids.push(id);
      bucketedIds.push(id);
      if (!item.hasDue && !item.someday && (!item.done || item.failedStart)) {
        undatedIds.push(id);
      }
    }
    if (ids.length === 0) continue;
    const displayCount = !narrowed && Number.isFinite(group.totalCount) && group.totalCount >= ids.length
      ? group.totalCount
      : ids.length;
    buckets.push({
      key: group.key,
      titleKey: dueBucketTitleKey(group.key),
      displayCount,
      ids
    });
  }

  return {
    buckets,
    bucketedIds,
    undatedIds,
    undatedCount: undatedIds.length,
    usedServerBuckets: true
  };
}

/**
 * Deterministic client-side due bucket fallback used only when connecting to an older hub
 * that omits `board.due`. Open items are placed into `overdue`, `due_today`, or `later`
 * (with undated open items appended to `later` and tracked in `undatedIds`).
 */
export function projectFallbackDueBuckets(
  items: readonly DueBucketItemMeta[],
  nowMs: number
): DueBucketProjectionOutcome {
  const nowDate = new Date(nowMs);
  const tomorrowStart = new Date(
    nowDate.getFullYear(),
    nowDate.getMonth(),
    nowDate.getDate() + 1,
    0,
    0,
    0,
    0
  ).getTime();

  const overdue: DueBucketItemMeta[] = [];
  const dueToday: DueBucketItemMeta[] = [];
  const laterDated: DueBucketItemMeta[] = [];
  const laterUndated: DueBucketItemMeta[] = [];

  for (const item of items) {
    if (!item.id || item.someday || (item.done && !item.failedStart)) continue;
    if (!item.hasDue || !Number.isFinite(item.dueEndMs)) {
      laterUndated.push(item);
      continue;
    }
    if (item.dueEndMs <= nowMs) {
      overdue.push(item);
    } else if (Number.isFinite(item.dueAtMs) && item.dueAtMs < tomorrowStart) {
      dueToday.push(item);
    } else {
      laterDated.push(item);
    }
  }

  overdue.sort((a: DueBucketItemMeta, b: DueBucketItemMeta) => b.dueEndMs - a.dueEndMs);
  dueToday.sort((a: DueBucketItemMeta, b: DueBucketItemMeta) => a.dueAtMs - b.dueAtMs);
  laterDated.sort((a: DueBucketItemMeta, b: DueBucketItemMeta) => a.dueAtMs - b.dueAtMs);

  const buckets: DueProjectedBucket[] = [];
  const bucketedIds: string[] = [];
  const pushBucket = (key: string, entries: readonly DueBucketItemMeta[]): void => {
    if (entries.length === 0) return;
    const ids = entries.map((entry: DueBucketItemMeta) => entry.id);
    for (const id of ids) bucketedIds.push(id);
    buckets.push({
      key,
      titleKey: dueBucketTitleKey(key),
      displayCount: ids.length,
      ids
    });
  };

  pushBucket('overdue', overdue);
  pushBucket('due_today', dueToday);
  pushBucket('later', laterDated.concat(laterUndated));

  const undatedIds = laterUndated.map((entry: DueBucketItemMeta) => entry.id);
  return {
    buckets,
    bucketedIds,
    undatedIds,
    undatedCount: undatedIds.length,
    usedServerBuckets: false
  };
}
