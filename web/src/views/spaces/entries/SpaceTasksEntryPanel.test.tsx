// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Task } from "../../../lib/routines";
import * as entries from "../../../lib/space-entries";
import { createPrng } from "../../../test/mbt-engine";
import { SpaceTasksEntryPanel } from "./SpaceTasksEntryPanel";

const toasts = vi.hoisted(() => [] as { text: string; tone?: string }[]);

vi.mock("../../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../../ui/atoms")>();
  return {
    ...actual,
    toast: (text: string, tone?: string) => {
      toasts.push({ text, tone });
    },
  };
});

vi.mock("../../../lib/space-entries", async (orig) => {
  const actual = await orig<typeof import("../../../lib/space-entries")>();
  return {
    ...actual,
    listAssistantTasks: vi.fn(),
    createSpaceTask: vi.fn(),
    setSpaceTaskEnabled: vi.fn(),
    deleteAssistantTask: vi.fn(),
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const taskOf = (id: string, title: string, space: string, enabled = true): Task => ({
  id,
  title,
  prompt: "Check status",
  repeat: "daily",
  time: "09:00",
  weekdays: [],
  enabled,
  space,
  fresh_each_run: false,
});

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const typeInto = (node: HTMLInputElement | HTMLTextAreaElement, value: string) =>
  act(async () => {
    const proto = node instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(node, value);
    node.dispatchEvent(new Event("input", { bubbles: true }));
  });

beforeEach(() => {
  vi.resetAllMocks();
  toasts.length = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("SpaceTasksEntryPanel", () => {
  it("prevents stale space load responses from overwriting a newly selected space", async () => {
    let resolveAlpha!: (tasks: Task[]) => void;
    let resolveBeta!: (tasks: Task[]) => void;
    vi.mocked(entries.listAssistantTasks)
      .mockImplementationOnce(() => new Promise<Task[]>((r) => { resolveAlpha = r; }))
      .mockImplementationOnce(() => new Promise<Task[]>((r) => { resolveBeta = r; }));

    await act(async () => {
      root.render(<SpaceTasksEntryPanel slug="alpha" spaceTitle="Alpha" />);
    });
    await act(async () => {
      root.render(<SpaceTasksEntryPanel slug="beta" spaceTitle="Beta" />);
    });

    resolveBeta([taskOf("t-beta", "Beta routine", "beta")]);
    await flush();
    expect(host.textContent).toContain("Beta routine");

    // Slow response for alpha arrives later and must not replace beta's list.
    resolveAlpha([taskOf("t-alpha", "Alpha routine", "alpha")]);
    await flush();
    expect(host.textContent).toContain("Beta routine");
    expect(host.textContent).not.toContain("Alpha routine");
  });

  it("prevents rapid double-clicks on create, toggle, and delete confirm from sending duplicate mutations", async () => {
    const alphaTask = taskOf("t-1", "Morning check", "alpha", true);
    let resolveCreate!: (task: Task) => void;
    let resolveToggle!: (task: Task) => void;
    let resolveDelete!: () => void;

    vi.mocked(entries.listAssistantTasks).mockResolvedValue([alphaTask]);
    vi.mocked(entries.createSpaceTask).mockImplementation(() => new Promise<Task>((r) => { resolveCreate = r; }));
    vi.mocked(entries.setSpaceTaskEnabled).mockImplementation(() => new Promise<Task>((r) => { resolveToggle = r; }));
    vi.mocked(entries.deleteAssistantTask).mockImplementation(() => new Promise<void>((r) => { resolveDelete = r; }));

    await act(async () => {
      root.render(<SpaceTasksEntryPanel slug="alpha" spaceTitle="Alpha" />);
    });
    await flush();

    await typeInto(host.querySelector<HTMLInputElement>('[data-testid="space-task-name"]')!, "Daily digest");
    await typeInto(host.querySelector<HTMLTextAreaElement>('[data-testid="space-task-prompt"]')!, "Summarize updates");
    const createBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-task-create"]')!;
    await act(async () => {
      createBtn.click();
      createBtn.click();
    });
    expect(entries.createSpaceTask).toHaveBeenCalledTimes(1);
    resolveCreate(taskOf("t-2", "Daily digest", "alpha"));
    await flush();

    const toggleBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-task-list"] [role="switch"]')!;
    await act(async () => {
      toggleBtn.click();
      toggleBtn.click();
    });
    expect(entries.setSpaceTaskEnabled).toHaveBeenCalledTimes(1);
    resolveToggle({ ...alphaTask, enabled: false });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-task-delete"]')!.click();
    });
    const confirmBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-task-delete-confirm"]')!;
    await act(async () => {
      confirmBtn.click();
      confirmBtn.click();
    });
    expect(entries.deleteAssistantTask).toHaveBeenCalledTimes(1);
    resolveDelete();
    await flush();
  });

  it("resets delete confirmation on space switch and suppresses onMutated after unmount", async () => {
    let resolveCreate!: (task: Task) => void;
    const onMutated = vi.fn();
    vi.mocked(entries.listAssistantTasks).mockResolvedValue([
      taskOf("t-1", "Alpha routine", "alpha"),
      taskOf("t-2", "Beta routine", "beta"),
    ]);
    vi.mocked(entries.createSpaceTask).mockImplementation(() => new Promise<Task>((r) => { resolveCreate = r; }));

    await act(async () => {
      root.render(<SpaceTasksEntryPanel slug="alpha" spaceTitle="Alpha" onMutated={onMutated} />);
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-task-delete"]')!.click();
    });
    expect(host.querySelector('[data-testid="space-task-delete-confirm"]')).not.toBeNull();

    // Switching space clears any armed delete confirmation from the previous space.
    await act(async () => {
      root.render(<SpaceTasksEntryPanel slug="beta" spaceTitle="Beta" onMutated={onMutated} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="space-task-delete-confirm"]')).toBeNull();

    // Unmounting while createSpaceTask is pending must not call onMutated on late completion.
    await typeInto(host.querySelector<HTMLInputElement>('[data-testid="space-task-name"]')!, "Late task");
    await typeInto(host.querySelector<HTMLTextAreaElement>('[data-testid="space-task-prompt"]')!, "Run late");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-task-create"]')!.click();
    });
    act(() => root.unmount());
    resolveCreate(taskOf("t-3", "Late task", "beta"));
    await flush();
    expect(onMutated).not.toHaveBeenCalled();
  });

  it("keeps a newly created task visible when a concurrent toggle invalidates the post-create refresh", async () => {
    const existing = taskOf("t-1", "Existing routine", "alpha", true);
    const created = taskOf("t-2", "Fresh routine", "alpha", true);
    const toggledExisting = { ...existing, enabled: false };
    const onMutated = vi.fn();

    let resolvePostCreateLoad!: (tasks: Task[]) => void;
    let resolveToggle!: (task: Task) => void;
    let resolvePostToggleLoad!: (tasks: Task[]) => void;

    vi.mocked(entries.listAssistantTasks)
      .mockResolvedValueOnce([existing])
      .mockImplementationOnce(() => new Promise<Task[]>((r) => { resolvePostCreateLoad = r; }))
      .mockImplementationOnce(() => new Promise<Task[]>((r) => { resolvePostToggleLoad = r; }));
    vi.mocked(entries.createSpaceTask).mockResolvedValueOnce(created);
    vi.mocked(entries.setSpaceTaskEnabled).mockImplementationOnce(
      () => new Promise<Task>((r) => { resolveToggle = r; }),
    );

    await act(async () => {
      root.render(<SpaceTasksEntryPanel slug="alpha" spaceTitle="Alpha" onMutated={onMutated} />);
    });
    await flush();

    // Create succeeds, starting a post-create GET /assistant/tasks refresh that stays pending.
    await typeInto(host.querySelector<HTMLInputElement>('[data-testid="space-task-name"]')!, "Fresh routine");
    await typeInto(host.querySelector<HTMLTextAreaElement>('[data-testid="space-task-prompt"]')!, "Check metrics");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-task-create"]')!.click();
    });
    await flush();
    expect(entries.listAssistantTasks).toHaveBeenCalledTimes(2);
    expect(host.textContent).toContain("Fresh routine");

    // Toggle the existing row while the post-create refresh is still pending.
    const switches = host.querySelectorAll<HTMLButtonElement>('[data-testid="space-task-row"] [role="switch"]');
    expect(switches).toHaveLength(2);
    await act(async () => {
      switches[0]!.click();
    });
    await flush();
    expect(host.textContent).toContain("Fresh routine");
    expect(host.querySelectorAll<HTMLButtonElement>('[data-testid="space-task-row"] [role="switch"]')[0]?.getAttribute("aria-checked")).toBe("false");

    // Toggle PUT settles and starts an authoritative post-toggle refresh.
    resolveToggle(toggledExisting);
    await flush();
    expect(entries.listAssistantTasks).toHaveBeenCalledTimes(3);
    expect(host.textContent).toContain("Fresh routine");

    // The invalidated post-create refresh arrives late with pre-toggle state and must be ignored.
    resolvePostCreateLoad([existing, created]);
    await flush();
    expect(host.textContent).toContain("Fresh routine");
    expect(host.querySelectorAll<HTMLButtonElement>('[data-testid="space-task-row"] [role="switch"]')[0]?.getAttribute("aria-checked")).toBe("false");

    // The authoritative post-toggle refresh reconciles both mutations.
    resolvePostToggleLoad([toggledExisting, created]);
    await flush();
    const rows = [...host.querySelectorAll('[data-testid="space-task-row"]')];
    expect(rows).toHaveLength(2);
    expect(rows[0]!.textContent).toContain("Existing routine");
    expect(rows[0]!.querySelector('[role="switch"]')?.getAttribute("aria-checked")).toBe("false");
    expect(rows[1]!.textContent).toContain("Fresh routine");
    expect(rows[1]!.querySelector('[role="switch"]')?.getAttribute("aria-checked")).toBe("true");
    expect(onMutated).toHaveBeenCalledTimes(2);
  });

  it("enforces epoch, load sequence, and mutation lock invariants across bounded seeded interleavings", async () => {
    const spaces = ["alpha", "beta", "gamma"] as const;
    const seeds = [11, 23, 37, 53, 71, 89, 107, 131, 157, 179, 197, 223];
    const hits = {
      staleLoadResolveDropped: 0,
      staleLoadRejectDropped: 0,
      sameSpaceRetry: 0,
      sameSpaceStaleLoadDropped: 0,
      createDupBurstBlocked: 0,
      toggleDupBurstBlocked: 0,
      deleteDupBurstBlocked: 0,
      liveCreateSucceeded: 0,
      liveCreateFailed: 0,
      liveToggleSucceeded: 0,
      liveToggleFailed: 0,
      toggleDuringPendingCreateRefresh: 0,
      liveDeleteSucceeded: 0,
      liveDeleteFailed: 0,
      staleMutationDropped: 0,
      scopeSwitch: 0,
      unmountDrop: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      vi.resetAllMocks();
      toasts.length = 0;

      interface PendingLoad {
        id: number;
        epoch: number;
        seq: number;
        slug: string;
        settled: boolean;
        postCreateEpoch?: number;
        postDeleteEpoch?: number;
        postToggleSuccessEpoch?: number;
        postToggleFailEpoch?: number;
        resolve: (tasks: Task[]) => void;
        reject: (err: Error) => void;
      }
      interface PendingCreate {
        id: number;
        epoch: number;
        slug: string;
        title: string;
        settled: boolean;
        resolve: (task: Task) => void;
        reject: (err: Error) => void;
      }
      interface PendingToggle {
        id: number;
        epoch: number;
        slug: string;
        task: Task;
        nextEnabled: boolean;
        settled: boolean;
        resolve: (task: Task) => void;
        reject: (err: Error) => void;
      }
      interface PendingDelete {
        id: number;
        epoch: number;
        slug: string;
        taskId: string;
        settled: boolean;
        resolve: () => void;
        reject: (err: Error) => void;
      }

      const loads: PendingLoad[] = [];
      const creates: PendingCreate[] = [];
      const toggles: PendingToggle[] = [];
      const deletes: PendingDelete[] = [];
      let nextReqId = 1;

      let mounted = true;
      let curSlug: string = spaces[0];
      let epoch = 1;
      let loadSeq = 0;
      let creatingInEpoch = false;
      let rowBusyInEpoch = false;
      let expectedOnMutated = 0;
      let expectedToasts = 0;
      let expectedLoadError = false;
      const model: { tasks: Task[] | null } = { tasks: null };
      let committedCreatesInEpoch: Task[] = [];
      const onMutated = vi.fn();

      const nextLoadTag: {
        postCreateEpoch?: number;
        postDeleteEpoch?: number;
        postToggleSuccessEpoch?: number;
        postToggleFailEpoch?: number;
      } = {};

      vi.mocked(entries.listAssistantTasks).mockImplementation(
        () =>
          new Promise<Task[]>((resolve, reject) => {
            loadSeq += 1;
            const entry: PendingLoad = {
              id: nextReqId++,
              epoch,
              seq: loadSeq,
              slug: curSlug,
              settled: false,
              ...(nextLoadTag.postCreateEpoch !== undefined ? { postCreateEpoch: nextLoadTag.postCreateEpoch } : {}),
              ...(nextLoadTag.postDeleteEpoch !== undefined ? { postDeleteEpoch: nextLoadTag.postDeleteEpoch } : {}),
              ...(nextLoadTag.postToggleSuccessEpoch !== undefined ? { postToggleSuccessEpoch: nextLoadTag.postToggleSuccessEpoch } : {}),
              ...(nextLoadTag.postToggleFailEpoch !== undefined ? { postToggleFailEpoch: nextLoadTag.postToggleFailEpoch } : {}),
              resolve: (tasks) => {
                entry.settled = true;
                resolve(tasks);
              },
              reject: (err) => {
                entry.settled = true;
                reject(err);
              },
            };
            nextLoadTag.postCreateEpoch = undefined;
            nextLoadTag.postDeleteEpoch = undefined;
            nextLoadTag.postToggleSuccessEpoch = undefined;
            nextLoadTag.postToggleFailEpoch = undefined;
            loads.push(entry);
          }),
      );

      vi.mocked(entries.createSpaceTask).mockImplementation(
        (input) =>
          new Promise<Task>((resolve, reject) => {
            const entry: PendingCreate = {
              id: nextReqId++,
              epoch,
              slug: input.space,
              title: input.title,
              settled: false,
              resolve: (task) => {
                entry.settled = true;
                resolve(task);
              },
              reject: (err) => {
                entry.settled = true;
                reject(err);
              },
            };
            creates.push(entry);
          }),
      );

      vi.mocked(entries.setSpaceTaskEnabled).mockImplementation(
        (task, enabled) =>
          new Promise<Task>((resolve, reject) => {
            const entry: PendingToggle = {
              id: nextReqId++,
              epoch,
              slug: curSlug,
              task,
              nextEnabled: enabled,
              settled: false,
              resolve: (saved) => {
                entry.settled = true;
                resolve(saved);
              },
              reject: (err) => {
                entry.settled = true;
                reject(err);
              },
            };
            toggles.push(entry);
          }),
      );

      vi.mocked(entries.deleteAssistantTask).mockImplementation(
        (id) =>
          new Promise<void>((resolve, reject) => {
            const entry: PendingDelete = {
              id: nextReqId++,
              epoch,
              slug: curSlug,
              taskId: id,
              settled: false,
              resolve: () => {
                entry.settled = true;
                resolve();
              },
              reject: (err) => {
                entry.settled = true;
                reject(err);
              },
            };
            deletes.push(entry);
          }),
      );

      const renderCurrent = async () => {
        await act(async () => {
          root.render(<SpaceTasksEntryPanel slug={curSlug} spaceTitle={curSlug.toUpperCase()} onMutated={onMutated} />);
        });
        await flush();
      };

      await renderCurrent();

      const assertInvariants = () => {
        const liveCreates = creates.filter((c) => !c.settled && mounted && c.epoch === epoch);
        const liveRowMutations = [
          ...toggles.filter((t) => !t.settled && mounted && t.epoch === epoch),
          ...deletes.filter((d) => !d.settled && mounted && d.epoch === epoch),
        ];
        expect(liveCreates.length).toBeLessThanOrEqual(1);
        expect(liveRowMutations.length).toBeLessThanOrEqual(1);
        expect(onMutated).toHaveBeenCalledTimes(expectedOnMutated);
        expect(toasts).toHaveLength(expectedToasts);

        if (!mounted) return;
        const text = host.textContent ?? "";
        expect(text).not.toContain("stale-load-");
        expect(text).not.toContain("stale-toggle-");
        for (const other of spaces) {
          if (other !== curSlug) {
            expect(text).not.toContain(`task-${other}-`);
          }
        }
        expect(Boolean(host.querySelector('[data-testid="space-entry-error"]'))).toBe(expectedLoadError);
        if (model.tasks !== null) {
          for (const created of committedCreatesInEpoch) {
            expect(model.tasks.some((item) => item.id === created.id)).toBe(true);
            expect(text).toContain(created.title);
          }
          const rows = [...host.querySelectorAll('[data-testid="space-task-row"]')];
          expect(rows).toHaveLength(model.tasks.length);
          for (let i = 0; i < model.tasks.length; i++) {
            expect(rows[i]!.textContent).toContain(model.tasks[i]!.title);
            const sw = rows[i]!.querySelector<HTMLButtonElement>('[role="switch"]');
            expect(sw?.getAttribute("aria-checked")).toBe(String(model.tasks[i]!.enabled));
          }
        }
      };

      for (let step = 0; step < 52; step++) {
        assertInvariants();
        const openLoads = loads.filter((l) => !l.settled);
        const liveLoad = openLoads.find((l) => mounted && l.epoch === epoch && l.seq === loadSeq);
        const staleLoads = openLoads.filter((l) => l !== liveLoad);
        const openCreates = creates.filter((c) => !c.settled);
        const liveCreate = openCreates.find((c) => mounted && c.epoch === epoch);
        const staleCreates = openCreates.filter((c) => c !== liveCreate);
        const openToggles = toggles.filter((t) => !t.settled);
        const liveToggle = openToggles.find((t) => mounted && t.epoch === epoch);
        const staleToggles = openToggles.filter((t) => t !== liveToggle);
        const openDeletes = deletes.filter((d) => !d.settled);
        const liveDelete = openDeletes.find((d) => mounted && d.epoch === epoch);
        const staleDeletes = openDeletes.filter((d) => d !== liveDelete);
        const allStaleMutations = [...staleCreates, ...staleToggles, ...staleDeletes];
        const roll = rng.int(100);

        if (!mounted) {
          if ((staleLoads.length > 0 || allStaleMutations.length > 0) && roll < 60) {
            if (staleLoads.length > 0 && (allStaleMutations.length === 0 || rng.bool(0.5))) {
              const req = rng.pick(staleLoads);
              hits.unmountDrop += 1;
              if (rng.bool(0.5)) {
                hits.staleLoadResolveDropped += 1;
                req.resolve([taskOf(`stale-l-${req.id}`, `stale-load-${req.id}`, curSlug)]);
              } else {
                hits.staleLoadRejectDropped += 1;
                req.reject(new Error(`stale-load-err-${req.id}`));
              }
            } else {
              const req = rng.pick(allStaleMutations);
              hits.unmountDrop += 1;
              hits.staleMutationDropped += 1;
              if (rng.bool(0.5)) {
                if ("title" in req) req.resolve(taskOf(`sc-${req.id}`, req.title, req.slug));
                else if ("nextEnabled" in req) req.resolve({ ...req.task, title: `stale-toggle-${req.id}`, enabled: req.nextEnabled });
                else req.resolve();
              } else {
                req.reject(new Error(`unmounted-mut-err-${req.id}`));
              }
            }
            await flush();
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            epoch += 1;
            creatingInEpoch = false;
            rowBusyInEpoch = false;
            expectedLoadError = false;
            model.tasks = null;
            committedCreatesInEpoch = [];
            await renderCurrent();
          }
          continue;
        }

        if (roll < 16 && liveLoad) {
          const fail = rng.bool(model.tasks === null ? 0.35 : 0.3);
          if (fail) {
            expectedLoadError = true;
            liveLoad.reject(new Error(`load-err-${liveLoad.id}`));
          } else {
            const count = rng.int(2) + 1;
            const nextTasks = [
              ...Array.from({ length: count }, (_, idx) =>
                taskOf(
                  `t-${curSlug}-${liveLoad.id}-${idx}`,
                  `task-${curSlug}-${liveLoad.id}-${idx}`,
                  curSlug,
                  rng.bool(0.5),
                ),
              ),
              ...committedCreatesInEpoch,
            ];
            expectedLoadError = false;
            model.tasks = nextTasks;
            liveLoad.resolve([
              ...nextTasks,
              taskOf(`other-${liveLoad.id}`, `task-other-${liveLoad.id}`, curSlug === "alpha" ? "beta" : "alpha"),
            ]);
          }
          if (liveLoad.postCreateEpoch === epoch) {
            expectedOnMutated += 1;
            creatingInEpoch = false;
          }
          if (liveLoad.postDeleteEpoch === epoch) {
            expectedOnMutated += 1;
            expectedToasts += 1;
            rowBusyInEpoch = false;
          }
          if (liveLoad.postToggleSuccessEpoch === epoch) {
            expectedOnMutated += 1;
            rowBusyInEpoch = false;
          }
          if (liveLoad.postToggleFailEpoch === epoch) {
            rowBusyInEpoch = false;
          }
          await flush();
        } else if (roll < 28 && staleLoads.length > 0) {
          const req = rng.pick(staleLoads);
          const sameEpochStale = req.epoch === epoch && req.seq < loadSeq;
          if (sameEpochStale) hits.sameSpaceStaleLoadDropped += 1;
          if (rng.bool(0.55)) {
            hits.staleLoadResolveDropped += 1;
            // Include a task tagged with curSlug so only epoch/seq fencing (not slug filtering) can reject it.
            req.resolve([taskOf(`stale-l-${req.id}`, `stale-load-${req.id}`, curSlug)]);
          } else {
            hits.staleLoadRejectDropped += 1;
            req.reject(new Error(`stale-load-err-${req.id}`));
          }
          if (req.postCreateEpoch === epoch) {
            expectedOnMutated += 1;
            creatingInEpoch = false;
          }
          if (req.postDeleteEpoch === epoch) {
            expectedOnMutated += 1;
            expectedToasts += 1;
            rowBusyInEpoch = false;
          }
          if (req.postToggleSuccessEpoch === epoch) {
            expectedOnMutated += 1;
            rowBusyInEpoch = false;
          }
          if (req.postToggleFailEpoch === epoch) {
            rowBusyInEpoch = false;
          }
          await flush();
        } else if (roll < 36 && expectedLoadError) {
          const retryBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-entry-error"] button');
          if (retryBtn) {
            expectedLoadError = false;
            hits.sameSpaceRetry += 1;
            await act(async () => {
              retryBtn.click();
            });
            await flush();
          }
        } else if (roll < 46 && !creatingInEpoch) {
          await typeInto(host.querySelector<HTMLInputElement>('[data-testid="space-task-name"]')!, `New ${curSlug} ${step}`);
          await typeInto(host.querySelector<HTMLTextAreaElement>('[data-testid="space-task-prompt"]')!, `Prompt ${step}`);
          const createBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-task-create"]')!;
          const before = creates.length;
          const doBurst = rng.bool(0.6);
          creatingInEpoch = true;
          await act(async () => {
            createBtn.click();
            if (doBurst) createBtn.click();
          });
          expect(creates.length - before).toBe(1);
          if (doBurst) hits.createDupBurstBlocked += 1;
          await flush();
        } else if (roll < 55 && liveCreate) {
          if (rng.bool(0.6)) {
            hits.liveCreateSucceeded += 1;
            expectedToasts += 1;
            expectedLoadError = false;
            const createdTask = taskOf(`created-${liveCreate.id}`, liveCreate.title, liveCreate.slug);
            committedCreatesInEpoch.push(createdTask);
            if (model.tasks !== null) {
              model.tasks = model.tasks.some((item) => item.id === createdTask.id)
                ? model.tasks.map((item) => (item.id === createdTask.id ? createdTask : item))
                : [...model.tasks, createdTask];
            }
            nextLoadTag.postCreateEpoch = epoch;
            liveCreate.resolve(createdTask);
          } else {
            hits.liveCreateFailed += 1;
            expectedToasts += 1;
            creatingInEpoch = false;
            liveCreate.reject(new Error(`create-err-${liveCreate.id}`));
          }
          await flush();
        } else if (roll < 64 && !rowBusyInEpoch && model.tasks && model.tasks.length > 0) {
          const sw = host.querySelector<HTMLButtonElement>('[data-testid="space-task-row"] [role="switch"]');
          if (sw) {
            const target = model.tasks[0]!;
            const nextEnabled = !target.enabled;
            const before = toggles.length;
            const doBurst = rng.bool(0.6);
            if (openLoads.some((l) => l.epoch === epoch && l.postCreateEpoch === epoch)) {
              hits.toggleDuringPendingCreateRefresh += 1;
            }
            rowBusyInEpoch = true;
            loadSeq += 1;
            model.tasks = model.tasks.map((item) => (item.id === target.id ? { ...item, enabled: nextEnabled } : item));
            await act(async () => {
              sw.click();
              if (doBurst) sw.click();
            });
            expect(toggles.length - before).toBe(1);
            if (doBurst) hits.toggleDupBurstBlocked += 1;
            await flush();
          }
        } else if (roll < 72 && liveToggle) {
          if (rng.bool(0.6)) {
            hits.liveToggleSucceeded += 1;
            const saved = { ...liveToggle.task, enabled: liveToggle.nextEnabled };
            model.tasks = model.tasks?.map((item) => (item.id === saved.id ? saved : item)) ?? model.tasks;
            committedCreatesInEpoch = committedCreatesInEpoch.map((item) => (item.id === saved.id ? saved : item));
            expectedLoadError = false;
            nextLoadTag.postToggleSuccessEpoch = epoch;
            liveToggle.resolve(saved);
          } else {
            hits.liveToggleFailed += 1;
            expectedToasts += 1;
            expectedLoadError = false;
            nextLoadTag.postToggleFailEpoch = epoch;
            liveToggle.reject(new Error(`toggle-err-${liveToggle.id}`));
          }
          await flush();
        } else if (roll < 80 && !rowBusyInEpoch && model.tasks && model.tasks.length > 0) {
          const delBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-task-delete"]');
          if (delBtn) {
            await act(async () => {
              delBtn.click();
            });
            const confirmBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-task-delete-confirm"]');
            if (confirmBtn) {
              const before = deletes.length;
              const doBurst = rng.bool(0.6);
              rowBusyInEpoch = true;
              await act(async () => {
                confirmBtn.click();
                if (doBurst) confirmBtn.click();
              });
              expect(deletes.length - before).toBe(1);
              if (doBurst) hits.deleteDupBurstBlocked += 1;
              await flush();
            }
          }
        } else if (roll < 87 && liveDelete) {
          if (rng.bool(0.6)) {
            hits.liveDeleteSucceeded += 1;
            committedCreatesInEpoch = committedCreatesInEpoch.filter((item) => item.id !== liveDelete.taskId);
            expectedLoadError = false;
            nextLoadTag.postDeleteEpoch = epoch;
            liveDelete.resolve();
          } else {
            hits.liveDeleteFailed += 1;
            expectedToasts += 1;
            rowBusyInEpoch = false;
            liveDelete.reject(new Error(`delete-err-${liveDelete.id}`));
          }
          await flush();
        } else if (roll < 92 && allStaleMutations.length > 0) {
          const req = rng.pick(allStaleMutations);
          hits.staleMutationDropped += 1;
          if (rng.bool(0.55)) {
            if ("title" in req) req.resolve(taskOf(`sc-${req.id}`, req.title, req.slug));
            else if ("nextEnabled" in req) req.resolve({ ...req.task, title: `stale-toggle-${req.id}`, enabled: req.nextEnabled });
            else req.resolve();
          } else {
            req.reject(new Error(`stale-mut-err-${req.id}`));
          }
          await flush();
        } else if (roll < 97) {
          const nextSlug = rng.pick(spaces.filter((s) => s !== curSlug));
          curSlug = nextSlug;
          epoch += 1;
          loadSeq += 1;
          creatingInEpoch = false;
          rowBusyInEpoch = false;
          expectedLoadError = false;
          model.tasks = null;
          committedCreatesInEpoch = [];
          hits.scopeSwitch += 1;
          await renderCurrent();
        } else {
          mounted = false;
          epoch += 1;
          loadSeq += 1;
          creatingInEpoch = false;
          rowBusyInEpoch = false;
          committedCreatesInEpoch = [];
          act(() => root.unmount());
          host.remove();
        }
      }

      assertInvariants();
      if (mounted) {
        act(() => root.unmount());
        host.remove();
      }
      host = document.createElement("div");
      document.body.append(host);
      root = createRoot(host);
    }

    expect(hits.staleLoadResolveDropped).toBeGreaterThan(0);
    expect(hits.staleLoadRejectDropped).toBeGreaterThan(0);
    expect(hits.sameSpaceRetry).toBeGreaterThan(0);
    expect(hits.sameSpaceStaleLoadDropped).toBeGreaterThan(0);
    expect(hits.createDupBurstBlocked).toBeGreaterThan(0);
    expect(hits.toggleDupBurstBlocked).toBeGreaterThan(0);
    expect(hits.deleteDupBurstBlocked).toBeGreaterThan(0);
    expect(hits.liveCreateSucceeded).toBeGreaterThan(0);
    expect(hits.liveCreateFailed).toBeGreaterThan(0);
    expect(hits.liveToggleSucceeded).toBeGreaterThan(0);
    expect(hits.liveToggleFailed).toBeGreaterThan(0);
    expect(hits.toggleDuringPendingCreateRefresh).toBeGreaterThan(0);
    expect(hits.liveDeleteSucceeded).toBeGreaterThan(0);
    expect(hits.liveDeleteFailed).toBeGreaterThan(0);
    expect(hits.staleMutationDropped).toBeGreaterThan(0);
    expect(hits.scopeSwitch).toBeGreaterThan(0);
    expect(hits.unmountDrop).toBeGreaterThan(0);
  });
});
