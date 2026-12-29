// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";
import { getToken, setToken } from "../../lib/api";
import { DEV_MODE_KEY } from "../../lib/dev-probe";
import * as todoTriage from "../../lib/todo-triage";
import type { TodoSummary } from "../../lib/todo-view-wire";
import type { Todo } from "../../lib/todos";
import type { Session } from "../../lib/types";
import { QUIET_MS, RECHECK_MS, SUMMARY_MS, startViewShadow } from "./todo-view-shadow";

const START = Date.parse("2026-11-10T12:00:00Z");
const ago = (hours: number) => new Date(START - hours * 3_600_000).toISOString();
const view = (section: string, reason: string, more: object = {}): TodoSummary =>
  ({ phase: "todo", section, reason, rank: 0, ...more }) as TodoSummary;
const makeTodo = (id: string, more: Partial<Todo> = {}): Todo => ({
  id,
  title: "Review release checklist",
  created_at: ago(2),
  updated_at: ago(1),
  ...more,
});

const same = makeTodo("todo_same", { view: view("todo", "rest") });
const unexplained = makeTodo("todo_odd", { view: view("needs_you", "agent_asks", { phase: "needs_you" }) });

type ShadowState = {
  todos: Todo[];
  features: string[];
  sessions: Record<string, Session[]>;
  sessionSummaries: never[];
  taskRows: Record<string, never>;
};

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

describe("todo-view-shadow credential, snapshot, and scheduling fencing", () => {
  let savedToken = "";
  let stop: (() => void) | undefined;

  beforeEach(() => {
    savedToken = getToken();
    vi.useFakeTimers({ now: START });
    setToken("shadow-owner-a");
    localStorage.setItem(DEV_MODE_KEY, ago(1));
  });

  afterEach(() => {
    stop?.();
    stop = undefined;
    localStorage.clear();
    setToken(savedToken);
    vi.useRealTimers();
  });

  it("drops an in-flight comparison and clears mismatch history when credentials switch", async () => {
    let state: ShadowState = {
      todos: [unexplained],
      features: ["todo_view"],
      sessions: {},
      sessionSummaries: [],
      taskRows: {},
    };
    const listeners = new Set<() => void>();
    const note = vi.fn();
    const refresh = vi.fn(async () => {});
    const triageLoadA = deferred<typeof todoTriage>();
    let triageCalls = 0;

    stop = startViewShadow({
      note,
      state: () => state,
      subscribe: (l) => {
        listeners.add(l);
        return () => listeners.delete(l);
      },
      restores: () => new Map(),
      idle: () => Promise.resolve(),
      triage: () => {
        triageCalls++;
        return triageCalls === 1 ? triageLoadA.promise : Promise.resolve(todoTriage);
      },
      refresh,
    });

    // Trigger run 1 under owner A; it suspends awaiting triage().
    await vi.advanceTimersByTimeAsync(QUIET_MS);
    expect(triageCalls).toBe(1);

    // Switch credentials to owner B while run 1 is in flight, and change state to empty.
    setToken("shadow-owner-b");
    state = { ...state, todos: [] };
    triageLoadA.resolve(todoTriage);
    await vi.advanceTimersByTimeAsync(0);

    // Owner A's suspended run must NOT emit notes or trigger refresh() under owner B.
    expect(note).not.toHaveBeenCalled();
    expect(refresh).not.toHaveBeenCalled();

    // Now test mismatch history isolation across credential switches:
    // Record firstSeen for `unexplained` under owner B, advance RECHECK_MS, then switch to owner C.
    state = { ...state, todos: [unexplained] };
    for (const l of listeners) l();
    await vi.advanceTimersByTimeAsync(QUIET_MS);
    expect(note.mock.calls.filter(([k]) => k === "todo_view_mismatch")).toHaveLength(0);

    // Advance past RECHECK_MS so the next run for owner B WOULD confirm the mismatch, but switch to owner C first.
    await vi.advanceTimersByTimeAsync(RECHECK_MS - 1);
    setToken("shadow-owner-c");
    // Owner C sees `unexplained` for the first time — must NOT immediately emit a confirmed mismatch from owner B's firstSeen!
    for (const l of listeners) l();
    await vi.advanceTimersByTimeAsync(QUIET_MS);
    expect(note.mock.calls.filter(([k]) => k === "todo_view_mismatch")).toHaveLength(0);
  });

  it("reads the latest store state after awaiting triage() instead of comparing a stale pre-await snapshot", async () => {
    let state: ShadowState = {
      todos: [unexplained],
      features: ["todo_view"],
      sessions: {},
      sessionSummaries: [],
      taskRows: {},
    };
    const note = vi.fn();
    const refresh = vi.fn(async () => {});
    const triageLoad = deferred<typeof todoTriage>();

    stop = startViewShadow({
      note,
      state: () => state,
      subscribe: () => () => {},
      restores: () => new Map(),
      idle: () => Promise.resolve(),
      triage: () => triageLoad.promise,
      refresh,
    });

    await vi.advanceTimersByTimeAsync(QUIET_MS);
    // While triage() is loading, the store replaces todos with clean `same` (no mismatch).
    state = { ...state, todos: [same] };
    triageLoad.resolve(todoTriage);
    await vi.advanceTimersByTimeAsync(0);

    const summaries = note.mock.calls.filter(([k]) => k === "todo_view").map(([, f]) => f as Record<string, unknown>);
    expect(summaries).toHaveLength(1);
    expect(summaries[0]).toMatchObject({ compared: 1, same: 1, unsettled: 0, mismatch: 0 });
    expect(refresh).not.toHaveBeenCalled();
  });

  it("clears sticky again flag when a store update supersedes a coalesced rerun so idle cadence returns to SUMMARY_MS", async () => {
    let state: ShadowState = {
      todos: [same],
      features: ["todo_view"],
      sessions: {},
      sessionSummaries: [],
      taskRows: {},
    };
    const listeners = new Set<() => void>();
    const note = vi.fn();
    let triageCalls = 0;
    const firstRun = deferred<typeof todoTriage>();

    stop = startViewShadow({
      note,
      state: () => state,
      subscribe: (l) => {
        listeners.add(l);
        return () => listeners.delete(l);
      },
      restores: () => new Map(),
      idle: () => Promise.resolve(),
      triage: () => {
        triageCalls++;
        return triageCalls === 1 ? firstRun.promise : Promise.resolve(todoTriage);
      },
      refresh: async () => {},
    });

    // Run 1 starts at t=QUIET_MS and stays in flight.
    await vi.advanceTimersByTimeAsync(QUIET_MS);
    expect(triageCalls).toBe(1);

    // Store update 1 schedules timer at +QUIET_MS; timer fires while Run 1 is STILL running -> sets `again = true`.
    state = { ...state, todos: [same] };
    for (const l of listeners) l();
    await vi.advanceTimersByTimeAsync(QUIET_MS);
    expect(triageCalls).toBe(1);

    // Store update 2 arrives BEFORE Run 1 finishes -> schedules `timer !== undefined`.
    state = { ...state, todos: [same] };
    for (const l of listeners) l();

    // Run 1 finishes -> sees `timer !== undefined` and exits `.finally`.
    firstRun.resolve(todoTriage);
    await vi.advanceTimersByTimeAsync(0);

    // Timer for update 2 fires at +QUIET_MS -> Run 2 runs and finishes cleanly with no changes.
    await vi.advanceTimersByTimeAsync(QUIET_MS);
    expect(triageCalls).toBe(2);

    // With no further changes and no unsettled mismatches, Run 3 must wait SUMMARY_MS (60s), NOT QUIET_MS (3s)!
    await vi.advanceTimersByTimeAsync(QUIET_MS * 2);
    expect(triageCalls).toBe(2);
    await vi.advanceTimersByTimeAsync(SUMMARY_MS);
    expect(triageCalls).toBe(3);
  });

  it("enforces owner isolation and no-stale-notes invariants under bounded deterministic seeded interleavings (MBT)", async () => {
    const tokens = ["mbt-sh-a", "mbt-sh-b"];
    const stats = {
      runsStarted: 0,
      ownerSwitches: 0,
      stateMutations: 0,
      triageResolves: 0,
      idleResolves: 0,
      mismatchesEmitted: 0,
      crossOwnerSuppressed: 0,
    };

    for (const seed of [7, 23, 59]) {
      const rng = createPrng(seed);
      let tokenIdx = 0;
      setToken(tokens[tokenIdx]!);

      let state: ShadowState = {
        todos: [makeTodo(`a_odd`, { manager: "owner_a", view: view("needs_you", "agent_asks", { phase: "needs_you" }) })],
        features: ["todo_view"],
        sessions: {},
        sessionSummaries: [],
        taskRows: {},
      };
      const listeners = new Set<() => void>();
      const pendingTriage: Array<{ owner: string; d: ReturnType<typeof deferred<typeof todoTriage>> }> = [];
      const pendingIdle: Array<{ owner: string; d: ReturnType<typeof deferred<void>> }> = [];
      const emitted: Array<{ activeOwner: string; kind: string; fields: Record<string, unknown> }> = [];

      const ownerPrefix = () => (tokenIdx === 0 ? "owner_a" : "owner_b");
      const makeRowsForOwner = (hasMismatch: boolean) => {
        const mgr = ownerPrefix();
        const prefix = tokenIdx === 0 ? "a" : "b";
        // Use 55 rows when mismatched so slice > SLICE (50) exercises `await idle()` too.
        const extras = Array.from({ length: 52 }, (_, i) => makeTodo(`${prefix}_ok_${i}`, { manager: mgr, view: view("todo", "rest") }));
        if (hasMismatch) {
          extras.unshift(makeTodo(`${prefix}_odd`, { manager: mgr, view: view("needs_you", "agent_asks", { phase: "needs_you" }) }));
        }
        return extras;
      };

      state = { ...state, todos: makeRowsForOwner(true) };

      stop = startViewShadow({
        note: (kind, fields) => {
          emitted.push({ activeOwner: ownerPrefix(), kind, fields });
          if (kind === "todo_view_mismatch") stats.mismatchesEmitted++;
        },
        state: () => state,
        subscribe: (l) => {
          listeners.add(l);
          return () => listeners.delete(l);
        },
        restores: () => new Map(),
        idle: () => {
          const d = deferred<void>();
          pendingIdle.push({ owner: ownerPrefix(), d });
          return d.promise;
        },
        triage: () => {
          stats.runsStarted++;
          const d = deferred<typeof todoTriage>();
          pendingTriage.push({ owner: ownerPrefix(), d });
          return d.promise;
        },
        refresh: async () => {},
      });

      for (let step = 0; step < 55; step++) {
        const roll = rng.int(100);
        if (roll < 25) {
          await vi.advanceTimersByTimeAsync(rng.pick([QUIET_MS, RECHECK_MS, 1500]));
        } else if (roll < 42) {
          state = { ...state, todos: makeRowsForOwner(rng.bool(0.75)) };
          for (const l of listeners) l();
          stats.stateMutations++;
        } else if (roll < 56) {
          tokenIdx = 1 - tokenIdx;
          setToken(tokens[tokenIdx]!);
          state = { ...state, todos: makeRowsForOwner(rng.bool(0.75)) };
          for (const l of listeners) l();
          stats.ownerSwitches++;
        } else if (roll < 78 && pendingTriage.length > 0) {
          const item = pendingTriage.shift()!;
          const before = emitted.length;
          item.d.resolve(todoTriage);
          await vi.advanceTimersByTimeAsync(0);
          stats.triageResolves++;
          if (item.owner !== ownerPrefix() && emitted.length === before) stats.crossOwnerSuppressed++;
        } else if (pendingIdle.length > 0) {
          const item = pendingIdle.shift()!;
          const before = emitted.length;
          item.d.resolve();
          await vi.advanceTimersByTimeAsync(0);
          stats.idleResolves++;
          if (item.owner !== ownerPrefix() && emitted.length === before) stats.crossOwnerSuppressed++;
        } else {
          await vi.advanceTimersByTimeAsync(QUIET_MS);
        }

        // Invariant: every emitted mismatch line MUST belong to the active owner at emission time.
        for (const entry of emitted) {
          if (entry.kind === "todo_view_mismatch") {
            expect(entry.fields.manager).toBe(entry.activeOwner);
          }
        }
      }

      stop();
      stop = undefined;
      while (pendingTriage.length) pendingTriage.shift()!.d.resolve(todoTriage);
      while (pendingIdle.length) pendingIdle.shift()!.d.resolve();
      await vi.advanceTimersByTimeAsync(0);
    }

    // Anti-vacuity assertions.
    expect(stats.runsStarted).toBeGreaterThan(15);
    expect(stats.ownerSwitches).toBeGreaterThan(10);
    expect(stats.stateMutations).toBeGreaterThan(10);
    expect(stats.triageResolves).toBeGreaterThan(10);
    expect(stats.idleResolves).toBeGreaterThan(3);
    expect(stats.crossOwnerSuppressed).toBeGreaterThan(0);
  });
});
