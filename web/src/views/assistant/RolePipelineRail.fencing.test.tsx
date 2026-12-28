// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (v: T) => void;
  reject: (e: unknown) => void;
  settled: boolean;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const d: Deferred<T> = {
    promise: null as unknown as Promise<T>,
    settled: false,
    resolve: (v) => { d.settled = true; resolve(v); },
    reject: (e) => { d.settled = true; reject(e); },
  };
  d.promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
  return d;
}

const mocks = vi.hoisted(() => ({
  pipeline: vi.fn(),
  dispatch: vi.fn(),
  resume: vi.fn(),
  cancel: vi.fn(),
  hotSwap: vi.fn(),
  roles: vi.fn(),
  announce: vi.fn(),
  refreshTodos: vi.fn(async () => {}),
}));

vi.mock("../../lib/role-pipeline", async (original) => {
  const mod = await original<typeof import("../../lib/role-pipeline")>();
  return {
    ...mod,
    readRolePipeline: mocks.pipeline,
    dispatchRoleAgent: mocks.dispatch,
    resumeRolePipeline: mocks.resume,
    cancelRolePipeline: mocks.cancel,
    hotSwapRole: mocks.hotSwap,
    readCollaborationRoles: mocks.roles,
    announceRolePipelineChange: mocks.announce,
  };
});

vi.mock("../../lib/store", async (original) => {
  const mod = await original<typeof import("../../lib/store")>();
  return {
    ...mod,
    refreshTodos: mocks.refreshTodos,
  };
});

import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { CollaborationRole, RolePipeline } from "../../lib/role-pipeline";
import { getState } from "../../lib/store";
import { collaborationRoleSlug, rolePipelineStageID } from "../../lib/task-core-wire";
import type { Todo } from "../../lib/todos";
import { createPrng } from "../../test/mbt-engine";
import { Toasts } from "../../ui/atoms";
import RolePipelineRail from "./RolePipelineRail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

function makePipeline(todoId: string, tag: string, overrides: Partial<RolePipeline> = {}): RolePipeline {
  return {
    todo_id: todoId,
    stages: [
      { id: "s1", kind: "investigate", role: `@${tag}-stage1`, readonly: true, prompt: "p", contract: { artifact: true } },
      { id: "s2", kind: "review", role: `@${tag}-stage2`, prompt: "c", contract: { commit: true, verdict: true } },
    ],
    max_rework_rounds: 2,
    state: "needs_user",
    current: 0,
    rework_rounds: 2,
    revision: 5,
    created_at: "2026-12-14T01:00:00Z",
    updated_at: "2026-12-14T01:00:00Z",
    ...overrides,
  };
}

function makeTodo(todoId: string, tag: string, state: "needs_user" | "running" = "needs_user", effective: "blocked" | "running" = "blocked", revision = 5): Todo {
  return {
    id: todoId,
    title: `Task ${todoId}`,
    manager: "assistant",
    role_pipeline: {
      state,
      effective_state: effective,
      revision,
      current: 0,
      total: 2,
      rework_rounds: state === "needs_user" ? 2 : 0,
      max_rework_rounds: 2,
      stages: [
        { id: rolePipelineStageID("s1"), kind: "investigate", role: collaborationRoleSlug(`@${tag}-stage1`), current: true },
        { id: rolePipelineStageID("s2"), kind: "review", role: collaborationRoleSlug(`@${tag}-stage2`) },
      ],
      updated_at: "2026-12-14T01:00:00Z",
    },
  } as unknown as Todo;
}

beforeAll(() => initI18n("en"));
afterAll(() => initI18n("zh-Hans"));

beforeEach(() => {
  setToken("rpr-owner-a");
  mocks.pipeline.mockReset();
  mocks.dispatch.mockReset();
  mocks.resume.mockReset();
  mocks.cancel.mockReset();
  mocks.hotSwap.mockReset();
  mocks.roles.mockReset();
  mocks.announce.mockReset();
  mocks.refreshTodos.mockClear();
  mocks.roles.mockResolvedValue([]);
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: true, conversations: [] },
    sessions: {},
    todos: [makeTodo("todo_a", "hubA"), makeTodo("todo_b", "hubB")],
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setToken("");
});

describe("RolePipelineRail concurrency and scope fencing", () => {
  it("deduplicates same-tick resume/cancel double-clicks and blocks cross-task pipeline overwrite", async () => {
    const pA = makePipeline("todo_a", "taskA");
    const pB = makePipeline("todo_b", "taskB", { state: "running", rework_rounds: 0 });
    Object.assign(getState(), {
      todos: [makeTodo("todo_a", "taskA", "needs_user", "blocked", 5), makeTodo("todo_b", "taskB", "running", "running", 5)],
    });
    mocks.pipeline.mockImplementation(async (id: string) => (id === "todo_a" ? pA : pB));
    const resumeDeferred = deferred<RolePipeline>();
    mocks.resume.mockImplementation(() => resumeDeferred.promise);

    await act(async () => { root.render(<><RolePipelineRail todoId="todo_a" /><Toasts /></>); });
    await flush();
    expect(host.textContent).toContain("@taskA-stage1");

    const resumeBtn = host.querySelector<HTMLButtonElement>('[data-testid="role-pipeline-resume"]')!;
    const cancelBtn = host.querySelector<HTMLButtonElement>('[data-testid="role-pipeline-cancel"]')!;
    // Rapid double-click on resume + cancel in the same tick must fire only ONE mutation.
    await act(async () => {
      resumeBtn.click();
      resumeBtn.click();
      cancelBtn.click();
    });
    expect(mocks.resume).toHaveBeenCalledTimes(1);
    expect(mocks.cancel).toHaveBeenCalledTimes(0);

    // Switch to Task B while Task A's resume is still in flight.
    await act(async () => { root.render(<><RolePipelineRail todoId="todo_b" /><Toasts /></>); });
    await flush();
    expect(host.textContent).toContain("@taskB-stage1");

    // Task A's resume resolves late: must NOT overwrite Task B's rendered pipeline,
    // while still announcing Task A's change for same-owner reconciliation.
    await act(async () => {
      resumeDeferred.resolve(makePipeline("todo_a", "taskA-resumed", { state: "rework", revision: 6 }));
    });
    await flush();
    expect(host.textContent).toContain("@taskB-stage1");
    expect(host.textContent).not.toContain("@taskA-resumed-stage1");
    expect(mocks.announce).toHaveBeenCalledWith("todo_a");
  });

  it("resets pipeline on credential owner switch, suppresses cross-owner mutations/announcements, and keeps same-owner unmount reconciliation", async () => {
    const pA = makePipeline("todo_a", "hubA");
    const pB = makePipeline("todo_a", "hubB");
    let readCount = 0;
    const readsA = deferred<RolePipeline>();
    const readsB = deferred<RolePipeline>();
    mocks.pipeline.mockImplementation((_id: string, _mgr?: string, signal?: AbortSignal) => {
      readCount++;
      const d = readCount === 1 ? readsA : readsB;
      signal?.addEventListener("abort", () => {
        if (!d.settled) d.reject(new DOMException("aborted", "AbortError"));
      }, { once: true });
      return d.promise;
    });

    await act(async () => { root.render(<><RolePipelineRail todoId="todo_a" /><Toasts /></>); });
    await act(async () => { readsA.resolve(pA); });
    await flush();
    expect(host.textContent).toContain("@hubA-stage1");

    const cancelDeferred = deferred<RolePipeline>();
    mocks.cancel.mockImplementation(() => cancelDeferred.promise);
    const cancelBtn = host.querySelector<HTMLButtonElement>('[data-testid="role-pipeline-cancel"]')!;
    await act(async () => { cancelBtn.click(); });
    expect(mocks.cancel).toHaveBeenCalledTimes(1);

    // Switch hub before cancel resolves: Hub A pipeline must clear immediately and late cancel must NOT announce or write under Hub B.
    await act(async () => {
      Object.assign(getState(), { todos: [makeTodo("todo_a", "hubB"), makeTodo("todo_b", "hubB")] });
      setToken("rpr-owner-b");
    });
    expect(host.textContent).not.toContain("@hubA-stage1");

    await act(async () => {
      cancelDeferred.resolve(makePipeline("todo_a", "hubA-cancelled", { state: "cancelled", revision: 6 }));
    });
    await flush();
    expect(host.textContent).not.toContain("@hubA-cancelled-stage1");
    expect(mocks.announce).not.toHaveBeenCalled();
    expect(mocks.refreshTodos).not.toHaveBeenCalled();

    await act(async () => { readsB.resolve(pB); });
    await flush();
    expect(host.textContent).toContain("@hubB-stage1");

    // Local unmount while a same-owner cancel is in flight MUST still reconcile via announceRolePipelineChange and refreshTodos.
    const cancelB = deferred<RolePipeline>();
    mocks.cancel.mockImplementation(() => cancelB.promise);
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="role-pipeline-cancel"]')!.click(); });
    await act(async () => { root.render(null); });
    await act(async () => {
      cancelB.resolve(makePipeline("todo_a", "hubB-cancelled", { state: "cancelled", revision: 6 }));
    });
    await flush();
    expect(mocks.announce).toHaveBeenCalledWith("todo_a");
    expect(mocks.refreshTodos).toHaveBeenCalledTimes(1);
  });

  it("seeded MBT: fences reads, resume, cancel, dispatch, and hot-swap across task/owner switches and unmount", async () => {
    interface Flight {
      id: number;
      kind: "read" | "cancel" | "resume" | "dispatch" | "hotswap" | "roles";
      todoId: string;
      owner: string;
      ownerTag: string;
      aborted: boolean;
      deferred: Deferred<unknown>;
    }
    const flights: Flight[] = [];
    const ownerTag = new Map<string, string>();
    let nextId = 0;

    const addFlight = <T,>(kind: Flight["kind"], todoId: string, signal?: AbortSignal): Promise<T> => {
      const owner = credentialOwner();
      const d = deferred<T>();
      const f: Flight = {
        id: ++nextId,
        kind,
        todoId,
        owner,
        ownerTag: ownerTag.get(owner) ?? "unk",
        aborted: false,
        deferred: d as Deferred<unknown>,
      };
      signal?.addEventListener("abort", () => {
        f.aborted = true;
        if (f.id % 2 === 1 && !d.settled) d.reject(new DOMException("aborted", "AbortError"));
      }, { once: true });
      flights.push(f);
      return d.promise;
    };

    mocks.pipeline.mockImplementation((id: string, _m?: string, signal?: AbortSignal) => addFlight("read", id, signal));
    mocks.cancel.mockImplementation((id: string) => addFlight("cancel", id));
    mocks.resume.mockImplementation((id: string) => addFlight("resume", id));
    mocks.dispatch.mockImplementation((id: string) => addFlight("dispatch", id));
    mocks.hotSwap.mockImplementation((id: string) => addFlight("hotswap", id));
    mocks.roles.mockImplementation(() => addFlight<CollaborationRole[]>("roles", ""));

    const announced: Array<{ todoId: string; owner: string }> = [];
    mocks.announce.mockImplementation((todoId: string) => {
      announced.push({ todoId, owner: credentialOwner() });
    });

    const stats = {
      taskSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      mutationsStarted: 0,
      doubleClicksBlocked: 0,
      readsResolved: 0,
      mutationsResolved: 0,
      mutationsRejected: 0,
      crossOwnerSuppressed: 0,
      sameOwnerUnmountReconciled: 0,
      crossOwnerAnnouncements: 0,
    };

    const todoIds = ["todo_a", "todo_b"] as const;

    for (const seed of [19, 47, 83, 127]) {
      const rng = createPrng(seed);
      flights.length = 0;
      ownerTag.clear();
      announced.length = 0;
      let ownerIdx = 0;
      let mounted = true;
      let activeTodo: (typeof todoIds)[number] = "todo_a";

      const switchOwner = async () => {
        ownerIdx++;
        const tag = `o${seed}_${ownerIdx}`;
        await act(async () => {
          Object.assign(getState(), {
            todos: [makeTodo("todo_a", `${tag}_todo_a`), makeTodo("todo_b", `${tag}_todo_b`)],
          });
          setToken(`mbt-rpr-${tag}`);
        });
        ownerTag.set(credentialOwner(), tag);
      };

      const renderRail = async () => {
        await act(async () => {
          root.render(mounted ? <><RolePipelineRail todoId={activeTodo} /><Toasts /></> : null);
        });
      };

      await switchOwner();
      await renderRail();

      for (let step = 0; step < 65; step++) {
        const curOwner = credentialOwner();
        const curTag = ownerTag.get(curOwner)!;
        const pending = flights.filter((f) => !f.deferred.settled);

        if (mounted) {
          const text = host.textContent ?? "";
          const stageMatch = text.match(/@(o\d+_\d+)_(todo_[ab])-stage1/);
          if (stageMatch) {
            expect(stageMatch[1]).toBe(curTag);
            expect(stageMatch[2]).toBe(activeTodo);
          }
        }

        const roll = rng.int(100);
        const resumeBtn = mounted ? host.querySelector<HTMLButtonElement>('[data-testid="role-pipeline-resume"]') : null;
        const cancelBtn = mounted ? host.querySelector<HTMLButtonElement>('[data-testid="role-pipeline-cancel"]') : null;
        const actionBtn = rng.bool(0.5) ? (resumeBtn ?? cancelBtn) : (cancelBtn ?? resumeBtn);
        if (actionBtn && !actionBtn.disabled && roll < 42) {
          const mutsBefore = flights.filter((f) => f.kind === "cancel" || f.kind === "resume").length;
          await act(async () => {
            actionBtn.click();
            actionBtn.click();
          });
          const mutsAfter = flights.filter((f) => f.kind === "cancel" || f.kind === "resume").length;
          expect(mutsAfter - mutsBefore).toBeLessThanOrEqual(1);
          if (mutsAfter - mutsBefore === 1) {
            stats.mutationsStarted++;
            stats.doubleClicksBlocked++;
          }
        } else if (mounted && roll < 22) {
          activeTodo = activeTodo === "todo_a" ? "todo_b" : "todo_a";
          stats.taskSwitches++;
          await renderRail();
        } else if (roll < 34) {
          await switchOwner();
          stats.ownerSwitches++;
        } else if (roll < 44) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await renderRail();
        } else if (pending.length > 0) {
          const liveReads = pending.filter((f) => f.kind === "read" && !f.aborted && f.owner === curOwner && f.todoId === activeTodo);
          const flight = liveReads.length > 0 && rng.bool(0.55) ? rng.pick(liveReads) : rng.pick(pending);
          const sameOwner = flight.owner === curOwner;
          const announcedBefore = announced.length;

          if (flight.kind === "roles") {
            await act(async () => {
              flight.deferred.resolve([{ role: `@${flight.ownerTag}-alt`, name: "Alt", purpose: "alt" }]);
            });
          } else if (flight.kind === "read") {
            stats.readsResolved++;
            await act(async () => {
              flight.deferred.resolve(makePipeline(flight.todoId, `${flight.ownerTag}_${flight.todoId}`, { revision: 5 }));
            });
          } else {
            if (rng.bool(0.7)) {
              stats.mutationsResolved++;
              await act(async () => {
                flight.deferred.resolve(makePipeline(flight.todoId, `${flight.ownerTag}_${flight.todoId}`, {
                  state: flight.kind === "cancel" ? "cancelled" : "rework",
                  revision: 6,
                }));
              });
            } else {
              stats.mutationsRejected++;
              await act(async () => {
                flight.deferred.reject(new Error(`mut-err-${flight.id}`));
              });
            }
          }
          await flush();

          const newAnnouncements = announced.slice(announcedBefore);
          if (!sameOwner) {
            if (newAnnouncements.length > 0) stats.crossOwnerAnnouncements += newAnnouncements.length;
            if (flight.kind !== "roles") stats.crossOwnerSuppressed++;
          } else if (!mounted && (flight.kind === "cancel" || flight.kind === "resume") && newAnnouncements.length > 0) {
            stats.sameOwnerUnmountReconciled++;
          }
        }
      }

      for (const f of flights.filter((x) => !x.deferred.settled)) {
        await act(async () => f.deferred.resolve(f.kind === "roles" ? [] : null));
      }
      await flush();
    }

    expect(stats.crossOwnerAnnouncements).toBe(0);
    expect(stats.taskSwitches).toBeGreaterThan(5);
    expect(stats.ownerSwitches).toBeGreaterThan(5);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.readsResolved).toBeGreaterThan(5);
    expect(stats.mutationsStarted).toBeGreaterThan(3);
    expect(stats.doubleClicksBlocked).toBeGreaterThan(3);
    expect(stats.mutationsResolved).toBeGreaterThan(2);
    expect(stats.mutationsRejected).toBeGreaterThan(0);
    expect(stats.crossOwnerSuppressed).toBeGreaterThan(0);
  });
});
