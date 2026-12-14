// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SidebarDirectionEntry } from "./direction-conversations";
import type { DirectionTree } from "./direction-tree";
import { directionActivityTimeMs, indexSessionActivityMs } from "./sidebar-directions";
import {
  compareStabilizedItems,
  DEFAULT_TIME_SORT,
  DIRECTIONS_ORDER_DEFAULT,
  DIRECTIONS_ORDER_KEY,
  getDirectionsOrder,
  getSidebarTimeSort,
  isDefaultTimeSort,
  parseDirectionsOrder,
  parseTimeSortPrefs,
  refreshSidebarTimeOrder,
  resetDirectionsOrder,
  resetSidebarTimeSort,
  serializeTimeSortPrefs,
  setDirectionsOrder,
  setSidebarTimeSort,
  sortStabilizedByTime,
  TIME_SORT_BUCKET_DEFAULT,
  TIME_SORT_KEY,
  TIME_SORT_REFRESH_DEFAULT,
  timeBucketMs,
  useStabilizedTimeOrder,
  type TimeSortBucket,
  type TimeSortRefresh,
} from "./sidebar-time-sort";
import type { Session } from "./types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

beforeEach(() => {
  localStorage.clear();
  resetDirectionsOrder();
  resetSidebarTimeSort();
});

afterEach(() => {
  localStorage.clear();
  resetDirectionsOrder();
  resetSidebarTimeSort();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("sidebar-time-sort browser preferences", () => {
  it("defaults to manual directions order and stabilized sorting off without writing localStorage", () => {
    expect(DIRECTIONS_ORDER_DEFAULT).toBe("manual");
    expect(getDirectionsOrder()).toBe("manual");
    expect(localStorage.getItem(DIRECTIONS_ORDER_KEY)).toBeNull();

    expect(DEFAULT_TIME_SORT).toEqual({
      enabled: false,
      bucket: "hour",
      refresh: "1m",
    });
    expect(TIME_SORT_BUCKET_DEFAULT).toBe("hour");
    expect(TIME_SORT_REFRESH_DEFAULT).toBe("1m");
    expect(getSidebarTimeSort()).toEqual(DEFAULT_TIME_SORT);
    expect(isDefaultTimeSort(getSidebarTimeSort())).toBe(true);
    expect(localStorage.getItem(TIME_SORT_KEY)).toBeNull();
  });

  it("persists non-default preferences, omits/removes storage at defaults, and parses invalid values safely", () => {
    setDirectionsOrder("recent");
    expect(getDirectionsOrder()).toBe("recent");
    expect(localStorage.getItem(DIRECTIONS_ORDER_KEY)).toBe("recent");

    setDirectionsOrder("manual");
    expect(getDirectionsOrder()).toBe("manual");
    expect(localStorage.getItem(DIRECTIONS_ORDER_KEY)).toBeNull();

    expect(parseDirectionsOrder(null)).toBe("manual");
    expect(parseDirectionsOrder("unknown")).toBe("manual");
    expect(parseDirectionsOrder("recent")).toBe("recent");

    setSidebarTimeSort({ enabled: true });
    expect(getSidebarTimeSort()).toEqual({ enabled: true, bucket: "hour", refresh: "1m" });
    expect(localStorage.getItem(TIME_SORT_KEY)).toBe('{"enabled":true}');

    setSidebarTimeSort({ bucket: "day", refresh: "5m" });
    expect(getSidebarTimeSort()).toEqual({ enabled: true, bucket: "day", refresh: "5m" });
    expect(localStorage.getItem(TIME_SORT_KEY)).toBe('{"enabled":true,"bucket":"day","refresh":"5m"}');

    const prev = resetSidebarTimeSort();
    expect(prev).toEqual({ enabled: true, bucket: "day", refresh: "5m" });
    expect(getSidebarTimeSort()).toEqual(DEFAULT_TIME_SORT);
    expect(localStorage.getItem(TIME_SORT_KEY)).toBeNull();

    expect(serializeTimeSortPrefs(DEFAULT_TIME_SORT)).toBeNull();
    expect(parseTimeSortPrefs(null)).toEqual(DEFAULT_TIME_SORT);
    expect(parseTimeSortPrefs("not-json")).toEqual(DEFAULT_TIME_SORT);
    expect(parseTimeSortPrefs('{"enabled":true,"bucket":"bogus","refresh":"99s"}')).toEqual({
      enabled: true,
      bucket: "hour",
      refresh: "1m",
    });
  });

  it("syncs updates and storage clears across tabs via storage events", () => {
    localStorage.setItem(DIRECTIONS_ORDER_KEY, "recent");
    window.dispatchEvent(new StorageEvent("storage", { key: DIRECTIONS_ORDER_KEY }));
    expect(getDirectionsOrder()).toBe("recent");

    localStorage.setItem(TIME_SORT_KEY, '{"enabled":true,"bucket":"minute","refresh":"manual"}');
    window.dispatchEvent(new StorageEvent("storage", { key: TIME_SORT_KEY }));
    expect(getSidebarTimeSort()).toEqual({ enabled: true, bucket: "minute", refresh: "manual" });

    localStorage.clear();
    window.dispatchEvent(new StorageEvent("storage", { key: null }));
    expect(getDirectionsOrder()).toBe("manual");
    expect(getSidebarTimeSort()).toEqual(DEFAULT_TIME_SORT);
  });
});

describe("time bucketing and stable intra-bucket ordering", () => {
  it("quantizes timestamps cleanly across day, hour, minute, and exact granularities", () => {
    const localMorning = new Date(2026, 11, 10, 9, 15, 30, 250).getTime();
    const localEvening = new Date(2026, 11, 10, 21, 45, 10, 500).getTime();
    const nextDay = new Date(2026, 11, 11, 0, 5, 0, 0).getTime();

    expect(timeBucketMs(localMorning, "day")).toBe(timeBucketMs(localEvening, "day"));
    expect(timeBucketMs(nextDay, "day")).toBeGreaterThan(timeBucketMs(localEvening, "day"));

    const h10a = "2026-12-10T10:05:12.100Z";
    const h10b = "2026-12-10T10:58:59.900Z";
    const h11 = "2026-12-10T11:00:00.000Z";
    expect(timeBucketMs(h10a, "hour")).toBe(timeBucketMs(h10b, "hour"));
    expect(timeBucketMs(h11, "hour")).toBeGreaterThan(timeBucketMs(h10b, "hour"));

    const m10a = "2026-12-10T10:05:01.000Z";
    const m10b = "2026-12-10T10:05:59.999Z";
    const m11 = "2026-12-10T10:06:00.000Z";
    expect(timeBucketMs(m10a, "minute")).toBe(timeBucketMs(m10b, "minute"));
    expect(timeBucketMs(m11, "minute")).toBeGreaterThan(timeBucketMs(m10b, "minute"));

    expect(timeBucketMs(m10b, "exact")).toBeGreaterThan(timeBucketMs(m10a, "exact"));
    expect(timeBucketMs("", "hour")).toBe(0);
    expect(timeBucketMs(undefined, "day")).toBe(0);
  });

  it("preserves intra-bucket relative order under concurrent updates and slots new items cleanly", () => {
    type Item = { id: string; at: string };
    const initial: Item[] = [
      { id: "a", at: "2026-12-10T10:05:00Z" },
      { id: "b", at: "2026-12-10T10:15:00Z" },
      { id: "c", at: "2026-12-10T09:50:00Z" },
    ];
    // Initial render with empty prevOrder sorts newest first.
    const first = sortStabilizedByTime(initial, (x) => x.id, (x) => x.at, "hour", new Map());
    expect(first.map((x) => x.id)).toEqual(["b", "a", "c"]);

    const prevOrder = new Map(first.map((x, idx) => [x.id, idx]));

    // Concurrent update within the same 10:00 hour bucket: `a` becomes newer than `b` by exact ms,
    // but both stay in the 10:00 bucket so `b` and `a` MUST NOT swap places.
    const sameBucketUpdate: Item[] = [
      { id: "a", at: "2026-12-10T10:40:00Z" },
      { id: "b", at: "2026-12-10T10:15:00Z" },
      { id: "c", at: "2026-12-10T09:50:00Z" },
    ];
    const stable = sortStabilizedByTime(sameBucketUpdate, (x) => x.id, (x) => x.at, "hour", prevOrder);
    expect(stable.map((x) => x.id)).toEqual(["b", "a", "c"]);

    // New item `d` enters the 10:00 bucket without jittering existing siblings `b` and `a`.
    const withNew: Item[] = [
      ...sameBucketUpdate,
      { id: "d", at: "2026-12-10T10:42:00Z" },
    ];
    const slotted = sortStabilizedByTime(withNew, (x) => x.id, (x) => x.at, "hour", prevOrder);
    expect(slotted.map((x) => x.id)).toEqual(["d", "b", "a", "c"]);

    // Crossing into a newer hour bucket promotes `a` above `b`.
    const promoted: Item[] = [
      { id: "a", at: "2026-12-10T11:02:00Z" },
      { id: "b", at: "2026-12-10T10:15:00Z" },
      { id: "c", at: "2026-12-10T09:50:00Z" },
    ];
    const next = sortStabilizedByTime(promoted, (x) => x.id, (x) => x.at, "hour", prevOrder);
    expect(next.map((x) => x.id)).toEqual(["a", "b", "c"]);

    // Comparator is transitive across new and existing items in the same bucket.
    const keys = [
      { id: "b", timeMs: Date.parse("2026-12-10T10:15:00Z") },
      { id: "a", timeMs: Date.parse("2026-12-10T10:40:00Z") },
      { id: "d", timeMs: Date.parse("2026-12-10T10:20:00Z") },
    ];
    expect(compareStabilizedItems(keys[2]!, keys[0]!, "hour", prevOrder)).toBeLessThan(0);
    expect(compareStabilizedItems(keys[0]!, keys[1]!, "hour", prevOrder)).toBeLessThan(0);
    expect(compareStabilizedItems(keys[2]!, keys[1]!, "hour", prevOrder)).toBeLessThan(0);
  });
});

describe("useStabilizedTimeOrder refresh cadence, hover hold, live status, and manual refresh", () => {
  type Row = { id: string; at: string; status: string };
  let host: HTMLDivElement;
  let root: Root;

  function Probe({
    rows,
    enabled,
    bucket,
    refresh,
    frozen,
    out,
  }: {
    rows: readonly Row[];
    enabled: boolean;
    bucket: TimeSortBucket;
    refresh: TimeSortRefresh;
    frozen: boolean;
    out: { current: readonly Row[] };
  }) {
    out.current = useStabilizedTimeOrder(rows, (r) => r.id, (r) => r.at, {
      enabled,
      bucket,
      refresh,
      frozen,
    });
    return null;
  }

  beforeEach(() => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  it("throttles list order refreshes across 30s/1m/5m/manual while updating live row status immediately", () => {
    vi.useFakeTimers();
    const out: { current: readonly Row[] } = { current: [] };
    const render = (rows: Row[], opts: { enabled?: boolean; bucket?: TimeSortBucket; refresh?: TimeSortRefresh; frozen?: boolean } = {}) => {
      act(() => {
        root.render(
          createElement(Probe, {
            rows,
            enabled: opts.enabled ?? true,
            bucket: opts.bucket ?? "hour",
            refresh: opts.refresh ?? "1m",
            frozen: opts.frozen ?? false,
            out,
          }),
        );
      });
    };

    const initial: Row[] = [
      { id: "a", at: "2026-12-10T10:05:00Z", status: "idle" },
      { id: "b", at: "2026-12-10T10:15:00Z", status: "idle" },
    ];
    render(initial, { refresh: "1m" });
    expect(out.current.map((r) => r.id)).toEqual(["b", "a"]);

    // `a` jumps to 11:05 and becomes working: status updates LIVE, order waits for the 1m tick.
    const moved: Row[] = [
      { id: "a", at: "2026-12-10T11:05:00Z", status: "working" },
      { id: "b", at: "2026-12-10T10:15:00Z", status: "idle" },
    ];
    render(moved, { refresh: "1m" });
    expect(out.current.map((r) => r.id)).toEqual(["b", "a"]);
    expect(out.current.find((r) => r.id === "a")?.status).toBe("working");

    // 30s elapsed is not enough for 1m refresh.
    act(() => { vi.advanceTimersByTime(30_000); });
    expect(out.current.map((r) => r.id)).toEqual(["b", "a"]);

    // At 60s, the 1m tick fires and refreshes the ordering snapshot.
    act(() => { vi.advanceTimersByTime(30_000); });
    expect(out.current.map((r) => r.id)).toEqual(["a", "b"]);

    // Switch to 30s cadence while hovered (frozen = true): tick is deferred until hover ends.
    const movedAgain: Row[] = [
      { id: "a", at: "2026-12-10T11:05:00Z", status: "idle" },
      { id: "b", at: "2026-12-10T12:10:00Z", status: "needs_you" },
    ];
    render(movedAgain, { refresh: "30s", frozen: true });
    // Note: switching refresh from 1m -> 30s refreshed immediately, so test deferral on the next update:
    const movedWhileHovered: Row[] = [
      { id: "a", at: "2026-12-10T13:05:00Z", status: "working" },
      { id: "b", at: "2026-12-10T12:10:00Z", status: "needs_you" },
    ];
    render(movedWhileHovered, { refresh: "30s", frozen: true });
    expect(out.current.map((r) => r.id)).toEqual(["b", "a"]);
    act(() => { vi.advanceTimersByTime(30_000); });
    // Still frozen because pointer/focus is holding the sidebar.
    expect(out.current.map((r) => r.id)).toEqual(["b", "a"]);
    // Releasing hover flushes the deferred tick immediately.
    render(movedWhileHovered, { refresh: "30s", frozen: false });
    expect(out.current.map((r) => r.id)).toEqual(["a", "b"]);

    // Manual-only cadence never auto-reorders, even after 10 minutes, until refreshSidebarTimeOrder() runs.
    render(movedWhileHovered, { refresh: "manual", frozen: true });
    const manualUpdate: Row[] = [
      { id: "a", at: "2026-12-10T13:05:00Z", status: "idle" },
      { id: "b", at: "2026-12-10T15:00:00Z", status: "working" },
    ];
    render(manualUpdate, { refresh: "manual", frozen: true });
    act(() => { vi.advanceTimersByTime(600_000); });
    expect(out.current.map((r) => r.id)).toEqual(["a", "b"]);
    // Manual refresh applies immediately even while frozen (user clicked "Refresh order now" in menu).
    act(() => { refreshSidebarTimeOrder(); });
    expect(out.current.map((r) => r.id)).toEqual(["b", "a"]);
  });

  it("supports 5m cadence and keeps passthrough intact when disabled", () => {
    vi.useFakeTimers();
    const out: { current: readonly Row[] } = { current: [] };
    const rowsA: Row[] = [
      { id: "a", at: "2026-12-10T10:00:00Z", status: "idle" },
      { id: "b", at: "2026-12-10T11:00:00Z", status: "idle" },
    ];
    act(() => {
      root.render(createElement(Probe, { rows: rowsA, enabled: false, bucket: "hour", refresh: "5m", frozen: false, out }));
    });
    // Disabled returns the original input order untouched.
    expect(out.current).toBe(rowsA);

    act(() => {
      root.render(createElement(Probe, { rows: rowsA, enabled: true, bucket: "hour", refresh: "5m", frozen: false, out }));
    });
    expect(out.current.map((r) => r.id)).toEqual(["b", "a"]);

    const rowsB: Row[] = [
      { id: "a", at: "2026-12-10T12:00:00Z", status: "working" },
      { id: "b", at: "2026-12-10T11:00:00Z", status: "idle" },
    ];
    act(() => {
      root.render(createElement(Probe, { rows: rowsB, enabled: true, bucket: "hour", refresh: "5m", frozen: false, out }));
    });
    act(() => { vi.advanceTimersByTime(240_000); });
    expect(out.current.map((r) => r.id)).toEqual(["b", "a"]);
    act(() => { vi.advanceTimersByTime(60_000); });
    expect(out.current.map((r) => r.id)).toEqual(["a", "b"]);
  });
});

describe("directionActivityTimeMs", () => {
  const session = (machine_id: string, session_id: string, updated_at: string): Session => ({
    machine_id,
    session_id,
    title: session_id,
    cwd: "/work",
    status: "idle",
    state: "idle",
    updated_at,
  });

  it("picks the newest timestamp across direction conversation, external session, filed sessions, and task agents", () => {
    const entries: SidebarDirectionEntry[] = [
      { id: "dir-conv", conversation: session("hub", "dir-conv", "2026-12-10T09:00:00Z") },
      { id: "dir-subtree", conversation: session("hub", "dir-subtree", "2026-12-10T08:00:00Z") },
      { id: "dir-ext", external: { external: true, machine_id: "mac", session_id: "ext-1" } },
    ];
    const tree: DirectionTree = {
      directions: [
        {
          id: "dir-subtree",
          name: "Subtree",
          counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
          running: true,
          sessions: [{ machine_id: "mac", session_id: "filed-1", title: "Filed", source: "leader", at: "2026-12-10T10:30:00Z", state: "working" }],
          tasks: [
            {
              id: "t-1",
              title: "Task",
              state: "working",
              agents: [
                {
                  machine_id: "mac",
                  session_id: "ag-1",
                  title: "Agent",
                  state: "working",
                  children: [{ machine_id: "mac", session_id: "ag-child", title: "Child", state: "working" }],
                },
              ],
            },
          ],
        },
      ],
    };
    const index = indexSessionActivityMs([
      session("mac", "ext-1", "2026-12-10T11:00:00Z"),
      session("mac", "ag-child", "2026-12-10T12:15:00Z"),
    ]);

    expect(directionActivityTimeMs(entries[0]!, tree, index)).toBe(Date.parse("2026-12-10T09:00:00Z"));
    expect(directionActivityTimeMs(entries[1]!, tree, index)).toBe(Date.parse("2026-12-10T12:15:00Z"));
    expect(directionActivityTimeMs(entries[2]!, tree, index)).toBe(Date.parse("2026-12-10T11:00:00Z"));
  });
});
