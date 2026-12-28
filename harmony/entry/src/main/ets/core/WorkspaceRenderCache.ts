/**
 * Pure TypeScript memoization & virtualization projection helpers for HarmonyOS workspaces:
 * - Bounded LRU detail parser cache (`KnowledgeWorkspacePage`: transcriptView, shownRows,
 *   minutesParsed, minutesDebates, and transcript search matches) keyed on object reference
 *   + exact content signature.
 * - Immutable calendar day & hour index snapshots (`TodoWorkspacePage`: `@Computed`
 *   `calendarAgendaIndex` and `calendarEventsIndex` built once per reactive update for pure
 *   O(1) per-cell `Map.get()` lookups with exact `[multi, single]` tie parity).
 * - Flat virtual list projection & deterministic non-volatile key builders (`AssistantNotificationsPage`).
 *
 * Zero `@kit.*`, `@ohos.*`, ArkUI, or runtime imports so Node host tests can import directly.
 */

export const DEFAULT_DETAIL_MEMO_CAPACITY: number = 4;

const FNV_OFFSET_A: number = 0x811c9dc5;
const FNV_OFFSET_B: number = 0x9e3779b1;
const MAX_HASH_DEPTH: number = 12;
const HASH_F64: Float64Array = new Float64Array(1);
const HASH_U32: Uint32Array = new Uint32Array(HASH_F64.buffer);

class DualHashState {
  h1: number = FNV_OFFSET_A;
  h2: number = FNV_OFFSET_B;
  count: number = 0;

  feedInt(value: number): void {
    const v = value | 0;
    this.h1 = Math.imul(this.h1 ^ v, 0x01000193) >>> 0;
    this.h2 = Math.imul(this.h2 ^ (v + 0x9e3779b9), 0x85ebca6b) >>> 0;
    this.count++;
  }

  /**
   * Feeds the exact IEEE-754 64-bit representation (two 32-bit words) with zero allocations,
   * eliminating both 2^32 truncation aliasing (e.g. epoch-ms timestamps) and fractional rounding.
   */
  feedNumber(value: number): void {
    if (Number.isNaN(value)) {
      this.feedInt(0x7ff80000);
      this.feedInt(0x00000001);
      return;
    }
    HASH_F64[0] = value === 0 ? 0 : value;
    this.feedInt(HASH_U32[0] | 0);
    this.feedInt(HASH_U32[1] | 0);
  }

  feedString(value: string): void {
    const len = value.length;
    this.feedInt(len);
    for (let i = 0; i < len; i++) {
      const ch = value.charCodeAt(i);
      this.h1 = Math.imul(this.h1 ^ ch, 0x01000193) >>> 0;
      this.h2 = Math.imul(this.h2 ^ ((ch << 5) ^ i), 0x85ebca6b) >>> 0;
    }
    this.count++;
  }

  digest(): string {
    return this.h1.toString(16) + ':' + this.h2.toString(16) + ':' + String(this.count);
  }
}

function asRecord(raw: Object | null | undefined): Record<string, Object> | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return null;
  }
  return raw as Record<string, Object>;
}

function asString(raw: Object | null | undefined): string {
  return typeof raw === 'string' ? raw : '';
}

function asNumber(raw: Object | null | undefined): number {
  return typeof raw === 'number' && Number.isFinite(raw) ? raw : 0;
}

function hashValue(state: DualHashState, value: Object | null | undefined, depth: number): void {
  if (depth > MAX_HASH_DEPTH) {
    state.feedInt(0x3f3f3f3f);
    return;
  }
  if (value === null) {
    state.feedInt(1);
    return;
  }
  if (value === undefined) {
    state.feedInt(2);
    return;
  }
  const kind = typeof value;
  if (kind === 'string') {
    state.feedInt(3);
    state.feedString(value as string);
    return;
  }
  if (kind === 'number') {
    state.feedInt(4);
    state.feedNumber(value as number);
    return;
  }
  if (kind === 'boolean') {
    state.feedInt(value ? 5 : 6);
    return;
  }
  if (Array.isArray(value)) {
    const arr = value as Object[];
    state.feedInt(7);
    state.feedInt(arr.length);
    for (let i = 0; i < arr.length; i++) {
      hashValue(state, arr[i], depth + 1);
    }
    return;
  }
  if (kind === 'object') {
    const rec = value as Record<string, Object>;
    const keys = Object.keys(rec).sort();
    state.feedInt(8);
    state.feedInt(keys.length);
    for (let i = 0; i < keys.length; i++) {
      const key = keys[i];
      state.feedString(key);
      hashValue(state, rec[key], depth + 1);
    }
    return;
  }
  state.feedInt(9);
}

/**
 * Computes a full-precision IEEE-754 hash digest for a single numeric value (exposed for unit tests).
 */
export function hashNumberFingerprint(value: number): string {
  const state = new DualHashState();
  state.feedNumber(value);
  return state.digest();
}

/**
 * Exact content signature over all fields read by `buildTranscriptView(detail)`:
 * `meta.started_at`, `meta.trimmed_at`, `meta.bookmarks[]`, and `segments[]`.
 */
export function computeTranscriptSignature(detail: Record<string, Object> | null | undefined): string {
  const obj = asRecord(detail);
  if (!obj) return 'empty';
  const state = new DualHashState();
  const meta = asRecord(obj['meta']);
  const startedAt = meta ? asString(meta['started_at']) : '';
  const trimmedAt = meta ? asString(meta['trimmed_at']) : '';
  state.feedString(startedAt);
  state.feedString(trimmedAt);

  const rawBookmarks = meta && Array.isArray(meta['bookmarks']) ? (meta['bookmarks'] as Object[]) : [];
  state.feedInt(rawBookmarks.length);
  for (let i = 0; i < rawBookmarks.length; i++) {
    const mark = asRecord(rawBookmarks[i]);
    if (!mark) {
      state.feedInt(0);
      continue;
    }
    state.feedInt(1);
    state.feedNumber(asNumber(mark['at']));
    state.feedString(asString(mark['label']));
  }

  const rawSegments = Array.isArray(obj['segments']) ? (obj['segments'] as Object[]) : [];
  state.feedInt(rawSegments.length);
  for (let i = 0; i < rawSegments.length; i++) {
    const seg = asRecord(rawSegments[i]);
    if (!seg) {
      state.feedInt(0);
      continue;
    }
    state.feedInt(seg['echo'] === true ? 2 : 1);
    state.feedNumber(asNumber(seg['start']));
    state.feedString(asString(seg['speaker']));
    state.feedString(asString(seg['text']));
  }

  return String(rawSegments.length) + ':' + String(rawBookmarks.length) + ':' + state.digest();
}

/**
 * Exact content signature over all fields read by `parseRecordingMinutesCitations(detail.minutes)`.
 */
export function computeMinutesSignature(detail: Record<string, Object> | null | undefined): string {
  const obj = asRecord(detail);
  if (!obj) return 'empty';
  const minutes = asRecord(obj['minutes']);
  if (!minutes) return 'no-minutes';
  const state = new DualHashState();
  hashValue(state, minutes, 0);
  return state.digest();
}

/**
 * Exact content signature over all fields read by `parseMinutesDebates(minutes.debates, decisions.length)`.
 */
export function computeMinutesDebatesSignature(detail: Record<string, Object> | null | undefined): string {
  const obj = asRecord(detail);
  if (!obj) return 'empty';
  const minutes = asRecord(obj['minutes']);
  if (!minutes) return 'no-minutes';
  const state = new DualHashState();
  const decisions = Array.isArray(minutes['decisions']) ? (minutes['decisions'] as Object[]) : [];
  state.feedInt(decisions.length);
  hashValue(state, minutes['debates'], 0);
  return String(decisions.length) + ':' + state.digest();
}

class BoundedMemoEntry<T> {
  readonly ref: Object;
  signature: string;
  value: T;

  constructor(ref: Object, signature: string, value: T) {
    this.ref = ref;
    this.signature = signature;
    this.value = value;
  }
}

export interface MemoCacheStats {
  readonly hits: number;
  readonly misses: number;
  readonly size: number;
  readonly capacity: number;
}

/**
 * Bounded LRU cache keyed on object reference AND exact content/revision signature.
 * Never returns stale values if the object is replaced or mutated in place, and caps memory
 * strictly at `capacity` entries (default 4).
 */
export class BoundedDetailMemoCache<T> {
  private readonly capacity: number;
  private entries: BoundedMemoEntry<T>[] = [];
  private hitCount: number = 0;
  private missCount: number = 0;

  constructor(capacity: number = DEFAULT_DETAIL_MEMO_CAPACITY) {
    this.capacity = Math.max(1, Math.trunc(capacity));
  }

  getOrCompute(ref: Object, signature: string, compute: () => T): T {
    for (let i = this.entries.length - 1; i >= 0; i--) {
      const entry = this.entries[i];
      if (entry.ref === ref) {
        if (entry.signature === signature) {
          this.hitCount++;
          if (i !== this.entries.length - 1) {
            this.entries.splice(i, 1);
            this.entries.push(entry);
          }
          return entry.value;
        }
        // Same reference mutated in place: invalidate and update in place.
        this.missCount++;
        const recomputed = compute();
        entry.signature = signature;
        entry.value = recomputed;
        if (i !== this.entries.length - 1) {
          this.entries.splice(i, 1);
          this.entries.push(entry);
        }
        return recomputed;
      }
    }

    this.missCount++;
    const computed = compute();
    if (this.entries.length >= this.capacity) {
      this.entries.shift();
    }
    this.entries.push(new BoundedMemoEntry<T>(ref, signature, computed));
    return computed;
  }

  size(): number {
    return this.entries.length;
  }

  clear(): void {
    this.entries = [];
  }

  stats(): MemoCacheStats {
    return {
      hits: this.hitCount,
      misses: this.missCount,
      size: this.entries.length,
      capacity: this.capacity
    };
  }
}

export interface MemoizedTranscriptMatches<TRow> {
  readonly matches: TRow[];
  readonly matchIds: Set<string>;
}

/**
 * Per-component non-reactive render cache for `KnowledgeWorkspacePage` recording detail parsers.
 * Safe to call inside `build()` and `@Computed` because it holds only plain private fields
 * with zero `@Trace` or `@Local` mutations.
 */
export class KnowledgeDetailRenderCache<TTranscript, TMinutes, TDebate, TMatchRow> {
  private readonly transcriptCache: BoundedDetailMemoCache<TTranscript>;
  private readonly shownRowsCache: BoundedDetailMemoCache<TMatchRow[]>;
  private readonly minutesCache: BoundedDetailMemoCache<TMinutes>;
  private readonly debatesCache: BoundedDetailMemoCache<TDebate[]>;
  private readonly matchesCache: BoundedDetailMemoCache<MemoizedTranscriptMatches<TMatchRow>>;
  private transcriptSigComputations: number = 0;

  constructor(capacity: number = DEFAULT_DETAIL_MEMO_CAPACITY) {
    this.transcriptCache = new BoundedDetailMemoCache<TTranscript>(capacity);
    this.shownRowsCache = new BoundedDetailMemoCache<TMatchRow[]>(capacity);
    this.minutesCache = new BoundedDetailMemoCache<TMinutes>(capacity);
    this.debatesCache = new BoundedDetailMemoCache<TDebate[]>(capacity);
    this.matchesCache = new BoundedDetailMemoCache<MemoizedTranscriptMatches<TMatchRow>>(capacity);
  }

  private nextTranscriptSig(detail: Record<string, Object>): string {
    this.transcriptSigComputations++;
    return computeTranscriptSignature(detail);
  }

  getTranscriptView(
    detail: Record<string, Object>,
    compute: (detail: Record<string, Object>) => TTranscript
  ): TTranscript {
    const sig = this.nextTranscriptSig(detail);
    return this.transcriptCache.getOrCompute(detail, sig, (): TTranscript => compute(detail));
  }

  getTranscriptShownRows(
    detail: Record<string, Object>,
    bookmarksOnly: boolean,
    computeView: (detail: Record<string, Object>) => TTranscript,
    rowsOf: (view: TTranscript) => TMatchRow[],
    filterBookmarks: (rows: readonly TMatchRow[]) => TMatchRow[]
  ): TMatchRow[] {
    const baseSig = this.nextTranscriptSig(detail);
    const view = this.transcriptCache.getOrCompute(detail, baseSig, (): TTranscript => computeView(detail));
    if (!bookmarksOnly) {
      return rowsOf(view);
    }
    const fullSig = baseSig + '|bm:1';
    return this.shownRowsCache.getOrCompute(detail, fullSig, (): TMatchRow[] => filterBookmarks(rowsOf(view)));
  }

  getMinutesParsed(
    detail: Record<string, Object>,
    compute: (detail: Record<string, Object>) => TMinutes
  ): TMinutes {
    const sig = computeMinutesSignature(detail);
    return this.minutesCache.getOrCompute(detail, sig, (): TMinutes => compute(detail));
  }

  getMinutesDebates(
    detail: Record<string, Object>,
    compute: (detail: Record<string, Object>) => TDebate[]
  ): TDebate[] {
    const sig = computeMinutesDebatesSignature(detail);
    return this.debatesCache.getOrCompute(detail, sig, (): TDebate[] => compute(detail));
  }

  getTranscriptMatches(
    detail: Record<string, Object>,
    query: string,
    bookmarksOnly: boolean,
    bookmarkLabel: string,
    computeView: (detail: Record<string, Object>) => TTranscript,
    findMatches: (view: TTranscript) => TMatchRow[],
    idOf: (row: TMatchRow) => string
  ): MemoizedTranscriptMatches<TMatchRow> {
    const baseSig = this.nextTranscriptSig(detail);
    const fullSig = baseSig + '|' + (bookmarksOnly ? '1' : '0') + '|' +
      String(bookmarkLabel.length) + ':' + bookmarkLabel + '|' + query;
    return this.matchesCache.getOrCompute(detail, fullSig, (): MemoizedTranscriptMatches<TMatchRow> => {
      const view = this.transcriptCache.getOrCompute(detail, baseSig, (): TTranscript => computeView(detail));
      const matches = findMatches(view);
      const matchIds = new Set<string>();
      for (let i = 0; i < matches.length; i++) {
        matchIds.add(idOf(matches[i]));
      }
      return { matches, matchIds };
    });
  }

  clear(): void {
    this.transcriptCache.clear();
    this.shownRowsCache.clear();
    this.minutesCache.clear();
    this.debatesCache.clear();
    this.matchesCache.clear();
  }

  transcriptStats(): MemoCacheStats { return this.transcriptCache.stats(); }
  shownRowsStats(): MemoCacheStats { return this.shownRowsCache.stats(); }
  minutesStats(): MemoCacheStats { return this.minutesCache.stats(); }
  debatesStats(): MemoCacheStats { return this.debatesCache.stats(); }
  matchesStats(): MemoCacheStats { return this.matchesCache.stats(); }
  transcriptSignatureCount(): number { return this.transcriptSigComputations; }
}

class IndexedCalendarEvent<TEvent> {
  readonly ev: TEvent;
  readonly inputIndex: number;

  constructor(ev: TEvent, inputIndex: number) {
    this.ev = ev;
    this.inputIndex = inputIndex;
  }
}

function compareIndexedCalendarEvents<TEvent>(
  a: IndexedCalendarEvent<TEvent>,
  b: IndexedCalendarEvent<TEvent>,
  getStartMs: (ev: TEvent) => number,
  isAllDay: (ev: TEvent) => boolean,
  getTitle: (ev: TEvent) => string
): number {
  if (isAllDay(a.ev) !== isAllDay(b.ev)) return isAllDay(a.ev) ? -1 : 1;
  if (getStartMs(a.ev) !== getStartMs(b.ev)) return getStartMs(a.ev) - getStartMs(b.ev);
  const titleCmp = getTitle(a.ev).localeCompare(getTitle(b.ev));
  return titleCmp !== 0 ? titleCmp : a.inputIndex - b.inputIndex;
}

/**
 * Immutable per-reactive-snapshot calendar todo index built once inside a `@Computed` getter.
 * Every calendar month-grid day cell and weekly 25x7 timeline slot performs pure O(1)
 * `Map.get()` lookups with zero per-cell hashing or dataset scanning.
 */
export class TodoCalendarAgendaIndex<TTodo> {
  readonly timeZone: string;
  private readonly byDay: Map<string, TTodo[]>;
  private readonly byDayHour: Map<string, Map<number, TTodo[]>>;
  private readonly dayKeyOf: (ms: number) => string;
  private readonly emptyTodos: TTodo[] = [];
  private readonly scannedCount: number;

  constructor(
    timeZone: string,
    byDay: Map<string, TTodo[]>,
    byDayHour: Map<string, Map<number, TTodo[]>>,
    dayKeyOf: (ms: number) => string,
    scannedCount: number
  ) {
    this.timeZone = timeZone;
    this.byDay = byDay;
    this.byDayHour = byDayHour;
    this.dayKeyOf = dayKeyOf;
    this.scannedCount = scannedCount;
  }

  forDay(dayMs: number): TTodo[] {
    return this.byDay.get(this.dayKeyOf(dayMs)) || this.emptyTodos;
  }

  forDayHour(dayMs: number, hour: number): TTodo[] {
    const hourMap = this.byDayHour.get(this.dayKeyOf(dayMs));
    if (!hourMap) return this.emptyTodos;
    return hourMap.get(hour) || this.emptyTodos;
  }

  scannedTodoCount(): number {
    return this.scannedCount;
  }
}

export function buildTodoCalendarAgendaIndex<TTodo>(
  rows: ReadonlyArray<TTodo>,
  timeZone: string,
  dayKeyOf: (ms: number) => string,
  getDue: (item: TTodo) => number,
  getDueAt: (item: TTodo) => string,
  isDone: (item: TTodo) => boolean,
  getTitle: (item: TTodo) => string
): TodoCalendarAgendaIndex<TTodo> {
  const byDay = new Map<string, TTodo[]>();
  for (let i = 0; i < rows.length; i++) {
    const item = rows[i];
    const due = getDue(item);
    if (!Number.isFinite(due)) continue;
    const key = dayKeyOf(due);
    let bucket = byDay.get(key);
    if (!bucket) {
      bucket = [];
      byDay.set(key, bucket);
    }
    bucket.push(item);
  }
  const byDayHour = new Map<string, Map<number, TTodo[]>>();
  byDay.forEach((bucket: TTodo[], key: string) => {
    if (bucket.length > 1) {
      bucket.sort((a: TTodo, b: TTodo): number =>
        Number(!!getDueAt(a)) - Number(!!getDueAt(b)) ||
        getDue(a) - getDue(b) ||
        Number(isDone(a)) - Number(isDone(b)) ||
        getTitle(a).localeCompare(getTitle(b))
      );
    }
    const hourMap = new Map<number, TTodo[]>();
    for (let i = 0; i < bucket.length; i++) {
      const item = bucket[i];
      const bucketHour = !!getDueAt(item) ? new Date(getDue(item)).getHours() : -1;
      let hourBucket = hourMap.get(bucketHour);
      if (!hourBucket) {
        hourBucket = [];
        hourMap.set(bucketHour, hourBucket);
      }
      hourBucket.push(item);
    }
    byDayHour.set(key, hourMap);
  });
  return new TodoCalendarAgendaIndex<TTodo>(timeZone, byDay, byDayHour, dayKeyOf, rows.length);
}

const MAX_PREEXPAND_EVENT_SPAN_DAYS: number = 400;
const DAY_MS_UPPER_BOUND: number = 25 * 60 * 60 * 1000;

function appendIndexedEvent<TEvent>(
  buckets: Map<string, IndexedCalendarEvent<TEvent>[]>,
  key: string,
  entry: IndexedCalendarEvent<TEvent>
): void {
  let bucket = buckets.get(key);
  if (!bucket) {
    bucket = [];
    buckets.set(key, bucket);
  }
  bucket.push(entry);
}

/**
 * Per-reactive-snapshot calendar system-event index built once inside a `@Computed` getter.
 * Single-day and multi-day events (up to 400 spanned days) are always pre-expanded, sorted
 * with exact `[multi, single]` input-order tie parity, and indexed into `resolvedByDay` +
 * `resolvedByDayHour` upfront so every `forDay` and `forDayHour` call on normal days is a
 * pure O(1) `Map.get()`. Pathological >400-day events track `[minOverflowStart, maxOverflowEnd]`
 * so unrelated days still bypass overflow scanning completely.
 */
export class TodoCalendarEventsIndex<TEvent> {
  private readonly enabled: boolean;
  private readonly dayBuckets: Map<string, IndexedCalendarEvent<TEvent>[]>;
  private readonly overflowMultiDayEvents: IndexedCalendarEvent<TEvent>[];
  private readonly minOverflowStart: number;
  private readonly maxOverflowEnd: number;
  private readonly resolvedByDay: Map<string, TEvent[]>;
  private readonly resolvedByDayHour: Map<string, Map<number, TEvent[]>>;
  private readonly overflowResolvedByDay: Map<string, TEvent[]> = new Map<string, TEvent[]>();
  private readonly overflowResolvedByDayHour: Map<string, Map<number, TEvent[]>> = new Map<string, Map<number, TEvent[]>>();
  private readonly dayKeyOf: (ms: number) => string;
  private readonly dayStartOf: (ms: number) => number;
  private readonly getStartMs: (ev: TEvent) => number;
  private readonly getEndMs: (ev: TEvent) => number;
  private readonly isAllDay: (ev: TEvent) => boolean;
  private readonly getTitle: (ev: TEvent) => string;
  private readonly emptyEvents: TEvent[] = [];
  private readonly emptyHourMap: Map<number, TEvent[]> = new Map<number, TEvent[]>();
  private readonly scannedCount: number;

  constructor(
    enabled: boolean,
    dayBuckets: Map<string, IndexedCalendarEvent<TEvent>[]>,
    overflowMultiDayEvents: IndexedCalendarEvent<TEvent>[],
    minOverflowStart: number,
    maxOverflowEnd: number,
    resolvedByDay: Map<string, TEvent[]>,
    resolvedByDayHour: Map<string, Map<number, TEvent[]>>,
    dayKeyOf: (ms: number) => string,
    dayStartOf: (ms: number) => number,
    getStartMs: (ev: TEvent) => number,
    getEndMs: (ev: TEvent) => number,
    isAllDay: (ev: TEvent) => boolean,
    getTitle: (ev: TEvent) => string,
    scannedCount: number
  ) {
    this.enabled = enabled;
    this.dayBuckets = dayBuckets;
    this.overflowMultiDayEvents = overflowMultiDayEvents;
    this.minOverflowStart = minOverflowStart;
    this.maxOverflowEnd = maxOverflowEnd;
    this.resolvedByDay = resolvedByDay;
    this.resolvedByDayHour = resolvedByDayHour;
    this.dayKeyOf = dayKeyOf;
    this.dayStartOf = dayStartOf;
    this.getStartMs = getStartMs;
    this.getEndMs = getEndMs;
    this.isAllDay = isAllDay;
    this.getTitle = getTitle;
    this.scannedCount = scannedCount;
  }

  forDay(dayMs: number): TEvent[] {
    if (!this.enabled) return this.emptyEvents;
    const key = this.dayKeyOf(dayMs);
    if (this.overflowMultiDayEvents.length === 0) {
      return this.resolvedByDay.get(key) || this.emptyEvents;
    }

    const start = this.dayStartOf(dayMs);
    const nextDay = new Date(start);
    nextDay.setDate(nextDay.getDate() + 1);
    nextDay.setHours(0, 0, 0, 0);
    const end = nextDay.getTime();
    if (end <= this.minOverflowStart || start >= this.maxOverflowEnd) {
      return this.resolvedByDay.get(key) || this.emptyEvents;
    }

    const cached = this.overflowResolvedByDay.get(key);
    if (cached) return cached;

    let matchedOverflow: IndexedCalendarEvent<TEvent>[] | null = null;
    for (let i = 0; i < this.overflowMultiDayEvents.length; i++) {
      const entry = this.overflowMultiDayEvents[i];
      const evStart = this.getStartMs(entry.ev);
      const rawEnd = this.getEndMs(entry.ev);
      const evEnd = Number.isFinite(rawEnd) && rawEnd > evStart ? rawEnd : evStart + 1;
      if (evStart < end && evEnd > start) {
        if (!matchedOverflow) matchedOverflow = [];
        matchedOverflow.push(entry);
      }
    }
    if (!matchedOverflow) {
      const result = this.resolvedByDay.get(key) || this.emptyEvents;
      this.overflowResolvedByDay.set(key, result);
      return result;
    }
    const base = this.dayBuckets.get(key);
    const merged = base ? base.concat(matchedOverflow) : matchedOverflow.slice();
    merged.sort((a: IndexedCalendarEvent<TEvent>, b: IndexedCalendarEvent<TEvent>): number =>
      compareIndexedCalendarEvents(a, b, this.getStartMs, this.isAllDay, this.getTitle)
    );
    const result = merged.map((item: IndexedCalendarEvent<TEvent>): TEvent => item.ev);
    this.overflowResolvedByDay.set(key, result);
    return result;
  }

  forDayHour(dayMs: number, hour: number): TEvent[] {
    if (!this.enabled) return this.emptyEvents;
    const key = this.dayKeyOf(dayMs);
    if (this.overflowMultiDayEvents.length === 0) {
      const precomputed = this.resolvedByDayHour.get(key);
      return precomputed ? (precomputed.get(hour) || this.emptyEvents) : this.emptyEvents;
    }

    const start = this.dayStartOf(dayMs);
    const nextDay = new Date(start);
    nextDay.setDate(nextDay.getDate() + 1);
    nextDay.setHours(0, 0, 0, 0);
    const end = nextDay.getTime();
    if (end <= this.minOverflowStart || start >= this.maxOverflowEnd) {
      const precomputed = this.resolvedByDayHour.get(key);
      return precomputed ? (precomputed.get(hour) || this.emptyEvents) : this.emptyEvents;
    }

    let hourMap = this.overflowResolvedByDayHour.get(key);
    if (!hourMap) {
      const dayEvents = this.forDay(dayMs);
      if (dayEvents.length === 0) {
        this.overflowResolvedByDayHour.set(key, this.emptyHourMap);
        return this.emptyEvents;
      }
      const precomputedDay = this.resolvedByDay.get(key);
      if (precomputedDay && dayEvents === precomputedDay) {
        hourMap = this.resolvedByDayHour.get(key) || this.emptyHourMap;
      } else {
        hourMap = new Map<number, TEvent[]>();
        for (let i = 0; i < dayEvents.length; i++) {
          const ev = dayEvents[i];
          const bucketHour = this.isAllDay(ev) ? -1 : new Date(this.getStartMs(ev)).getHours();
          let bucket = hourMap.get(bucketHour);
          if (!bucket) {
            bucket = [];
            hourMap.set(bucketHour, bucket);
          }
          bucket.push(ev);
        }
      }
      this.overflowResolvedByDayHour.set(key, hourMap);
    }
    return hourMap.get(hour) || this.emptyEvents;
  }

  scannedEventCount(): number {
    return this.scannedCount;
  }
}

export function buildTodoCalendarEventsIndex<TEvent>(
  showSystemEvents: boolean,
  events: ReadonlyArray<TEvent>,
  dayKeyOf: (ms: number) => string,
  dayStartOf: (ms: number) => number,
  getStartMs: (ev: TEvent) => number,
  getEndMs: (ev: TEvent) => number,
  isAllDay: (ev: TEvent) => boolean,
  getTitle: (ev: TEvent) => string
): TodoCalendarEventsIndex<TEvent> {
  const dayBuckets = new Map<string, IndexedCalendarEvent<TEvent>[]>();
  const overflowMulti: IndexedCalendarEvent<TEvent>[] = [];
  let minOverflowStart: number = Number.POSITIVE_INFINITY;
  let maxOverflowEnd: number = Number.NEGATIVE_INFINITY;
  const resolvedByDay = new Map<string, TEvent[]>();
  const resolvedByDayHour = new Map<string, Map<number, TEvent[]>>();

  if (!showSystemEvents || events.length === 0) {
    return new TodoCalendarEventsIndex<TEvent>(
      false,
      dayBuckets,
      overflowMulti,
      minOverflowStart,
      maxOverflowEnd,
      resolvedByDay,
      resolvedByDayHour,
      dayKeyOf,
      dayStartOf,
      getStartMs,
      getEndMs,
      isAllDay,
      getTitle,
      0
    );
  }

  for (let i = 0; i < events.length; i++) {
    const ev = events[i];
    const startMs = getStartMs(ev);
    if (!Number.isFinite(startMs)) continue;
    const rawEnd = getEndMs(ev);
    const evEnd = Number.isFinite(rawEnd) && rawEnd > startMs ? rawEnd : startMs + 1;
    const startDay = dayStartOf(startMs);
    const endDay = dayStartOf(evEnd - 1);
    const indexed = new IndexedCalendarEvent<TEvent>(ev, i);
    if (startDay === endDay) {
      appendIndexedEvent(dayBuckets, dayKeyOf(startDay), indexed);
    } else if (endDay - startDay <= MAX_PREEXPAND_EVENT_SPAN_DAYS * DAY_MS_UPPER_BOUND) {
      const cursor = new Date(startDay);
      cursor.setHours(0, 0, 0, 0);
      const expandedKeys: string[] = [];
      let overflowed = false;
      while (cursor.getTime() <= endDay) {
        if (expandedKeys.length >= MAX_PREEXPAND_EVENT_SPAN_DAYS) {
          overflowed = true;
          break;
        }
        expandedKeys.push(dayKeyOf(cursor.getTime()));
        cursor.setDate(cursor.getDate() + 1);
        cursor.setHours(0, 0, 0, 0);
      }
      if (overflowed) {
        if (startMs < minOverflowStart) minOverflowStart = startMs;
        if (evEnd > maxOverflowEnd) maxOverflowEnd = evEnd;
        overflowMulti.push(indexed);
      } else {
        for (let k = 0; k < expandedKeys.length; k++) {
          appendIndexedEvent(dayBuckets, expandedKeys[k], indexed);
        }
      }
    } else {
      if (startMs < minOverflowStart) minOverflowStart = startMs;
      if (evEnd > maxOverflowEnd) maxOverflowEnd = evEnd;
      overflowMulti.push(indexed);
    }
  }

  dayBuckets.forEach((bucket: IndexedCalendarEvent<TEvent>[], key: string) => {
    if (bucket.length > 1) {
      bucket.sort((a: IndexedCalendarEvent<TEvent>, b: IndexedCalendarEvent<TEvent>): number =>
        compareIndexedCalendarEvents(a, b, getStartMs, isAllDay, getTitle)
      );
    }
    const plain: TEvent[] = [];
    const hourMap = new Map<number, TEvent[]>();
    for (let i = 0; i < bucket.length; i++) {
      const ev = bucket[i].ev;
      plain.push(ev);
      const bucketHour = isAllDay(ev) ? -1 : new Date(getStartMs(ev)).getHours();
      let hourBucket = hourMap.get(bucketHour);
      if (!hourBucket) {
        hourBucket = [];
        hourMap.set(bucketHour, hourBucket);
      }
      hourBucket.push(ev);
    }
    resolvedByDay.set(key, plain);
    resolvedByDayHour.set(key, hourMap);
  });

  return new TodoCalendarEventsIndex<TEvent>(
    true,
    dayBuckets,
    overflowMulti,
    minOverflowStart,
    maxOverflowEnd,
    resolvedByDay,
    resolvedByDayHour,
    dayKeyOf,
    dayStartOf,
    getStartMs,
    getEndMs,
    isAllDay,
    getTitle,
    events.length
  );
}

export type HistoryVirtualEntryKind = 'day_header' | 'single' | 'run';

export interface HistoryVirtualEntry<TGroup, TItem, TRun> {
  readonly kind: HistoryVirtualEntryKind;
  readonly key: string;
  readonly isToday: boolean;
  readonly indented: boolean;
  readonly first: boolean;
  readonly group?: TGroup;
  readonly item?: TItem;
  readonly run?: TRun;
}

export interface HistoryItemFingerprintFields {
  readonly kind: string;
  readonly interactionKind: string;
  readonly stateKind: string;
  readonly title: string;
  readonly untitledFallbackKey: string;
  readonly summary: string;
  readonly at: string;
  readonly timestampMs: number;
  readonly outcomeKind: string;
  readonly outcomeInline: string;
  readonly answersText: string;
  readonly answeredVia: string;
  readonly held: boolean;
  readonly heldReasonKey: string;
  readonly runStatus: string;
  readonly sourceLabel: string;
  readonly sourceIsMainChat: boolean;
  readonly recordingId: string;
  readonly deliveryBadgeTone: string;
  readonly deliveryBadgeLabelKey: string;
  readonly fallbackBadgeTone: string;
  readonly fallbackBadgeLabelKey: string;
  readonly fallbackBadgeChannel: string;
}

export interface HistoryRunFingerprintFields {
  readonly taskTitle: string;
  readonly itemCount: number;
  readonly at: string;
  readonly timestampMs: number;
}

export interface HistoryDayFingerprintFields {
  readonly at: string;
  readonly timestampMs: number;
}

/**
 * Computes a deterministic LazyForEach key covering every non-volatile rendered field of a
 * virtualized notification row while strictly excluding volatile UI state (`tickerMs`,
 * `focusedEntryId`, `pressedId`, `expandedRunIds`, `activeRecordings`, `fontScale`, `isCompactSlab`).
 */
export function computeHistoryVirtualEntryKey<TGroup, TItem, TRun>(
  entry: HistoryVirtualEntry<TGroup, TItem, TRun>,
  dayFieldsOf: (group: TGroup) => HistoryDayFingerprintFields,
  runFieldsOf: (run: TRun) => HistoryRunFingerprintFields,
  itemFieldsOf: (item: TItem) => HistoryItemFingerprintFields
): string {
  const state = new DualHashState();
  state.feedInt(entry.isToday ? 1 : 0);
  state.feedInt(entry.indented ? 1 : 0);
  state.feedInt(entry.first ? 1 : 0);
  if (entry.kind === 'day_header' && entry.group !== undefined) {
    const df = dayFieldsOf(entry.group);
    state.feedString(df.at);
    state.feedNumber(df.timestampMs);
    return entry.key + ':' + state.digest();
  }
  if (entry.kind === 'run' && entry.run !== undefined) {
    const rf = runFieldsOf(entry.run);
    state.feedString(rf.taskTitle);
    state.feedInt(rf.itemCount);
    state.feedString(rf.at);
    state.feedNumber(rf.timestampMs);
    return entry.key + ':' + state.digest();
  }
  if (entry.item !== undefined) {
    const f = itemFieldsOf(entry.item);
    state.feedString(f.kind);
    state.feedString(f.interactionKind);
    state.feedString(f.stateKind);
    state.feedString(f.title);
    state.feedString(f.untitledFallbackKey);
    state.feedString(f.summary);
    state.feedString(f.at);
    state.feedNumber(f.timestampMs);
    state.feedString(f.outcomeKind);
    state.feedString(f.outcomeInline);
    state.feedString(f.answersText);
    state.feedString(f.answeredVia);
    state.feedInt(f.held ? 1 : 0);
    state.feedString(f.heldReasonKey);
    state.feedString(f.runStatus);
    state.feedString(f.sourceLabel);
    state.feedInt(f.sourceIsMainChat ? 1 : 0);
    state.feedString(f.recordingId);
    state.feedString(f.deliveryBadgeTone);
    state.feedString(f.deliveryBadgeLabelKey);
    state.feedString(f.fallbackBadgeTone);
    state.feedString(f.fallbackBadgeLabelKey);
    state.feedString(f.fallbackBadgeChannel);
    return entry.key + ':' + state.digest();
  }
  return entry.key + ':' + state.digest();
}

/**
 * Flattens grouped notification history days and expanded routine runs into a single
 * virtualizable array with purely stable identity keys (no relative clock, focus,
 * press, recording-stopping, or fontScale state baked into keys).
 */
export function flattenHistoryDayGroups<TGroup, TRow, TItem, TRun>(
  days: ReadonlyArray<TGroup>,
  expandedRunIds: ReadonlyArray<string>,
  dayKeyOf: (group: TGroup) => string,
  isTodayOf: (group: TGroup) => boolean,
  rowsOf: (group: TGroup) => ReadonlyArray<TRow>,
  isRunRow: (row: TRow) => boolean,
  singleItemOf: (row: TRow) => TItem | undefined,
  runOf: (row: TRow) => TRun | undefined,
  itemIdOf: (item: TItem) => string,
  runIdOf: (run: TRun) => string,
  runItemsOf: (run: TRun) => ReadonlyArray<TItem>
): HistoryVirtualEntry<TGroup, TItem, TRun>[] {
  const expanded = new Set<string>(expandedRunIds);
  const out: HistoryVirtualEntry<TGroup, TItem, TRun>[] = [];
  for (let d = 0; d < days.length; d++) {
    const group = days[d];
    const dayKey = dayKeyOf(group);
    const isToday = isTodayOf(group);
    out.push({
      kind: 'day_header',
      key: 'day:' + dayKey,
      isToday,
      indented: false,
      first: d === 0,
      group
    });
    const rows = rowsOf(group);
    for (let r = 0; r < rows.length; r++) {
      const row = rows[r];
      if (isRunRow(row)) {
        const run = runOf(row);
        if (!run) continue;
        const runId = runIdOf(run);
        out.push({
          kind: 'run',
          key: 'r:' + runId,
          isToday,
          indented: false,
          first: false,
          run
        });
        if (expanded.has(runId)) {
          const children = runItemsOf(run);
          for (let c = 0; c < children.length; c++) {
            const child = children[c];
            out.push({
              kind: 'single',
              key: 'rc:' + runId + ':' + itemIdOf(child),
              isToday,
              indented: true,
              first: false,
              item: child
            });
          }
        }
      } else {
        const item = singleItemOf(row);
        if (item !== undefined) {
          out.push({
            kind: 'single',
            key: 's:' + itemIdOf(item),
            isToday,
            indented: false,
            first: false,
            item
          });
        }
      }
    }
  }
  return out;
}

/**
 * Finds the exact flat virtual list index for a focused history item id.
 * Prefers the direct single/child row when present; falls back to the parent run row.
 */
export function findHistoryVirtualEntryIndex<TGroup, TItem, TRun>(
  entries: ReadonlyArray<HistoryVirtualEntry<TGroup, TItem, TRun>>,
  targetId: string,
  itemIdOf: (item: TItem) => string,
  runItemsOf: (run: TRun) => ReadonlyArray<TItem>
): number {
  let runFallback = -1;
  for (let i = 0; i < entries.length; i++) {
    const entry = entries[i];
    if (entry.kind === 'single' && entry.item !== undefined && itemIdOf(entry.item) === targetId) {
      return i;
    }
    if (entry.kind === 'run' && entry.run !== undefined && runFallback < 0) {
      const children = runItemsOf(entry.run);
      for (let c = 0; c < children.length; c++) {
        if (itemIdOf(children[c]) === targetId) {
          runFallback = i;
          break;
        }
      }
    }
  }
  return runFallback;
}
