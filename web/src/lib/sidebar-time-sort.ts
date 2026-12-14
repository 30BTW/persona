// Opt-in Directions activity sorting and stabilized time-bucketed sidebar sorting (#31791).
// Stored in localStorage in this browser only, synchronized across tabs via the `storage` event, and removed when at
// defaults (Directions order = "manual", time-bucket stabilization = off).
import { useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { timeMs } from "./times";

// ── Directions ordering preference ──────────────────────────────────────────

export const DIRECTIONS_ORDER_KEY = "persona.sidebar-directions-order";
export const DIRECTIONS_ORDER_OPTIONS = ["manual", "recent"] as const;
export type DirectionsOrder = (typeof DIRECTIONS_ORDER_OPTIONS)[number];
export const DIRECTIONS_ORDER_DEFAULT: DirectionsOrder = "manual";

export function parseDirectionsOrder(raw: string | null): DirectionsOrder {
  return raw === "recent" ? "recent" : DIRECTIONS_ORDER_DEFAULT;
}

const directionsOrderListeners = new Set<() => void>();
let directionsOrderCached: { raw: string | null; value: DirectionsOrder } = {
  raw: null,
  value: DIRECTIONS_ORDER_DEFAULT,
};
let directionsOrderVolatile: DirectionsOrder | null = null;

const notifyDirectionsOrder = () => directionsOrderListeners.forEach((l) => l());
const subscribeDirectionsOrder = (l: () => void) => {
  directionsOrderListeners.add(l);
  return () => void directionsOrderListeners.delete(l);
};

export function getDirectionsOrder(): DirectionsOrder {
  if (directionsOrderVolatile !== null) return directionsOrderVolatile;
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(DIRECTIONS_ORDER_KEY);
  } catch {
    // storage blocked: default
  }
  if (raw !== directionsOrderCached.raw) {
    directionsOrderCached = { raw, value: parseDirectionsOrder(raw) };
  }
  return directionsOrderCached.value;
}

export function setDirectionsOrder(order: DirectionsOrder): void {
  const normalized: DirectionsOrder = order === "recent" ? "recent" : DIRECTIONS_ORDER_DEFAULT;
  const raw = normalized === DIRECTIONS_ORDER_DEFAULT ? null : normalized;
  try {
    if (raw !== null) localStorage.setItem(DIRECTIONS_ORDER_KEY, raw);
    else localStorage.removeItem(DIRECTIONS_ORDER_KEY);
    directionsOrderVolatile = null;
  } catch {
    directionsOrderVolatile = normalized;
  }
  directionsOrderCached = { raw, value: normalized };
  notifyDirectionsOrder();
}

export function resetDirectionsOrder(): DirectionsOrder {
  const before = getDirectionsOrder();
  setDirectionsOrder(DIRECTIONS_ORDER_DEFAULT);
  return before;
}

export function useDirectionsOrder(): DirectionsOrder {
  return useSyncExternalStore(subscribeDirectionsOrder, getDirectionsOrder, () => DIRECTIONS_ORDER_DEFAULT);
}

// ── Stabilized time-bucketed sorting preferences ────────────────────────────

export const TIME_SORT_KEY = "persona.sidebar-time-sort";

export const TIME_SORT_BUCKETS = ["day", "hour", "minute", "exact"] as const;
export type TimeSortBucket = (typeof TIME_SORT_BUCKETS)[number];
export const TIME_SORT_BUCKET_DEFAULT: TimeSortBucket = "hour";

export const TIME_SORT_REFRESHES = ["30s", "1m", "5m", "manual"] as const;
export type TimeSortRefresh = (typeof TIME_SORT_REFRESHES)[number];
export const TIME_SORT_REFRESH_DEFAULT: TimeSortRefresh = "1m";

export const TIME_SORT_REFRESH_MS: Readonly<Record<TimeSortRefresh, number | null>> = Object.freeze({
  "30s": 30_000,
  "1m": 60_000,
  "5m": 300_000,
  manual: null,
});

export type SidebarTimeSortPrefs = {
  enabled: boolean;
  bucket: TimeSortBucket;
  refresh: TimeSortRefresh;
};

export const DEFAULT_TIME_SORT: SidebarTimeSortPrefs = Object.freeze({
  enabled: false,
  bucket: TIME_SORT_BUCKET_DEFAULT,
  refresh: TIME_SORT_REFRESH_DEFAULT,
});

export function isDefaultTimeSort(prefs: SidebarTimeSortPrefs): boolean {
  return (
    !prefs.enabled
    && prefs.bucket === TIME_SORT_BUCKET_DEFAULT
    && prefs.refresh === TIME_SORT_REFRESH_DEFAULT
  );
}

function normalizeBucket(value: unknown): TimeSortBucket {
  return typeof value === "string" && (TIME_SORT_BUCKETS as readonly string[]).includes(value)
    ? (value as TimeSortBucket)
    : TIME_SORT_BUCKET_DEFAULT;
}

function normalizeRefresh(value: unknown): TimeSortRefresh {
  return typeof value === "string" && (TIME_SORT_REFRESHES as readonly string[]).includes(value)
    ? (value as TimeSortRefresh)
    : TIME_SORT_REFRESH_DEFAULT;
}

export function parseTimeSortPrefs(raw: string | null): SidebarTimeSortPrefs {
  if (!raw) return DEFAULT_TIME_SORT;
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown> | null;
    if (!parsed || typeof parsed !== "object") return DEFAULT_TIME_SORT;
    const next: SidebarTimeSortPrefs = {
      enabled: parsed.enabled === true,
      bucket: normalizeBucket(parsed.bucket),
      refresh: normalizeRefresh(parsed.refresh),
    };
    return isDefaultTimeSort(next) ? DEFAULT_TIME_SORT : next;
  } catch {
    return DEFAULT_TIME_SORT;
  }
}

export function serializeTimeSortPrefs(prefs: SidebarTimeSortPrefs): string | null {
  if (isDefaultTimeSort(prefs)) return null;
  const out: Partial<SidebarTimeSortPrefs> = {};
  if (prefs.enabled) out.enabled = true;
  if (prefs.bucket !== TIME_SORT_BUCKET_DEFAULT) out.bucket = prefs.bucket;
  if (prefs.refresh !== TIME_SORT_REFRESH_DEFAULT) out.refresh = prefs.refresh;
  return JSON.stringify(out);
}

const timeSortListeners = new Set<() => void>();
let timeSortCached: { raw: string | null; value: SidebarTimeSortPrefs } = {
  raw: null,
  value: DEFAULT_TIME_SORT,
};
let timeSortVolatile: SidebarTimeSortPrefs | null = null;

const notifyTimeSort = () => timeSortListeners.forEach((l) => l());
const subscribeTimeSort = (l: () => void) => {
  timeSortListeners.add(l);
  return () => void timeSortListeners.delete(l);
};

export function getSidebarTimeSort(): SidebarTimeSortPrefs {
  if (timeSortVolatile !== null) return timeSortVolatile;
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(TIME_SORT_KEY);
  } catch {
    // storage blocked: default
  }
  if (raw !== timeSortCached.raw) {
    timeSortCached = { raw, value: parseTimeSortPrefs(raw) };
  }
  return timeSortCached.value;
}

function saveTimeSort(next: SidebarTimeSortPrefs): void {
  const normalized: SidebarTimeSortPrefs = {
    enabled: Boolean(next.enabled),
    bucket: normalizeBucket(next.bucket),
    refresh: normalizeRefresh(next.refresh),
  };
  const finalValue = isDefaultTimeSort(normalized) ? DEFAULT_TIME_SORT : normalized;
  const raw = serializeTimeSortPrefs(finalValue);
  try {
    if (raw !== null) localStorage.setItem(TIME_SORT_KEY, raw);
    else localStorage.removeItem(TIME_SORT_KEY);
    timeSortVolatile = null;
  } catch {
    timeSortVolatile = finalValue;
  }
  timeSortCached = { raw, value: finalValue };
  notifyTimeSort();
}

export function setSidebarTimeSort(patch: Partial<SidebarTimeSortPrefs>): void {
  const cur = getSidebarTimeSort();
  const next: SidebarTimeSortPrefs = {
    enabled: patch.enabled ?? cur.enabled,
    bucket: patch.bucket ?? cur.bucket,
    refresh: patch.refresh ?? cur.refresh,
  };
  if (cur.enabled === next.enabled && cur.bucket === next.bucket && cur.refresh === next.refresh) return;
  saveTimeSort(next);
}

export function restoreSidebarTimeSort(prefs: SidebarTimeSortPrefs): void {
  saveTimeSort(prefs);
}

export function resetSidebarTimeSort(): SidebarTimeSortPrefs {
  const before = getSidebarTimeSort();
  saveTimeSort(DEFAULT_TIME_SORT);
  return before;
}

export function useSidebarTimeSort(): SidebarTimeSortPrefs {
  return useSyncExternalStore(subscribeTimeSort, getSidebarTimeSort, () => DEFAULT_TIME_SORT);
}

// ── Manual immediate refresh signal ─────────────────────────────────────────

let manualRefreshRevision = 0;
const refreshListeners = new Set<() => void>();
const subscribeRefresh = (l: () => void) => {
  refreshListeners.add(l);
  return () => void refreshListeners.delete(l);
};

/** Immediately refreshes the ordering snapshot across all stabilized sidebar lists. */
export function refreshSidebarTimeOrder(): void {
  manualRefreshRevision += 1;
  refreshListeners.forEach((l) => l());
}

export function useSidebarTimeRefreshRevision(): number {
  return useSyncExternalStore(subscribeRefresh, () => manualRefreshRevision, () => 0);
}

// Sync preferences across browser tabs (including storage.clear(), where e.key === null).
if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (e.key === null || e.key === DIRECTIONS_ORDER_KEY) {
      directionsOrderVolatile = null;
      directionsOrderCached = { raw: null, value: DIRECTIONS_ORDER_DEFAULT };
      notifyDirectionsOrder();
    }
    if (e.key === null || e.key === TIME_SORT_KEY) {
      timeSortVolatile = null;
      timeSortCached = { raw: null, value: DEFAULT_TIME_SORT };
      notifyTimeSort();
    }
  });
}

// ── Pure time-bucketing & stable intra-bucket ordering ──────────────────────

export function toTimeMs(at: string | number | null | undefined): number {
  if (typeof at === "number") return Number.isFinite(at) && at > 0 ? at : 0;
  return timeMs(at);
}

/** Quantizes a timestamp to the start of its time bucket (in epoch ms); 0 for missing/invalid timestamps. */
export function timeBucketMs(at: string | number | null | undefined, bucket: TimeSortBucket): number {
  const ms = toTimeMs(at);
  if (ms <= 0) return 0;
  if (bucket === "exact") return ms;
  if (bucket === "minute") return Math.floor(ms / 60_000) * 60_000;
  if (bucket === "hour") return Math.floor(ms / 3_600_000) * 3_600_000;
  const local = new Date(ms);
  local.setHours(0, 0, 0, 0);
  return local.getTime();
}

export type StabilizedTimeKey = {
  id: string;
  timeMs: number;
};

/**
 * Strict weak-ordering comparator for time-bucketed lists:
 * 1. Newer time buckets come first (`bucketMs` descending).
 * 2. Within the same bucket:
 *    - Existing items keep their previous relative order (`prevOrder` ascending), preventing concurrent updates from swapping rows.
 *    - Newly entering items slot cleanly at the top of their bucket (newest exact `timeMs` first) without jittering existing siblings.
 * 3. Deterministic tie-break by `id`.
 */
export function compareStabilizedItems(
  a: StabilizedTimeKey,
  b: StabilizedTimeKey,
  bucket: TimeSortBucket,
  prevOrder: ReadonlyMap<string, number>,
): number {
  const bucketA = timeBucketMs(a.timeMs, bucket);
  const bucketB = timeBucketMs(b.timeMs, bucket);
  if (bucketB !== bucketA) return bucketB - bucketA;

  const prevA = prevOrder.get(a.id);
  const prevB = prevOrder.get(b.id);
  if (prevA !== undefined && prevB !== undefined) {
    if (prevA !== prevB) return prevA - prevB;
  } else if (prevA === undefined && prevB !== undefined) {
    return -1;
  } else if (prevA !== undefined && prevB === undefined) {
    return 1;
  } else if (b.timeMs !== a.timeMs) {
    return b.timeMs - a.timeMs;
  }

  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

/** Sorts `items` into a new array using bucketed timestamps and intra-bucket stability from `prevOrder`. */
export function sortStabilizedByTime<T>(
  items: readonly T[],
  idOf: (item: T) => string,
  timeOf: (item: T) => string | number | null | undefined,
  bucket: TimeSortBucket,
  prevOrder: ReadonlyMap<string, number>,
): T[] {
  return items
    .map((item) => ({ item, id: idOf(item), timeMs: toTimeMs(timeOf(item)) }))
    .sort((a, b) => compareStabilizedItems(a, b, bucket, prevOrder))
    .map(({ item }) => item);
}

// ── Shared refresh-cadence & snapshot hooks ─────────────────────────────────

const EMPTY_ORDER: ReadonlyMap<string, number> = new Map();

/**
 * Produces a monotonic snapshot key that advances only when an ordering refresh is permitted:
 * - On interval ticks (`30s` / `1m` / `5m`), deferred while `frozen` (hover/focus hold) and flushed on release.
 * - Immediately when `refreshSidebarTimeOrder()` is triggered (even while hovering/focused).
 * - Immediately when `enabled`, `bucket`, or `refresh` changes.
 */
export function useTimeSortSnapshotKey(
  enabled: boolean,
  bucket: TimeSortBucket,
  refresh: TimeSortRefresh,
  frozen: boolean,
): string {
  const manualRev = useSidebarTimeRefreshRevision();
  const [intervalTick, setIntervalTick] = useState(0);
  const pendingTickRef = useRef(false);
  const frozenRef = useRef(frozen);
  frozenRef.current = frozen;

  useEffect(() => {
    if (!enabled) {
      pendingTickRef.current = false;
      return;
    }
    const ms = TIME_SORT_REFRESH_MS[refresh];
    if (ms === null) {
      pendingTickRef.current = false;
      return;
    }
    const timer = window.setInterval(() => {
      if (frozenRef.current) {
        pendingTickRef.current = true;
        return;
      }
      pendingTickRef.current = false;
      setIntervalTick((n) => n + 1);
    }, ms);
    return () => window.clearInterval(timer);
  }, [enabled, refresh]);

  useEffect(() => {
    if (!enabled || frozen || !pendingTickRef.current) return;
    pendingTickRef.current = false;
    setIntervalTick((n) => n + 1);
  }, [enabled, frozen]);

  return enabled ? `on:${bucket}:${refresh}:${intervalTick}:${manualRev}` : "off";
}

export type StabilizedTimeOrderOptions = {
  enabled: boolean;
  bucket: TimeSortBucket;
  refresh: TimeSortRefresh;
  frozen: boolean;
};

export type StabilizedTimeSnapshot<T> = {
  active: boolean;
  bucket: TimeSortBucket;
  snapshotKey: string;
  prevOrder: ReadonlyMap<string, number>;
  timeMsOf: (item: T) => number;
  compare: (a: T, b: T) => number;
  noteOrder: (ids: readonly string[]) => void;
};

/**
 * Shared snapshot controller for stabilized time-ordered sidebar lists.
 * Holds frozen per-item timestamps between refresh ticks while allowing callers to render live row status/timestamps.
 */
export function useStabilizedTimeSnapshot<T>(
  items: readonly T[],
  idOf: (item: T) => string,
  timeOf: (item: T) => string | number | null | undefined,
  opts: StabilizedTimeOrderOptions,
): StabilizedTimeSnapshot<T> {
  const { enabled, bucket, refresh, frozen } = opts;
  const snapshotKey = useTimeSortSnapshotKey(enabled, bucket, refresh, frozen);
  const lastOrderRef = useRef<readonly string[]>([]);
  const stateRef = useRef<{
    key: string;
    times: Map<string, number>;
    prevOrder: ReadonlyMap<string, number>;
  }>({
    key: "off",
    times: new Map(),
    prevOrder: EMPTY_ORDER,
  });

  if (!enabled) {
    if (stateRef.current.key !== "off") {
      stateRef.current = { key: "off", times: new Map(), prevOrder: EMPTY_ORDER };
      lastOrderRef.current = [];
    }
  } else {
    const needsCapture = stateRef.current.key !== snapshotKey
      || (stateRef.current.times.size === 0 && items.length > 0);
    if (needsCapture) {
      const prevOrder = stateRef.current.key !== "off" && lastOrderRef.current.length > 0
        ? new Map(lastOrderRef.current.map((id, i) => [id, i]))
        : EMPTY_ORDER;
      const times = new Map<string, number>();
      for (const item of items) times.set(idOf(item), toTimeMs(timeOf(item)));
      stateRef.current = { key: snapshotKey, times, prevOrder };
    } else if (!frozen) {
      // Newly arriving items between refresh ticks record their initial timestamp once without moving existing siblings.
      for (const item of items) {
        const id = idOf(item);
        if (!stateRef.current.times.has(id)) {
          stateRef.current.times.set(id, toTimeMs(timeOf(item)));
        }
      }
    }
  }

  const noteOrder = useMemo(
    () => (ids: readonly string[]) => {
      lastOrderRef.current = ids;
    },
    [],
  );

  const { times, prevOrder } = stateRef.current;
  const idRef = useRef(idOf);
  const timeRef = useRef(timeOf);
  idRef.current = idOf;
  timeRef.current = timeOf;

  return useMemo(() => {
    const timeMsOf = (item: T): number => {
      if (!enabled) return toTimeMs(timeRef.current(item));
      const id = idRef.current(item);
      const cached = times.get(id);
      return cached !== undefined ? cached : toTimeMs(timeRef.current(item));
    };
    const compare = (a: T, b: T): number => compareStabilizedItems(
      { id: idRef.current(a), timeMs: timeMsOf(a) },
      { id: idRef.current(b), timeMs: timeMsOf(b) },
      bucket,
      prevOrder,
    );
    return {
      active: enabled,
      bucket,
      snapshotKey,
      prevOrder,
      timeMsOf,
      compare,
      noteOrder,
    };
  }, [enabled, bucket, snapshotKey, times, prevOrder, noteOrder]);
}

/**
 * Convenience hook that returns `items` sorted by stabilized time buckets when `opts.enabled` is true,
 * and records the committed relative order for stable intra-bucket tie-breaking on subsequent refresh ticks.
 */
export function useStabilizedTimeOrder<T>(
  items: readonly T[],
  idOf: (item: T) => string,
  timeOf: (item: T) => string | number | null | undefined,
  opts: StabilizedTimeOrderOptions,
): readonly T[] {
  const snapshot = useStabilizedTimeSnapshot(items, idOf, timeOf, opts);
  const idRef = useRef(idOf);
  idRef.current = idOf;

  const sorted = useMemo(() => {
    if (!snapshot.active) return items;
    return items
      .map((item) => ({ item, id: idRef.current(item), timeMs: snapshot.timeMsOf(item) }))
      .sort((a, b) => compareStabilizedItems(a, b, snapshot.bucket, snapshot.prevOrder))
      .map(({ item }) => item);
  }, [items, snapshot]);

  useLayoutEffect(() => {
    if (!snapshot.active) return;
    snapshot.noteOrder(sorted.map((item) => idRef.current(item)));
  }, [sorted, snapshot]);

  return sorted;
}
