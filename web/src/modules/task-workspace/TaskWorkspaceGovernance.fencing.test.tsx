// @vitest-environment jsdom
import { act, useLayoutEffect, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setToken } from "../../lib/api";
import { reset } from "../../lib/store";
import { createPrng } from "../../test/mbt-engine";
import { clearWorkspaceCache } from "./api";
import { WorkspaceDecisionsPanel, WorkspaceMaintenancePanel } from "./TaskWorkspaceGovernance";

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

function setSelectValue(el: HTMLSelectElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

function setInputValue(el: HTMLInputElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

describe("TaskWorkspaceGovernance scope fencing", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    localStorage.clear();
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
    clearWorkspaceCache();
    setToken("");
    vi.unstubAllGlobals();
  });

  it("never paints stale decision receipts across scope switches, guards pre-flight credentials, and suppresses post-unmount onMutated", async () => {
    const paintLeaks: string[] = [];
    let batchCalls = 0;
    let pendingBatch: Deferred<Response> | null = null;

    function PaintProbe({ scope, children }: { scope: string; children: ReactNode }) {
      useLayoutEffect(() => {
        if (scope !== "owner-a|mgr-a") {
          const item = host.querySelector('[data-testid="tw-decision-receipt-item"]');
          if (item?.getAttribute("data-task-id") === "todo_secret_a") {
            paintLeaks.push(`decision receipt todo_secret_a painted under ${scope}`);
          }
        }
      });
      return <>{children}</>;
    }

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/decisions/groups") {
          return Promise.resolve(
            okJson({
              total_pending: 1,
              groups: [
                {
                  key: "g1",
                  cause_kind: "singleton",
                  label: "Group A",
                  count: 1,
                  items: [
                    {
                      task_id: "todo_secret_a",
                      ask_id: "ask-1",
                      asked_at: "2026-12-01T10:00:00Z",
                      ask: {
                        question: "Approve A?",
                        risk: "safe",
                        recommend: "Approve",
                        options: [{ id: "yes", label: "Approve" }],
                      },
                    },
                  ],
                },
              ],
            }),
          );
        }
        if (url.pathname === "/api/v1/modules/task-workspace/decisions/batch" && init?.method === "POST") {
          batchCalls += 1;
          if (pendingBatch) return pendingBatch.promise;
          return Promise.resolve(
            okJson({
              succeeded: 1,
              failed: 0,
              results: [{ task_id: "todo_secret_a", ok: true }],
            }),
          );
        }
        return Promise.resolve(okJson({}));
      }),
    );

    const ownerA = credentialOwner();
    const onMutated = vi.fn();

    act(() =>
      root.render(
        <PaintProbe scope="owner-a|mgr-a">
          <WorkspaceDecisionsPanel
            manager="mgr-a"
            owner={ownerA}
            canWrite
            refreshTick={0}
            resolveTitle={(id) => id}
            onSelectTask={vi.fn()}
            onMutated={onMutated}
          />
        </PaintProbe>,
      ),
    );
    await flush();

    // Submit a quick decision on mgr-a to populate `receipt`.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-decision-quick-todo_secret_a-Approve"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-decision-receipt-item"]')?.getAttribute("data-task-id")).toBe("todo_secret_a");

    // 1) Switch to mgr-b: stale receipt from mgr-a MUST NOT paint on the first frame under mgr-b.
    act(() =>
      root.render(
        <PaintProbe scope="owner-a|mgr-b">
          <WorkspaceDecisionsPanel
            manager="mgr-b"
            owner={ownerA}
            canWrite
            refreshTick={0}
            resolveTitle={(id) => id}
            onSelectTask={vi.fn()}
            onMutated={onMutated}
          />
        </PaintProbe>,
      ),
    );
    expect(paintLeaks).toEqual([]);
    await flush();

    // 2) Pre-flight credential check: switch token without updating prop yet -> click MUST NOT fire POST.
    const beforeCalls = batchCalls;
    setToken("owner-b");
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-decision-quick-todo_secret_a-Approve"]')!.click());
    await flush();
    expect(batchCalls).toBe(beforeCalls);

    // 3) Unmount while submit is in flight -> onMutated MUST NOT fire after unmount.
    const ownerB = credentialOwner();
    onMutated.mockClear();
    act(() =>
      root.render(
        <WorkspaceDecisionsPanel
          manager="mgr-b"
          owner={ownerB}
          canWrite
          refreshTick={0}
          resolveTitle={(id) => id}
          onSelectTask={vi.fn()}
          onMutated={onMutated}
        />,
      ),
    );
    await flush();

    pendingBatch = deferred<Response>();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-decision-quick-todo_secret_a-Approve"]')!.click());
    act(() => root.unmount());
    pendingBatch.resolve(
      okJson({
        succeeded: 1,
        failed: 0,
        results: [{ task_id: "todo_secret_a", ok: true }],
      }),
    );
    await flush();
    expect(onMutated).not.toHaveBeenCalled();

    root = createRoot(host);
  });

  it("never paints stale maintenance receipts/previews across scope switches, resets search/options, and guards pre-flight & unmount", async () => {
    const paintLeaks: string[] = [];
    let reorgCalls = 0;
    let retitleCalls = 0;
    let pendingReorg: Deferred<Response> | null = null;

    function PaintProbe({ scope, children }: { scope: string; children: ReactNode }) {
      useLayoutEffect(() => {
        if (scope !== "owner-a|mgr-a") {
          if (host.querySelector('[data-testid="tw-reorganize-receipt"]')?.textContent?.includes("Secret A")) {
            paintLeaks.push(`reorg receipt painted under ${scope}`);
          }
          if (host.querySelector('[data-testid="tw-retitle-preview-list"]')?.textContent?.includes("Old Secret A")) {
            paintLeaks.push(`retitle preview painted under ${scope}`);
          }
        }
      });
      return <>{children}</>;
    }

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/reorganize" && init?.method === "POST") {
          reorgCalls += 1;
          if (pendingReorg) return pendingReorg.promise;
          return Promise.resolve(okJson({ updated: [{ id: "todo_a", title: "Secret A" }] }));
        }
        if (url.pathname === "/api/v1/modules/task-workspace/retitle" && init?.method === "POST") {
          retitleCalls += 1;
          return Promise.resolve(okJson({ todos: [{ id: "todo_a", old_title: "Old Secret A", new_title: "New Secret A" }] }));
        }
        return Promise.resolve(okJson({}));
      }),
    );

    const ownerA = credentialOwner();
    const onMutated = vi.fn();
    const tasksA = [{ id: "todo_a", title: "Secret A" }];
    const tasksB = [{ id: "todo_b", title: "Task B" }];

    act(() =>
      root.render(
        <PaintProbe scope="owner-a|mgr-a">
          <WorkspaceMaintenancePanel
            manager="mgr-a"
            owner={ownerA}
            canWrite
            taskOptions={tasksA}
            directionOptions={[]}
            onSelectTask={vi.fn()}
            onMutated={onMutated}
          />
        </PaintProbe>,
      ),
    );

    // Populate search, checkboxes, and reorgResult on mgr-a.
    const searchInput = host.querySelector<HTMLInputElement>('input[type="search"], input[placeholder]')!;
    act(() => setInputValue(searchInput, "Secret"));
    act(() => host.querySelector<HTMLInputElement>('[data-testid="tw-reorg-include-children"]')!.click());
    act(() => host.querySelector<HTMLInputElement>('[data-testid="tw-reorg-transfer-supervision"]')!.click());
    act(() => host.querySelector<HTMLInputElement>('[data-testid="tw-reorg-check-todo_a"]')!.click());
    act(() => setSelectValue(host.querySelector<HTMLSelectElement>('[data-testid="tw-reorg-parent-mode"]')!, "clear"));
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-reorg-apply"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-reorganize-receipt"]')?.textContent).toContain("Secret A");

    // Switch to mgr-b: stale receipt must NOT paint; search & flags must reset.
    act(() =>
      root.render(
        <PaintProbe scope="owner-a|mgr-b">
          <WorkspaceMaintenancePanel
            manager="mgr-b"
            owner={ownerA}
            canWrite
            taskOptions={tasksB}
            directionOptions={[]}
            onSelectTask={vi.fn()}
            onMutated={onMutated}
          />
        </PaintProbe>,
      ),
    );
    expect(paintLeaks).toEqual([]);
    expect(host.querySelector<HTMLInputElement>('[data-testid="tw-reorg-include-children"]')?.checked).toBe(false);
    expect(host.querySelector<HTMLInputElement>('[data-testid="tw-reorg-transfer-supervision"]')?.checked).toBe(false);
    expect(host.querySelector('[data-testid="tw-reorg-check-todo_b"]')).not.toBeNull();

    // Switch back to mgr-a, load retitle preview, then switch owner to owner-b -> preview must NOT paint.
    act(() =>
      root.render(
        <PaintProbe scope="owner-a|mgr-a">
          <WorkspaceMaintenancePanel
            manager="mgr-a"
            owner={ownerA}
            canWrite
            taskOptions={tasksA}
            directionOptions={[]}
            onSelectTask={vi.fn()}
            onMutated={onMutated}
          />
        </PaintProbe>,
      ),
    );
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-maint-tab-retitle"]')!.click());
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-retitle-preview-btn"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-retitle-preview-list"]')?.textContent).toContain("Old Secret A");

    // Pre-flight credential mismatch: token changed before prop updated -> clicking preview must NOT fire POST.
    const beforeRetitleCalls = retitleCalls;
    setToken("owner-b");
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-retitle-preview-btn"]')!.click());
    await flush();
    expect(retitleCalls).toBe(beforeRetitleCalls);

    const ownerB = credentialOwner();
    act(() =>
      root.render(
        <PaintProbe scope="owner-b|mgr-a">
          <WorkspaceMaintenancePanel
            manager="mgr-a"
            owner={ownerB}
            canWrite
            taskOptions={tasksB}
            directionOptions={[]}
            onSelectTask={vi.fn()}
            onMutated={onMutated}
          />
        </PaintProbe>,
      ),
    );
    expect(paintLeaks).toEqual([]);

    // Unmount while reorganize is in flight -> onMutated must NOT fire after unmount.
    onMutated.mockClear();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-maint-tab-reorganize"]')!.click());
    act(() => host.querySelector<HTMLInputElement>('[data-testid="tw-reorg-check-todo_b"]')!.click());
    act(() => setSelectValue(host.querySelector<HTMLSelectElement>('[data-testid="tw-reorg-parent-mode"]')!, "clear"));
    pendingReorg = deferred<Response>();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-reorg-apply"]')!.click());
    expect(reorgCalls).toBe(2);
    act(() => root.unmount());
    pendingReorg.resolve(okJson({ updated: [{ id: "todo_b", title: "Task B" }] }));
    await flush();
    expect(onMutated).not.toHaveBeenCalled();

    root = createRoot(host);
  });

  it("bounded seeded MBT: preserves zero cross-scope receipt/preview paint leaks across interleaved switches and async completions", async () => {
    const stats = {
      scopeSwitches: 0,
      staleCompletionsIgnored: 0,
      validReceipts: 0,
      preFlightBlocked: 0,
    };

    const owners = ["mbt-a", "mbt-b"] as const;
    const managers = ["mgr-1", "mgr-2"] as const;

    for (const seed of [19, 53, 89]) {
      const prng = createPrng(seed);
      let ownerIdx = 0;
      let mgrIdx = 0;
      setToken(owners[ownerIdx]!);

      interface PendingOp {
        kind: "groups" | "batch";
        scopeTag: string;
        gate: Deferred<Response>;
      }
      const pending: PendingOp[] = [];
      const paintErrors: string[] = [];
      const activeTag = () => `${owners[ownerIdx]}|${managers[mgrIdx]}`;

      function MbtPaintGuard({ children }: { children: ReactNode }) {
        useLayoutEffect(() => {
          const cur = activeTag();
          const receiptItems = [...host.querySelectorAll('[data-testid="tw-decision-receipt-item"]')];
          for (const el of receiptItems) {
            const tid = el.getAttribute("data-task-id");
            if (tid !== `task:${cur}`) {
              paintErrors.push(`receipt ${tid} painted under ${cur}`);
            }
          }
        });
        return <>{children}</>;
      }

      vi.stubGlobal(
        "fetch",
        vi.fn((input: string, init?: RequestInit) => {
          const url = new URL(input, "http://hub.example.com");
          const gate = deferred<Response>();
          if (url.pathname === "/api/v1/modules/task-workspace/decisions/groups") {
            pending.push({ kind: "groups", scopeTag: activeTag(), gate });
            return gate.promise;
          }
          if (url.pathname === "/api/v1/modules/task-workspace/decisions/batch" && init?.method === "POST") {
            pending.push({ kind: "batch", scopeTag: activeTag(), gate });
            return gate.promise;
          }
          return Promise.resolve(okJson({}));
        }),
      );

      const renderCurrent = () => {
        const curOwner = credentialOwner();
        const curMgr = managers[mgrIdx]!;
        act(() =>
          root.render(
            <MbtPaintGuard>
              <WorkspaceDecisionsPanel
                manager={curMgr}
                owner={curOwner}
                canWrite
                refreshTick={0}
                resolveTitle={(id) => id}
                onSelectTask={vi.fn()}
                onMutated={vi.fn()}
              />
            </MbtPaintGuard>,
          ),
        );
      };

      renderCurrent();

      for (let step = 0; step < 55; step += 1) {
        const roll = prng.int(100);
        if (pending.length > 0 && roll < 52) {
          const idx = prng.int(pending.length);
          const op = pending.splice(idx, 1)[0]!;
          const stale = op.scopeTag !== activeTag();
          if (op.kind === "groups") {
            op.gate.resolve(
              okJson({
                total_pending: 1,
                groups: [
                  {
                    key: `g:${op.scopeTag}`,
                    cause_kind: "singleton",
                    label: `G ${op.scopeTag}`,
                    count: 1,
                    items: [
                      {
                        task_id: `task:${op.scopeTag}`,
                        ask_id: `ask:${op.scopeTag}`,
                        asked_at: "2026-12-01T10:00:00Z",
                        ask: {
                          question: "Go?",
                          risk: "safe",
                          recommend: "Go",
                          options: [{ id: "ok", label: "Go" }],
                        },
                      },
                    ],
                  },
                ],
              }),
            );
          } else {
            op.gate.resolve(
              okJson({
                succeeded: 1,
                failed: 0,
                results: [{ task_id: `task:${op.scopeTag}`, ok: true }],
              }),
            );
          }
          await flush();
          if (stale) {
            stats.staleCompletionsIgnored += 1;
          } else if (op.kind === "batch") {
            if (host.querySelector(`[data-testid="tw-decision-receipt-item"][data-task-id="task:${activeTag()}"]`)) {
              stats.validReceipts += 1;
            }
          }
        } else if (roll < 74) {
          const btn = host.querySelector<HTMLButtonElement>(`[data-testid="tw-decision-quick-task:${activeTag()}-Go"]`);
          if (btn && !btn.disabled) {
            if (prng.int(5) === 0) {
              // Simulate token change racing ahead of React prop propagation: click must be blocked pre-flight.
              const prevLen = pending.length;
              ownerIdx = (ownerIdx + 1) % owners.length;
              setToken(owners[ownerIdx]!);
              act(() => btn.click());
              expect(pending.length).toBe(prevLen);
              stats.preFlightBlocked += 1;
              renderCurrent();
              stats.scopeSwitches += 1;
            } else {
              act(() => btn.click());
            }
          }
        } else {
          if (prng.int(2) === 0) {
            mgrIdx = (mgrIdx + 1) % managers.length;
          } else {
            ownerIdx = (ownerIdx + 1) % owners.length;
            setToken(owners[ownerIdx]!);
          }
          stats.scopeSwitches += 1;
          renderCurrent();
        }
        expect(paintErrors).toEqual([]);
      }
    }

    // Anti-vacuity assertions
    expect(stats.scopeSwitches).toBeGreaterThan(5);
    expect(stats.staleCompletionsIgnored).toBeGreaterThan(3);
    expect(stats.validReceipts).toBeGreaterThan(2);
    expect(stats.preFlightBlocked).toBeGreaterThan(0);
  });
});
