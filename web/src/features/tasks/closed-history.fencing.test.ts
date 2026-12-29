// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";

const apiMock = vi.hoisted(() => vi.fn<(path: string, init?: RequestInit) => Promise<unknown>>());

vi.mock("../../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (...args: [string, RequestInit?]) => apiMock(...args),
  };
});

import { ApiError, getToken, setToken } from "../../lib/api";
import { resetRoster, setRoster } from "../../lib/managers";
import { getState, reset, updateTodoCache } from "../../lib/store";
import {
  loadConversationHistoryPage,
  loadOlderClosed,
  resetScopedConversationMemberships,
  scopedTaskIdsForConversation,
} from "./closed-history";

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeSummary(id: string, manager = "work") {
  return {
    id,
    title: `Task ${id}`,
    phase: "done",
    manager,
    updated_at: "2026-12-20T00:00:00Z",
    done_at: "2026-12-20T00:00:00Z",
  };
}

describe("closed-history abort, fallback, and owner fencing", () => {
  let savedToken = "";

  beforeEach(() => {
    savedToken = getToken();
    setToken("closed-history-owner-a");
    reset();
    resetScopedConversationMemberships();
    getState().features = ["tasks_contracts_v1"];
    setRoster({
      default: "work",
      managers: [
        { id: "work", name: "Work", online: true, tasks_contracts_v1: true, tasks_conversation_filter_v1: true },
        { id: "ops", name: "Ops", online: true, tasks_contracts_v1: true, tasks_conversation_filter_v1: true },
      ],
    });
    apiMock.mockReset();
  });

  afterEach(() => {
    reset();
    resetScopedConversationMemberships();
    resetRoster();
    setToken(savedToken);
    apiMock.mockReset();
  });

  it("does not mutate global todo caches when loadConversationHistoryPage resolves after abort", async () => {
    const req = deferred<{ tasks: ReturnType<typeof makeSummary>[]; next_cursor?: string }>();
    apiMock.mockReturnValueOnce(req.promise);

    const ac = new AbortController();
    const pending = loadConversationHistoryPage({
      conversationId: "conv-aborted",
      manager: "work",
      signal: ac.signal,
    });

    ac.abort();
    req.resolve({ tasks: [makeSummary("aborted-task-1")], next_cursor: undefined });
    const res = await pending;

    expect(res.rows).toEqual([]);
    expect(getState().todos.map((t) => t.id)).not.toContain("aborted-task-1");
    expect(getState().olderClosedTodos.map((t) => t.id)).not.toContain("aborted-task-1");
    expect(scopedTaskIdsForConversation("conv-aborted")?.has("aborted-task-1") ?? false).toBe(false);
  });

  it("does not fire legacy /todos fallback after credential switch or abort on stale-capability refusal", async () => {
    const req = deferred<unknown>();
    apiMock.mockReturnValueOnce(req.promise);

    const pending = loadConversationHistoryPage({
      conversationId: "conv-fallback",
      manager: "work",
    });

    // Switch credentials before the 409 task_conversation_unavailable refusal arrives.
    setToken("closed-history-owner-b");
    req.reject(new ApiError(409, "unavailable", { code: "task_conversation_filter_unavailable" }));

    const result = await pending;
    expect(result.rows).toEqual([]);
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(new URL(apiMock.mock.calls[0]![0], "http://hub").pathname).toBe("/tasks");
  });

  it("isolates authoritative multi-page walks across distinct managers sharing a conversation id", async () => {
    const workPage1 = deferred<{ tasks: ReturnType<typeof makeSummary>[]; next_cursor?: string }>();
    const opsPage1 = deferred<{ tasks: ReturnType<typeof makeSummary>[]; next_cursor?: string }>();
    const workPage2 = deferred<{ tasks: ReturnType<typeof makeSummary>[]; next_cursor?: string }>();

    apiMock
      .mockReturnValueOnce(workPage1.promise)
      .mockReturnValueOnce(opsPage1.promise)
      .mockReturnValueOnce(workPage2.promise);

    const pWork1 = loadConversationHistoryPage({ conversationId: "shared-conv", manager: "work" });
    const pOps1 = loadConversationHistoryPage({ conversationId: "shared-conv", manager: "ops" });

    workPage1.resolve({ tasks: [makeSummary("work-1", "work")], next_cursor: "cur-w-2" });
    await pWork1;
    opsPage1.resolve({ tasks: [makeSummary("ops-1", "ops")], next_cursor: undefined });
    await pOps1;

    const pWork2 = loadConversationHistoryPage({
      conversationId: "shared-conv",
      manager: "work",
      cursor: "cur-w-2",
      transport: "tasks",
    });
    workPage2.resolve({ tasks: [makeSummary("work-2", "work")], next_cursor: undefined });
    await pWork2;

    // Work's authoritative walk must not have been overwritten by Ops's walk, so work-2 is recorded.
    expect(scopedTaskIdsForConversation("shared-conv")?.has("work-2") ?? false).toBe(true);
  });

  it("clears closedLoading when loadOlderClosed is invalidated by a credential switch", async () => {
    updateTodoCache(() => ({
      closedCursors: { work: { next_cursor: "cur-1", has_more: true } },
      closedErrors: {},
      closedLoading: false,
    }));

    const pageReq = deferred<{ tasks: ReturnType<typeof makeSummary>[]; next_cursor?: string }>();
    apiMock.mockReturnValueOnce(pageReq.promise);

    const p = loadOlderClosed("work");
    expect(getState().closedLoading).toBe(true);

    // Switch credentials while the older-closed read is in flight.
    setToken("closed-history-owner-b");
    pageReq.resolve({ tasks: [makeSummary("leaked-old")], next_cursor: undefined });
    await p;

    expect(getState().closedLoading).toBe(false);
    expect(getState().todos.map((t) => t.id)).not.toContain("leaked-old");
  });

  it("preserves store isolation and loading-state recovery under bounded deterministic seeded interleavings (MBT)", async () => {
    const tokens = ["mbt-ch-a", "mbt-ch-b"];
    const managers = ["work", "ops"] as const;
    const convs = ["conv-1", "conv-2"] as const;

    interface Flight {
      id: number;
      ownerToken: string;
      manager: string;
      conv: string;
      ac: AbortController;
      settled: boolean;
      deferred: ReturnType<typeof deferred<{ tasks: ReturnType<typeof makeSummary>[]; next_cursor?: string }>>;
      promise: Promise<unknown>;
    }

    const stats = {
      starts: 0,
      ownerSwitches: 0,
      aborts: 0,
      resolves: 0,
      fallbackRefusals: 0,
      abortedBlocked: 0,
      crossOwnerBlocked: 0,
      accepted: 0,
    };

    for (const seed of [13, 37, 73]) {
      const rng = createPrng(seed);
      let tokenIdx = 0;
      setToken(tokens[tokenIdx]!);
      reset();
      resetScopedConversationMemberships();
      getState().features = ["tasks_contracts_v1"];

      const flights: Flight[] = [];
      let nextId = 0;
      const acceptedByOwner = new Map<string, Set<string>>([
        [tokens[0]!, new Set()],
        [tokens[1]!, new Set()],
      ]);

      for (let step = 0; step < 65; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (roll < 42) {
          const manager = rng.pick(managers);
          const conv = rng.pick(convs);
          const ac = new AbortController();
          const d = deferred<{ tasks: ReturnType<typeof makeSummary>[]; next_cursor?: string }>();
          apiMock.mockReturnValueOnce(d.promise);
          const id = ++nextId;
          const ownerToken = tokens[tokenIdx]!;
          const promise = loadConversationHistoryPage({
            conversationId: conv,
            manager,
            signal: ac.signal,
          }).catch(() => undefined);
          flights.push({ id, ownerToken, manager, conv, ac, settled: false, deferred: d, promise });
          stats.starts++;
        } else if (roll < 56) {
          tokenIdx = 1 - tokenIdx;
          setToken(tokens[tokenIdx]!);
          reset();
          getState().features = ["tasks_contracts_v1"];
          acceptedByOwner.set(tokens[tokenIdx]!, new Set());
          stats.ownerSwitches++;
        } else if (roll < 70 && pending.length > 0) {
          const f = rng.pick(pending);
          if (!f.ac.signal.aborted) {
            f.ac.abort();
            stats.aborts++;
          }
        } else if (pending.length > 0) {
          const f = rng.pick(pending);
          f.settled = true;
          const activeToken = tokens[tokenIdx]!;
          const taskId = `${f.ownerToken}:${f.id}`;
          if (rng.bool(0.2)) {
            stats.fallbackRefusals++;
            if (f.ownerToken === activeToken && !f.ac.signal.aborted) {
              // Provide legacy fallback response for still-current flights.
              apiMock.mockResolvedValueOnce({ todos: [], has_more: false });
            }
            const callsBefore = apiMock.mock.calls.length;
            f.deferred.reject(new ApiError(409, "unavailable", { code: "task_conversation_filter_unavailable" }));
            await f.promise;
            if (f.ownerToken !== activeToken || f.ac.signal.aborted) {
              expect(apiMock.mock.calls.length).toBe(callsBefore);
              if (f.ownerToken !== activeToken) stats.crossOwnerBlocked++;
              if (f.ac.signal.aborted) stats.abortedBlocked++;
            }
          } else {
            stats.resolves++;
            f.deferred.resolve({ tasks: [makeSummary(taskId, f.manager)], next_cursor: undefined });
            await f.promise;
            if (f.ac.signal.aborted) {
              stats.abortedBlocked++;
              expect(getState().todos.some((t) => t.id === taskId)).toBe(false);
            } else if (f.ownerToken !== activeToken) {
              stats.crossOwnerBlocked++;
              expect(getState().todos.some((t) => t.id === taskId)).toBe(false);
            } else {
              acceptedByOwner.get(activeToken)!.add(taskId);
              stats.accepted++;
            }
          }
        }

        // Invariant: store todos NEVER contain rows from another owner or aborted reads.
        const activeToken = tokens[tokenIdx]!;
        for (const todo of getState().todos) {
          expect(todo.id.startsWith(`${activeToken}:`)).toBe(true);
          expect(acceptedByOwner.get(activeToken)!.has(todo.id)).toBe(true);
        }
      }

      for (const f of flights.filter((item) => !item.settled)) {
        f.settled = true;
        f.ac.abort();
        f.deferred.resolve({ tasks: [], next_cursor: undefined });
        await f.promise;
      }
    }

    // Anti-vacuity assertions.
    expect(stats.starts).toBeGreaterThan(40);
    expect(stats.ownerSwitches).toBeGreaterThan(8);
    expect(stats.aborts).toBeGreaterThan(8);
    expect(stats.resolves).toBeGreaterThan(15);
    expect(stats.fallbackRefusals).toBeGreaterThan(3);
    expect(stats.abortedBlocked).toBeGreaterThan(3);
    expect(stats.crossOwnerBlocked).toBeGreaterThan(2);
    expect(stats.accepted).toBeGreaterThan(8);
  });
});
