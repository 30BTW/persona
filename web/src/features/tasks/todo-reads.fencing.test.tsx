// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";
import { getToken, setToken } from "../../lib/api";
import { resetManagerChoice } from "../../lib/manager-choice";
import { getState, reset, updateTodoCache } from "../../lib/store";
import { todoReadsChanged } from "../../lib/todo-read-changes";
import type { Todo } from "../../lib/todos";
import { useTodoDetail, useTodoSearchNotes } from "./todo-reads";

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

const at = "2026-12-01T08:00:00Z";

function makeTodo(id: string, patch: Partial<Todo> = {}): Todo {
  return {
    id,
    manager: "mgr-1",
    title: `Task ${id}`,
    created_at: at,
    updated_at: at,
    notes_preview: `Preview ${id}`,
    ...patch,
  };
}

describe("todo-reads credential and lifecycle fencing", () => {
  let host: HTMLDivElement;
  let root: Root;
  let savedToken = "";

  beforeEach(() => {
    savedToken = getToken();
    setToken("todo-reads-owner-a");
    reset();
    resetManagerChoice();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    reset();
    setToken(savedToken);
    vi.unstubAllGlobals();
  });

  it("does not fall through from personal 404 to /tasks after a credential switch", async () => {
    getState().features = ["tasks_contracts_v1"];
    const personalRow = makeTodo("personal-1", { item_type: "personal", audience: "human" });
    updateTodoCache(() => ({ todos: [personalRow], olderClosedTodos: [] }));

    const personalDeferredA = deferred<Response>();
    let personalCalls = 0;
    const requestedUrls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        requestedUrls.push(url);
        if (url === "/api/v1/modules/personal-todos/items/personal-1") {
          personalCalls++;
          return personalCalls === 1 ? personalDeferredA.promise : deferred<Response>().promise;
        }
        return Promise.resolve(Response.json({ task: { id: "personal-1", title: "Leaked", manager: "mgr-1" } }));
      }),
    );

    function Probe({ id }: { id?: string }) {
      const read = useTodoDetail(id, "mgr-1");
      return <div data-loading={String(read.loading)}>{read.data?.title ?? ""}</div>;
    }

    await act(async () => root.render(<Probe id="personal-1" />));
    expect(requestedUrls).toEqual(["/api/v1/modules/personal-todos/items/personal-1"]);

    // Unmount and switch credentials while owner A's personal read is still in flight; then resolve owner A's fetch with 404.
    await act(async () => {
      root.render(null);
      setToken("todo-reads-owner-b");
    });
    const callsBefore404 = requestedUrls.length;
    await act(async () => {
      personalDeferredA.resolve(Response.json({ error: "not found" }, { status: 404 }));
    });
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    const extraAfter404 = requestedUrls.slice(callsBefore404);
    expect(extraAfter404.some((u) => u.includes("/tasks/personal-1") || u.includes("/todos/personal-1"))).toBe(false);
  });

  it("stops useTodoSearchNotes multi-batch detail loop immediately after credential switch", async () => {
    // 6 projected rows -> 2 batches of 4 in loadOlder when taskDomainBackboneEnabled returns empty window.
    getState().features = ["tasks_contracts_v1"];
    const rows = Array.from({ length: 6 }, (_, i) => makeTodo(`search-${i + 1}`, { notes_preview: `p-${i + 1}` }));

    const batch1Deferreds = new Map<string, ReturnType<typeof deferred<Response>>>();
    const fetchedIds: string[] = [];

    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const match = /\/api\/v1\/(?:tasks|todos)\/(search-\d+)/.exec(url);
        if (match) {
          const id = match[1]!;
          fetchedIds.push(id);
          if (!batch1Deferreds.has(id)) {
            batch1Deferreds.set(id, deferred<Response>());
          }
          return batch1Deferreds.get(id)!.promise;
        }
        return Promise.resolve(Response.json({ todos: [] }));
      }),
    );

    function SearchProbe({ active }: { active: boolean }) {
      const notes = useTodoSearchNotes(rows, active);
      return <div>{rows.map((r) => notes(r)).join("|")}</div>;
    }

    await act(async () => root.render(<SearchProbe active />));
    // Batch 1 starts 4 concurrent reads (search-1 .. search-4), batch 2 (search-5, search-6) has not started yet.
    expect(fetchedIds).toEqual(["search-1", "search-2", "search-3", "search-4"]);

    // Unmount and switch credentials while batch 1 is in flight, then resolve batch 1's promises.
    // Even if a promise ignores abort and resolves, loadOlder must NOT advance into batch 2 under the new owner.
    await act(async () => {
      setToken("todo-reads-owner-b");
      root.render(<SearchProbe active={false} />);
    });
    for (const id of ["search-1", "search-2", "search-3", "search-4"]) {
      batch1Deferreds.get(id)!.resolve(Response.json({ task: { id, title: id, manager: "mgr-1", notes: `notes-${id}` } }));
    }
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(fetchedIds).toEqual(["search-1", "search-2", "search-3", "search-4"]);
  });

  it("restarts a reset entry when a new subscriber attaches instead of staying stuck loading", async () => {
    const first = deferred<Response>();
    const second = deferred<Response>();
    let calls = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        if (url === "/api/v1/todos/reset-1") {
          calls++;
          return calls === 1 ? first.promise : second.promise;
        }
        return Promise.resolve(Response.json({}));
      }),
    );

    function Probe({ showSecond }: { showSecond: boolean }) {
      const r1 = useTodoDetail("reset-1", "mgr-1");
      return (
        <div>
          <span data-testid="r1" data-loading={String(r1.loading)}>{r1.data?.notes ?? ""}</span>
          {showSecond && <SecondProbe />}
        </div>
      );
    }
    function SecondProbe() {
      const r2 = useTodoDetail("reset-1", "mgr-1");
      return <span data-testid="r2" data-loading={String(r2.loading)}>{r2.data?.notes ?? ""}</span>;
    }

    await act(async () => root.render(<Probe showSecond={false} />));
    expect(calls).toBe(1);
    await act(async () => first.resolve(Response.json({ todo: makeTodo("reset-1", { notes: "v1" }) })));
    expect(host.querySelector('[data-testid="r1"]')?.textContent).toBe("v1");

    // Emit reset while r1 stays mounted -> clears stale data to loading.
    await act(async () => todoReadsChanged("reset"));
    expect(host.querySelector('[data-testid="r1"]')?.getAttribute("data-loading")).toBe("true");
    expect(host.querySelector('[data-testid="r1"]')?.textContent).toBe("");

    // Mounting a second subscriber for the reset entry must start a fresh read instead of remaining stuck loading forever.
    await act(async () => root.render(<Probe showSecond />));
    expect(calls).toBe(2);
    await act(async () => second.resolve(Response.json({ todo: makeTodo("reset-1", { notes: "v2" }) })));
    expect(host.querySelector('[data-testid="r1"]')?.textContent).toBe("v2");
    expect(host.querySelector('[data-testid="r2"]')?.textContent).toBe("v2");
  });

  it("maintains cache owner isolation and recovery under bounded deterministic seeded interleavings (MBT)", async () => {
    const tokens = ["mbt-tr-owner-a", "mbt-tr-owner-b"];
    const ids = ["mbt-1", "mbt-2"];
    let tokenIdx = 0;

    interface Flight {
      id: number;
      todoId: string;
      ownerToken: string;
      signal: AbortSignal | undefined;
      settled: boolean;
      deferred: ReturnType<typeof deferred<Response>>;
    }

    const stats = {
      mounts: 0,
      unmounts: 0,
      ownerSwitches: 0,
      resets: 0,
      invalidations: 0,
      resolves: 0,
      rejects: 0,
      staleBlocked: 0,
    };

    for (const seed of [17, 29, 43]) {
      const rng = createPrng(seed);
      const flights: Flight[] = [];
      let nextFlightId = 0;
      let mounted = true;
      let currentTodoId = ids[0]!;
      tokenIdx = 0;
      setToken(tokens[tokenIdx]!);
      reset();

      vi.stubGlobal(
        "fetch",
        vi.fn((url: string, init?: RequestInit) => {
          const match = /\/api\/v1\/todos\/(mbt-\d+)/.exec(url);
          if (match) {
            const d = deferred<Response>();
            flights.push({
              id: ++nextFlightId,
              todoId: match[1]!,
              ownerToken: tokens[tokenIdx]!,
              signal: init?.signal ?? undefined,
              settled: false,
              deferred: d,
            });
            return d.promise;
          }
          return Promise.resolve(Response.json({}));
        }),
      );

      function MbtProbe({ todoId }: { todoId: string }) {
        const read = useTodoDetail(todoId, "mgr-1");
        return (
          <div data-testid="mbt" data-loading={String(read.loading)} data-notes={read.data?.notes ?? ""} />
        );
      }

      const renderCurrent = async () => {
        await act(async () => root.render(mounted ? <MbtProbe todoId={currentTodoId} /> : null));
      };

      await renderCurrent();
      stats.mounts++;

      for (let step = 0; step < 65; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (roll < 18) {
          currentTodoId = currentTodoId === ids[0] ? ids[1]! : ids[0]!;
          await renderCurrent();
        } else if (roll < 30) {
          mounted = !mounted;
          if (mounted) stats.mounts++;
          else stats.unmounts++;
          await renderCurrent();
        } else if (roll < 46) {
          tokenIdx = 1 - tokenIdx;
          await act(async () => setToken(tokens[tokenIdx]!));
          stats.ownerSwitches++;
        } else if (roll < 56) {
          await act(async () => todoReadsChanged("reset"));
          stats.resets++;
        } else if (roll < 68) {
          await act(async () => todoReadsChanged({ id: currentTodoId, manager: "mgr-1" }));
          stats.invalidations++;
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          flight.settled = true;
          const activeToken = tokens[tokenIdx]!;
          if (rng.bool(0.75)) {
            stats.resolves++;
            const payload = `${flight.ownerToken}:${flight.todoId}:${flight.id}`;
            await act(async () => {
              flight.deferred.resolve(Response.json({ todo: makeTodo(flight.todoId, { notes: payload }) }));
            });
            if (flight.ownerToken !== activeToken) stats.staleBlocked++;
          } else {
            stats.rejects++;
            await act(async () => {
              flight.deferred.resolve(Response.json({ error: "fail" }, { status: 503 }));
            });
          }
        }

        // Invariant: displayed notes NEVER belong to another credential owner or another todoId.
        const el = host.querySelector('[data-testid="mbt"]');
        const shown = el?.getAttribute("data-notes") ?? "";
        if (shown) {
          const [shownOwner, shownTodoId] = shown.split(":");
          expect(shownOwner).toBe(tokens[tokenIdx]!);
          expect(shownTodoId).toBe(currentTodoId);
        }
      }

      for (const f of flights.filter((item) => !item.settled)) {
        f.settled = true;
        f.deferred.resolve(Response.json({ todo: makeTodo(f.todoId, { notes: `${f.ownerToken}:${f.todoId}:${f.id}` }) }));
      }
      await act(async () => root.render(null));
    }

    // Anti-vacuity assertions.
    expect(stats.mounts).toBeGreaterThan(5);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.ownerSwitches).toBeGreaterThan(10);
    expect(stats.resets).toBeGreaterThan(5);
    expect(stats.invalidations).toBeGreaterThan(5);
    expect(stats.resolves).toBeGreaterThan(15);
    expect(stats.rejects).toBeGreaterThan(2);
    expect(stats.staleBlocked).toBeGreaterThan(0);
  });
});
