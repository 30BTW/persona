// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";

const mocks = vi.hoisted(() => ({
  updateTodoReply: vi.fn(),
  cancelFollowUp: vi.fn(),
  putTodo: vi.fn(),
  refreshTodos: vi.fn(),
  toast: vi.fn(),
  sayStillRunning: vi.fn(),
  getState: vi.fn(),
}));

vi.mock("../../lib/todo-writes", () => ({
  updateTodo: vi.fn(),
  updateTodoReply: (...args: unknown[]) => mocks.updateTodoReply(...args),
}));

vi.mock("../../lib/owner-cancel", () => ({
  cancelFollowUp: (...args: unknown[]) => mocks.cancelFollowUp(...args),
}));

vi.mock("../../lib/store", () => ({
  getState: () => mocks.getState(),
  putTodo: (...args: unknown[]) => mocks.putTodo(...args),
  refreshTodos: () => mocks.refreshTodos(),
  updateTodoCache: vi.fn(),
}));

vi.mock("../../ui/atoms", () => ({
  toast: (...args: unknown[]) => mocks.toast(...args),
}));

vi.mock("../../lib/still-running", () => ({
  sayStillRunning: (...args: unknown[]) => mocks.sayStillRunning(...args),
}));

import { credentialOwner, getToken, setToken } from "../../lib/api";
import type { Todo } from "../../lib/todos";
import { useTodoCompletion } from "./todo-actions";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeTodo(id: string, patch: Partial<Todo> = {}): Todo {
  return {
    id,
    manager: "mgr-1",
    title: `Todo ${id}`,
    created_at: "2026-12-20T00:00:00Z",
    updated_at: "2026-12-20T00:00:00Z",
    done_at: null,
    ...patch,
  };
}

describe("useTodoCompletion credential and lock fencing", () => {
  let host: HTMLDivElement;
  let root: Root;
  let savedToken = "";

  beforeEach(() => {
    savedToken = getToken();
    setToken("todo-actions-owner-a");
    mocks.updateTodoReply.mockReset();
    mocks.cancelFollowUp.mockReset();
    mocks.putTodo.mockReset();
    mocks.refreshTodos.mockReset().mockResolvedValue(undefined);
    mocks.toast.mockReset();
    mocks.sayStillRunning.mockReset().mockReturnValue(false);
    mocks.getState.mockReset().mockReturnValue({ todos: [] });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    setToken(savedToken);
  });

  it("suppresses toast and refreshTodos when credentials switch while cancelFollowUp is in flight", async () => {
    const cancelReq = deferred<boolean>();
    mocks.cancelFollowUp.mockReturnValueOnce(cancelReq.promise);

    let toggleFn!: ReturnType<typeof useTodoCompletion>;
    function Harness({ owner }: { owner: string }) {
      toggleFn = useTodoCompletion(owner);
      return null;
    }

    const ownerA = credentialOwner();
    await act(async () => root.render(<Harness owner={ownerA} />));

    const guardedTodo = makeTodo("todo-cancel-1", {
      close_guard: { code: "investigation_handoff_open" },
    });

    const p = toggleFn(guardedTodo, true);
    // Allow dynamic import("../../lib/owner-cancel") to resolve so cancelFollowUp is in flight.
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(mocks.cancelFollowUp).toHaveBeenCalledTimes(1);

    // Switch credentials while cancelFollowUp is awaiting hub confirmation.
    setToken("todo-actions-owner-b");
    cancelReq.resolve(true);
    await p;

    expect(mocks.toast).not.toHaveBeenCalled();
    expect(mocks.refreshTodos).not.toHaveBeenCalled();
  });

  it("does not block the new owner from completing a todo with the same (manager, id) while the prior owner's request is still in flight", async () => {
    const reqA = deferred<{ todo: Todo; stillRunning?: null }>();
    const reqB = deferred<{ todo: Todo; stillRunning?: null }>();
    mocks.updateTodoReply.mockReturnValueOnce(reqA.promise).mockReturnValueOnce(reqB.promise);

    let toggleFn!: ReturnType<typeof useTodoCompletion>;
    function Harness({ owner }: { owner: string }) {
      toggleFn = useTodoCompletion(owner);
      return null;
    }

    const ownerA = credentialOwner();
    await act(async () => root.render(<Harness owner={ownerA} />));
    const todo = makeTodo("shared-id");

    // Owner A starts completing shared-id.
    const pA = toggleFn(todo, true);
    expect(mocks.updateTodoReply).toHaveBeenCalledTimes(1);

    // Switch to Owner B while Owner A's request is still in flight.
    setToken("todo-actions-owner-b");
    const ownerB = credentialOwner();
    await act(async () => root.render(<Harness owner={ownerB} />));

    // Owner B must NOT be blocked by Owner A's in-flight lock.
    const pB = toggleFn(todo, true);
    expect(mocks.updateTodoReply).toHaveBeenCalledTimes(2);

    // Owner A resolves late -> must not publish into Owner B or clear Owner B's lock.
    reqA.resolve({ todo: makeTodo("shared-id", { title: "Owner A", done_at: "2026-12-20T01:00:00Z" }) });
    await pA;
    expect(mocks.putTodo).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();

    // Owner B duplicate click while B is still in flight must STILL be blocked by Owner B's lock.
    void toggleFn(todo, true);
    expect(mocks.updateTodoReply).toHaveBeenCalledTimes(2);

    // Owner B resolves -> commits cleanly.
    reqB.resolve({ todo: makeTodo("shared-id", { title: "Owner B", done_at: "2026-12-20T02:00:00Z" }) });
    await pB;
    expect(mocks.putTodo).toHaveBeenCalledTimes(1);
    expect(mocks.putTodo.mock.calls[0]![0].title).toBe("Owner B");
  });

  it("fences concern reporting callback against stale owner and unmount", async () => {
    const reportConcern = vi.fn();
    let toggleFn!: ReturnType<typeof useTodoCompletion>;
    function Harness({ owner }: { owner: string }) {
      toggleFn = useTodoCompletion(owner, reportConcern);
      return null;
    }

    const ownerA = credentialOwner();
    await act(async () => root.render(<Harness owner={ownerA} />));

    setToken("todo-actions-owner-b");
    await toggleFn(makeTodo("concern-1", { kind: "concern" }), true);
    expect(reportConcern).not.toHaveBeenCalled();

    const ownerB = credentialOwner();
    await act(async () => root.render(<Harness owner={ownerB} />));
    await act(async () => root.render(null));
    await toggleFn(makeTodo("concern-2", { kind: "concern" }), true);
    expect(reportConcern).not.toHaveBeenCalled();
  });

  it("preserves single-flight per-owner locking and cross-owner isolation under bounded deterministic seeded interleavings (MBT)", async () => {
    const tokens = ["mbt-ta-a", "mbt-ta-b"];
    const todoIds = ["t-1", "t-2"];

    interface Flight {
      id: number;
      kind: "update" | "cancel";
      owner: string;
      todoId: string;
      settled: boolean;
      deferred: ReturnType<typeof deferred<unknown>>;
      promise: Promise<void>;
    }

    const stats = {
      clicks: 0,
      sameOwnerBlocked: 0,
      crossOwnerAllowed: 0,
      ownerSwitches: 0,
      updateResolves: 0,
      cancelResolves: 0,
      rejects: 0,
      crossOwnerSuppressed: 0,
    };

    for (const seed of [19, 41, 83]) {
      const rng = createPrng(seed);
      let tokenIdx = 0;
      setToken(tokens[tokenIdx]!);
      let currentOwner = credentialOwner();

      let toggleFn!: ReturnType<typeof useTodoCompletion>;
      function Harness({ owner }: { owner: string }) {
        toggleFn = useTodoCompletion(owner);
        return null;
      }
      await act(async () => root.render(<Harness owner={currentOwner} />));

      const flights: Flight[] = [];
      let nextId = 0;
      const inFlightByOwnerTodo = new Set<string>();

      for (let step = 0; step < 65; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (roll < 42) {
          const todoId = rng.pick(todoIds);
          const isCancel = rng.bool(0.35);
          const todo = makeTodo(todoId, isCancel ? { close_guard: { code: "investigation_handoff_open" } } : {});
          const lockKey = `${currentOwner}\0${todoId}`;
          const otherOwnerKey = `${tokens[1 - tokenIdx]!}`;
          const otherOwnerPendingSameTodo = flights.some(
            (f) => !f.settled && f.todoId === todoId && f.owner !== currentOwner,
          );
          void otherOwnerKey;

          stats.clicks++;
          if (inFlightByOwnerTodo.has(lockKey)) {
            const beforeUpdate = mocks.updateTodoReply.mock.calls.length;
            const beforeCancel = mocks.cancelFollowUp.mock.calls.length;
            await toggleFn(todo, true);
            expect(mocks.updateTodoReply.mock.calls.length).toBe(beforeUpdate);
            expect(mocks.cancelFollowUp.mock.calls.length).toBe(beforeCancel);
            stats.sameOwnerBlocked++;
          } else {
            const d = deferred<unknown>();
            if (isCancel) mocks.cancelFollowUp.mockReturnValueOnce(d.promise);
            else mocks.updateTodoReply.mockReturnValueOnce(d.promise);
            const id = ++nextId;
            const boundOwner = currentOwner;
            const promise = toggleFn(todo, true);
            if (isCancel) {
              await act(async () => {
                await Promise.resolve();
                await Promise.resolve();
              });
            }
            inFlightByOwnerTodo.add(lockKey);
            if (otherOwnerPendingSameTodo) stats.crossOwnerAllowed++;
            flights.push({
              id,
              kind: isCancel ? "cancel" : "update",
              owner: boundOwner,
              todoId,
              settled: false,
              deferred: d,
              promise,
            });
          }
        } else if (roll < 58) {
          tokenIdx = 1 - tokenIdx;
          setToken(tokens[tokenIdx]!);
          currentOwner = credentialOwner();
          await act(async () => root.render(<Harness owner={currentOwner} />));
          stats.ownerSwitches++;
        } else if (pending.length > 0) {
          const f = rng.pick(pending);
          f.settled = true;
          inFlightByOwnerTodo.delete(`${f.owner}\0${f.todoId}`);
          const putBefore = mocks.putTodo.mock.calls.length;
          const toastBefore = mocks.toast.mock.calls.length;
          const refreshBefore = mocks.refreshTodos.mock.calls.length;
          const sameOwner = f.owner === currentOwner;

          if (rng.bool(0.75)) {
            if (f.kind === "cancel") {
              stats.cancelResolves++;
              f.deferred.resolve(true);
            } else {
              stats.updateResolves++;
              f.deferred.resolve({ todo: makeTodo(f.todoId, { done_at: "2026-12-20T01:00:00Z" }) });
            }
            await f.promise;
            if (!sameOwner) {
              expect(mocks.putTodo.mock.calls.length).toBe(putBefore);
              expect(mocks.toast.mock.calls.length).toBe(toastBefore);
              expect(mocks.refreshTodos.mock.calls.length).toBe(refreshBefore);
              stats.crossOwnerSuppressed++;
            } else {
              expect(mocks.toast.mock.calls.length).toBe(toastBefore + 1);
              expect(mocks.refreshTodos.mock.calls.length).toBe(refreshBefore + 1);
              if (f.kind === "update") expect(mocks.putTodo.mock.calls.length).toBe(putBefore + 1);
            }
          } else {
            stats.rejects++;
            f.deferred.reject(new Error(`err-${f.id}`));
            await f.promise;
            if (!sameOwner) {
              expect(mocks.toast.mock.calls.length).toBe(toastBefore);
              stats.crossOwnerSuppressed++;
            } else {
              expect(mocks.toast.mock.calls.length).toBe(toastBefore + 1);
            }
          }
        }
      }

      for (const f of flights.filter((item) => !item.settled)) {
        f.settled = true;
        f.deferred.resolve(f.kind === "cancel" ? false : { todo: makeTodo(f.todoId) });
        await f.promise;
      }
      await act(async () => root.render(null));
    }

    // Anti-vacuity assertions.
    expect(stats.clicks).toBeGreaterThan(45);
    expect(stats.sameOwnerBlocked).toBeGreaterThan(5);
    expect(stats.crossOwnerAllowed).toBeGreaterThan(0);
    expect(stats.ownerSwitches).toBeGreaterThan(10);
    expect(stats.updateResolves).toBeGreaterThan(8);
    expect(stats.cancelResolves).toBeGreaterThan(3);
    expect(stats.rejects).toBeGreaterThan(3);
    expect(stats.crossOwnerSuppressed).toBeGreaterThan(5);
  });
});
