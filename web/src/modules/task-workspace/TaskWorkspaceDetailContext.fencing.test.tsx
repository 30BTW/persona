// @vitest-environment jsdom
import { act, useLayoutEffect, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearTaskCache, taskID, taskManagerID, type TaskDetailsResponse } from "../../features/tasks";
import { setToken } from "../../lib/api";
import { reset } from "../../lib/store";
import { createPrng } from "../../test/mbt-engine";
import {
  TaskDetailHeaderContext,
  type TaskDetailBreadcrumbData,
  type TaskDetailHeaderBridge,
} from "../../views/tasks/TaskDetailHeaderContext";
import { clearWorkspaceCache } from "./api";
import { TaskWorkspaceDetailContext } from "./TaskWorkspaceDetailContext";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function okJson(body: unknown, status = 200): Response {
  return {
    ok: status >= 200 && status < 300,
    status,
    headers: new Headers({ "Content-Type": "application/json" }),
    text: async () => JSON.stringify(body),
    json: async () => body,
  } as unknown as Response;
}

const flush = async () => {
  for (let i = 0; i < 10; i += 1) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setInputValue(el: HTMLInputElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

const makeDetail = (id: string, manager: string, title: string): TaskDetailsResponse => ({
  task: {
    id: taskID(id),
    manager: taskManagerID(manager),
    title: title as never,
    notes: "",
    phase: "working",
    created_at: "2026-12-01T08:00:00Z",
    updated_at: "2026-12-01T11:00:00Z",
    done_at: null,
    quiet: false,
    agents: [],
  },
  criteria: [],
  rounds: [],
  decisions: [],
  links: [],
  gates: [],
});

const makeBoardFor = (taskId: string, dirId: string, dirLabel: string, repoId: string) => ({
  status_groups: [
    {
      status: "in_progress",
      count: 1,
      entries: [
        {
          todo_id: taskId,
          direction_id: dirId,
          repo_ids: [repoId],
        },
      ],
    },
  ],
  direction_groups: [
    {
      direction_id: dirId,
      label: dirLabel,
      todo_ids: [taskId],
      counts: {
        needs_you: 0,
        can_wait: 0,
        in_progress: 1,
        pending_review: 0,
        waiting: 0,
        todo: 0,
        someday: 0,
        done: 0,
        cancelled: 0,
        open_total: 1,
      },
    },
  ],
  project_groups: [],
  pending_decisions: [],
  sidebar_tree: [],
  counts: {
    needs_you: 0,
    can_wait: 0,
    in_progress: 1,
    pending_review: 0,
    waiting: 0,
    todo: 0,
    someday: 0,
    done: 0,
    cancelled: 0,
    open_total: 1,
  },
});

const EMPTY_BOARD = {
  status_groups: [],
  direction_groups: [],
  project_groups: [],
  pending_decisions: [],
  sidebar_tree: [],
  counts: {
    needs_you: 0,
    can_wait: 0,
    in_progress: 0,
    pending_review: 0,
    waiting: 0,
    todo: 0,
    someday: 0,
    done: 0,
    cancelled: 0,
    open_total: 0,
  },
};

describe("TaskWorkspaceDetailContext scope fencing", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    localStorage.clear();
    clearTaskCache();
    clearWorkspaceCache();
    setToken("owner-a");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    reset();
    clearTaskCache();
    clearWorkspaceCache();
    setToken("");
    vi.unstubAllGlobals();
  });

  it("never paints stale subtasks or breadcrumbs on the first render after switching task or credential owner", async () => {
    const paintLeaks: string[] = [];
    let currentScopeLabel = "owner-a|mgr-a|todo_a";

    function PaintProbe({ scopeLabel, children }: { scopeLabel: string; children: ReactNode }) {
      useLayoutEffect(() => {
        if (!scopeLabel.startsWith("owner-a|mgr-a|todo_a")) {
          if (host.querySelector('[data-subtask-id="sub_a"]')) {
            paintLeaks.push(`sub_a painted under ${scopeLabel}`);
          }
        }
      });
      return <>{children}</>;
    }

    const breadcrumbs: Array<{ scope: string; data: TaskDetailBreadcrumbData | null }> = [];
    const bridge: TaskDetailHeaderBridge = {
      setBreadcrumb: (data) => breadcrumbs.push({ scope: currentScopeLabel, data }),
      setRepositories: () => {},
    };

    const wrap = (scopeLabel: string, node: ReactNode) => (
      <TaskDetailHeaderContext.Provider value={bridge}>
        <PaintProbe scopeLabel={scopeLabel}>{node}</PaintProbe>
      </TaskDetailHeaderContext.Provider>
    );

    const pendingTaskB = deferred<Response>();

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          return currentScopeLabel.startsWith("owner-a|mgr-a")
            ? Promise.resolve(okJson(makeBoardFor("todo_a", "dir-a", "Direction A", "repo-a")))
            : pendingTaskB.promise;
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return currentScopeLabel.startsWith("owner-a|mgr-a")
            ? Promise.resolve(okJson({ directions: [{ id: "dir-a", name: "Direction A" }] }))
            : pendingTaskB.promise;
        }
        if (url.pathname === "/api/v1/assistant/repositories") {
          return Promise.resolve(okJson({ repositories: [] }));
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_a") {
          return currentScopeLabel.startsWith("owner-a|mgr-a")
            ? Promise.resolve(
                okJson({
                  task_id: "todo_a",
                  part_of: "parent_a",
                  parent: { id: "parent_a", manager: "mgr-a", title: "Parent A", phase: "working" },
                  children: ["sub_a"],
                  child_items: [{ id: "sub_a", manager: "mgr-a", title: "Subtask A", phase: "working" }],
                }),
              )
            : pendingTaskB.promise;
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_b") {
          return pendingTaskB.promise;
        }
        return Promise.resolve(okJson({}));
      }),
    );

    act(() =>
      root.render(
        wrap(
          "owner-a|mgr-a|todo_a",
          <TaskWorkspaceDetailContext
            taskId="todo_a"
            manager="mgr-a"
            detail={makeDetail("todo_a", "mgr-a", "Task A")}
            canWrite
            onOpenTask={vi.fn()}
            onMutated={vi.fn()}
          />,
        ),
      ),
    );
    await flush();

    expect(host.querySelector('[data-subtask-id="sub_a"]')).not.toBeNull();
    expect(breadcrumbs.at(-1)?.data?.parent?.id).toBe("parent_a");

    // 1) Switch to Task B under Manager B while Task B's reads are still pending.
    breadcrumbs.length = 0;
    currentScopeLabel = "owner-a|mgr-b|todo_b";
    act(() =>
      root.render(
        wrap(
          "owner-a|mgr-b|todo_b",
          <TaskWorkspaceDetailContext
            taskId="todo_b"
            manager="mgr-b"
            detail={makeDetail("todo_b", "mgr-b", "Task B")}
            canWrite
            onOpenTask={vi.fn()}
            onMutated={vi.fn()}
          />,
        ),
      ),
    );

    expect(paintLeaks).toEqual([]);
    expect(breadcrumbs.some((b) => b.data?.parent?.id === "parent_a" || b.data?.direction?.id === "dir-a")).toBe(false);
    expect(host.querySelector('[data-subtask-id="sub_a"]')).toBeNull();

    // 2) Re-load Task A under owner-a, then switch credential owner to owner-b with the SAME taskId & manager.
    currentScopeLabel = "owner-a|mgr-a|todo_a";
    act(() =>
      root.render(
        wrap(
          "owner-a|mgr-a|todo_a",
          <TaskWorkspaceDetailContext
            taskId="todo_a"
            manager="mgr-a"
            detail={makeDetail("todo_a", "mgr-a", "Task A")}
            canWrite
            onOpenTask={vi.fn()}
            onMutated={vi.fn()}
          />,
        ),
      ),
    );
    await flush();
    expect(host.querySelector('[data-subtask-id="sub_a"]')).not.toBeNull();

    breadcrumbs.length = 0;
    currentScopeLabel = "owner-b|mgr-a|todo_a";
    act(() => {
      setToken("owner-b");
    });

    expect(paintLeaks).toEqual([]);
    expect(breadcrumbs.some((b) => b.data?.parent?.id === "parent_a" || b.data?.direction?.id === "dir-a")).toBe(false);
    expect(host.querySelector('[data-subtask-id="sub_a"]')).toBeNull();
  });

  it("scopes doneOverride to (owner, manager, taskId) instead of taskId alone", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return Promise.resolve(okJson(EMPTY_BOARD));
        if (url.pathname === "/api/v1/modules/task-workspace/directions") return Promise.resolve(okJson({ directions: [] }));
        if (url.pathname === "/api/v1/assistant/repositories") return Promise.resolve(okJson({ repositories: [] }));
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_shared") {
          return Promise.resolve(
            okJson({
              task_id: "todo_shared",
              part_of: "",
              children: ["open_1", "done_1"],
              child_items: [
                { id: "open_1", manager: "mgr-a", title: "Open 1", phase: "working" },
                { id: "done_1", manager: "mgr-a", title: "Done 1", phase: "done" },
              ],
            }),
          );
        }
        return Promise.resolve(okJson({}));
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_shared"
          manager="mgr-a"
          detail={makeDetail("todo_shared", "mgr-a", "Shared")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();

    // Completed subtasks are folded by default because there is an open subtask.
    expect(host.querySelector('[data-testid="tw-detail-children-done-list"]')).toBeNull();

    // Expand completed subtasks on mgr-a.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-detail-children-done-toggle"]')!.click());
    expect(host.querySelector('[data-testid="tw-detail-children-done-list"]')).not.toBeNull();

    // Switch manager to mgr-b with the SAME taskId: doneOverride from mgr-a must NOT bleed into mgr-b.
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_shared"
          manager="mgr-b"
          detail={makeDetail("todo_shared", "mgr-b", "Shared")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="tw-detail-children-done-list"]')).toBeNull();
  });

  it("ignores Escape close while quick-add is busy and suppresses onMutated after unmount", async () => {
    const createGate = deferred<Response>();
    const onMutated = vi.fn();

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return Promise.resolve(okJson(EMPTY_BOARD));
        if (url.pathname === "/api/v1/modules/task-workspace/directions") return Promise.resolve(okJson({ directions: [] }));
        if (url.pathname === "/api/v1/assistant/repositories") return Promise.resolve(okJson({ repositories: [] }));
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_a") {
          return Promise.resolve(okJson({ task_id: "todo_a", part_of: "", children: [], child_items: [] }));
        }
        if (url.pathname === "/api/v1/tasks" && init?.method === "POST") {
          return createGate.promise;
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/sub_created" && init?.method === "PUT") {
          return Promise.resolve(okJson({ task_id: "sub_created", part_of: "todo_a" }));
        }
        return Promise.resolve(okJson({}));
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_a"
          manager="mgr-a"
          detail={makeDetail("todo_a", "mgr-a", "Task A")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={onMutated}
        />,
      ),
    );
    await flush();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-subtask-quick-add-trigger"]')!.click());
    const input = host.querySelector<HTMLInputElement>('[data-testid="tw-subtask-quick-add-input"]')!;
    act(() => setInputValue(input, "In-flight subtask"));
    act(() => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });

    // Escape pressed while quick-add is busy must NOT close or wipe the quick-add input.
    act(() => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(host.querySelector('[data-testid="tw-subtask-quick-add-box"]')).not.toBeNull();
    expect(host.querySelector<HTMLInputElement>('[data-testid="tw-subtask-quick-add-input"]')?.value).toBe("In-flight subtask");

    // Unmount before create resolves: onMutated must NOT fire after unmount.
    act(() => root.unmount());
    createGate.resolve(
      okJson({
        task: { id: "sub_created", manager: "mgr-a", title: "In-flight subtask", updated_at: "2026-12-01T12:00:00Z" },
      }),
    );
    await flush();
    expect(onMutated).not.toHaveBeenCalled();

    // Recreate root for afterEach cleanup.
    root = createRoot(host);
  });

  it("bounded seeded MBT: preserves scope isolation for subtasks and breadcrumbs across interleaved switches and out-of-order responses", async () => {
    const stats = {
      scopeSwitches: 0,
      ownerSwitches: 0,
      staleResponsesIgnored: 0,
      validRenders: 0,
    };

    const owners = ["mbt-a", "mbt-b"] as const;
    const managers = ["mgr-1", "mgr-2"] as const;
    const tasks = ["t-1", "t-2"] as const;

    for (const seed of [7, 29, 83]) {
      const prng = createPrng(seed);
      clearWorkspaceCache();
      let ownerIdx = 0;
      let mgrIdx = 0;
      let taskIdx = 0;
      setToken(owners[ownerIdx]!);

      interface PendingReq {
        kind: "board" | "directions" | "repos" | "hierarchy";
        scopeTag: string;
        taskId: string;
        manager: string;
        gate: Deferred<Response>;
      }
      const pending: PendingReq[] = [];
      let latestBreadcrumb: TaskDetailBreadcrumbData | null = null;
      const activeScopeTag = () => `${owners[ownerIdx]}|${managers[mgrIdx]}|${tasks[taskIdx]}`;

      const bridge: TaskDetailHeaderBridge = {
        setBreadcrumb: (data) => {
          latestBreadcrumb = data;
          if (data?.parent?.id) {
            // Core invariant: published parent breadcrumb MUST belong to the active scope!
            expect(data.parent.id).toBe(`parent:${activeScopeTag()}`);
          }
        },
        setRepositories: () => {},
      };

      vi.stubGlobal(
        "fetch",
        vi.fn((input: string) => {
          const url = new URL(input, "http://hub.example.com");
          const scopeTag = activeScopeTag();
          const gate = deferred<Response>();
          if (url.pathname === "/api/v1/modules/task-workspace/board") {
            pending.push({ kind: "board", scopeTag, taskId: tasks[taskIdx]!, manager: managers[mgrIdx]!, gate });
          } else if (url.pathname === "/api/v1/modules/task-workspace/directions") {
            pending.push({ kind: "directions", scopeTag, taskId: tasks[taskIdx]!, manager: managers[mgrIdx]!, gate });
          } else if (url.pathname === "/api/v1/assistant/repositories") {
            pending.push({ kind: "repos", scopeTag, taskId: tasks[taskIdx]!, manager: managers[mgrIdx]!, gate });
          } else if (url.pathname.startsWith("/api/v1/modules/task-workspace/hierarchy/")) {
            const reqTask = url.pathname.split("/").at(-1)!;
            pending.push({ kind: "hierarchy", scopeTag, taskId: reqTask, manager: managers[mgrIdx]!, gate });
          } else {
            return Promise.resolve(okJson({}));
          }
          return gate.promise;
        }),
      );

      const checkDomInvariants = () => {
        const curTag = activeScopeTag();
        const rows = [...host.querySelectorAll('[data-testid="tw-detail-subtask-row"]')];
        for (const row of rows) {
          expect(row.getAttribute("data-subtask-id")).toBe(`sub:${curTag}`);
        }
        if (latestBreadcrumb?.parent?.id) {
          expect(latestBreadcrumb.parent.id).toBe(`parent:${curTag}`);
        }
      };

      const paintErrors: string[] = [];
      function MbtPaintGuard({ children }: { children: ReactNode }) {
        useLayoutEffect(() => {
          const curTag = activeScopeTag();
          const rows = [...host.querySelectorAll('[data-testid="tw-detail-subtask-row"]')];
          for (const row of rows) {
            const id = row.getAttribute("data-subtask-id");
            if (id !== `sub:${curTag}`) {
              paintErrors.push(`painted ${id} under ${curTag}`);
            }
          }
        });
        return <>{children}</>;
      }

      const renderCurrent = () => {
        const curTask = tasks[taskIdx]!;
        const curMgr = managers[mgrIdx]!;
        act(() =>
          root.render(
            <TaskDetailHeaderContext.Provider value={bridge}>
              <MbtPaintGuard>
                <TaskWorkspaceDetailContext
                  taskId={curTask}
                  manager={curMgr}
                  detail={makeDetail(curTask, curMgr, `Title ${curTask}`)}
                  canWrite
                  onOpenTask={vi.fn()}
                  onMutated={vi.fn()}
                />
              </MbtPaintGuard>
            </TaskDetailHeaderContext.Provider>,
          ),
        );
      };

      renderCurrent();
      checkDomInvariants();

      for (let step = 0; step < 50; step += 1) {
        const roll = prng.int(100);
        if (pending.length > 0 && roll < 62) {
          const idx = prng.int(pending.length);
          const req = pending.splice(idx, 1)[0]!;
          const stale = req.scopeTag !== activeScopeTag();
          if (req.kind === "board") {
            req.gate.resolve(okJson(EMPTY_BOARD));
          } else if (req.kind === "directions") {
            req.gate.resolve(okJson({ directions: [] }));
          } else if (req.kind === "repos") {
            req.gate.resolve(okJson({ repositories: [] }));
          } else {
            req.gate.resolve(
              okJson({
                task_id: req.taskId,
                part_of: `parent:${req.scopeTag}`,
                parent: { id: `parent:${req.scopeTag}`, manager: req.manager, title: `P ${req.scopeTag}`, phase: "working" },
                children: [`sub:${req.scopeTag}`],
                child_items: [{ id: `sub:${req.scopeTag}`, manager: req.manager, title: `S ${req.scopeTag}`, phase: "working" }],
              }),
            );
          }
          await flush();
          if (stale) {
            stats.staleResponsesIgnored += 1;
          } else if (req.kind === "hierarchy") {
            if (host.querySelector(`[data-subtask-id="sub:${activeScopeTag()}"]`)) {
              stats.validRenders += 1;
            }
          }
        } else if (roll < 86) {
          if (prng.int(2) === 0) taskIdx = (taskIdx + 1) % tasks.length;
          else mgrIdx = (mgrIdx + 1) % managers.length;
          stats.scopeSwitches += 1;
          renderCurrent();
        } else {
          ownerIdx = (ownerIdx + 1) % owners.length;
          stats.ownerSwitches += 1;
          act(() => {
            setToken(owners[ownerIdx]!);
          });
        }
        checkDomInvariants();
        expect(paintErrors).toEqual([]);
      }
    }

    // Anti-vacuity assertions
    expect(stats.scopeSwitches).toBeGreaterThan(5);
    expect(stats.ownerSwitches).toBeGreaterThan(3);
    expect(stats.staleResponsesIgnored).toBeGreaterThan(5);
    expect(stats.validRenders).toBeGreaterThan(3);
  });
});
