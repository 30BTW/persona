// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { TaskPlan } from "../../lib/feed";
import { createPrng } from "../../test/mbt-engine";
import { TaskWorkspaceControls } from "./TaskWorkspaceControls";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Flight {
  id: number;
  url: string;
  method: string;
  conv: string;
  owner: string;
  aborted: boolean;
  settled: boolean;
  resolve: (r: Response) => void;
  reject: (e: unknown) => void;
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLDivElement;
let root: Root;
let flights: Flight[];
let nextId = 0;
let activeDispatchConv = "";

function installFetch(abortRejectsOdd = false) {
  flights = [];
  nextId = 0;
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const method = init?.method ?? "GET";
    const conv = activeDispatchConv;
    return new Promise<Response>((resolve, reject) => {
      const entry: Flight = {
        id: ++nextId,
        url,
        method,
        conv,
        owner: credentialOwner(),
        aborted: false,
        settled: false,
        resolve: (r) => { entry.settled = true; resolve(r); },
        reject: (e) => { entry.settled = true; reject(e); },
      };
      init?.signal?.addEventListener("abort", () => {
        entry.aborted = true;
        if (abortRejectsOdd && entry.id % 2 === 1 && !entry.settled) {
          entry.reject(new DOMException("aborted", "AbortError"));
        }
      }, { once: true });
      flights.push(entry);
    });
  }));
}

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

function makePlan(id: string, conversation: string, overrides?: Partial<TaskPlan["tasks"][0]>): TaskPlan {
  return {
    id,
    conversation,
    title: `Plan ${id}`,
    tasks: [
      {
        title: "Work",
        machine: "mac-1",
        cwd: "/repo",
        workspace: { new: { branch: "" } },
        workspace_resolved: { machine: "mac-1", path: `/resolved/${id}/default` },
        ...overrides,
      },
    ],
  } as unknown as TaskPlan;
}

beforeAll(() => initI18n("en"));
afterAll(() => initI18n("zh-Hans"));

beforeEach(() => {
  vi.useFakeTimers();
  setToken("twc-owner-a");
  installFetch(false);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setToken("");
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("TaskWorkspaceControls scoping and concurrency fencing", () => {
  it("isolates preview path and original fallback across plan switches and handles short server task arrays", async () => {
    const planA = makePlan("plan-a", "conv-a");
    const planB = makePlan("plan-b", "conv-b");

    await act(async () => {
      root.render(<TaskWorkspaceControls plan={planA} index={0} mode="new" onChange={() => {}} />);
    });
    await act(async () => { await vi.advanceTimersByTimeAsync(210); });
    expect(flights).toHaveLength(1);
    await act(async () => {
      flights[0]!.resolve(json({
        plan: { ...planA, tasks: [{ ...planA.tasks[0], workspace_resolved: { machine: "mac-1", path: "/preview/plan-a/wt" } }] },
      }));
    });
    await flush();
    expect(host.querySelector("[data-workspace-path]")?.textContent).toBe("/preview/plan-a/wt");

    // Switch to Plan B with identical [machine, cwd, workspace]: Plan A's preview path MUST NOT bleed into Plan B;
    // Plan B's own workspace_resolved.path must be shown while Plan B's preview is pending.
    await act(async () => {
      root.render(<TaskWorkspaceControls plan={planB} index={0} mode="new" onChange={() => {}} />);
    });
    expect(host.querySelector("[data-workspace-path]")?.textContent).toBe("/resolved/plan-b/default");

    // Server returning an empty tasks array must not throw a TypeError.
    await act(async () => { await vi.advanceTimersByTimeAsync(210); });
    expect(flights).toHaveLength(2);
    await act(async () => {
      flights[1]!.resolve(json({ plan: { ...planB, tasks: [] } }));
    });
    await flush();
    expect(host.querySelector("[data-workspace-path]")?.textContent).not.toContain("/preview/plan-a");
  });

  it("aborts and resets both /workspaces and /workspace-preview across credential owner switches", async () => {
    const planA = makePlan("plan-a", "conv-a", { workspace: { existing: "/repo" } });

    await act(async () => {
      root.render(<TaskWorkspaceControls plan={planA} index={0} mode="existing" onChange={() => {}} />);
    });
    // /workspaces starts immediately; preview starts after 200ms.
    expect(flights.filter((f) => f.url.endsWith("/workspaces"))).toHaveLength(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(210); });
    expect(flights.filter((f) => f.url.includes("/workspace-preview"))).toHaveLength(1);

    const wsA = flights.find((f) => f.url.endsWith("/workspaces"))!;
    const prevA = flights.find((f) => f.url.includes("/workspace-preview"))!;

    // Switch hubs while both requests are in flight.
    await act(async () => { setToken("twc-owner-b"); });
    expect(wsA.aborted).toBe(true);
    expect(prevA.aborted).toBe(true);

    // Late responses from Hub A must never populate Hub B's workspace dropdown or preview path.
    await act(async () => {
      wsA.resolve(json({
        workspaces: [{ id: "ws-hub-a", machine_id: "mac-1", title: "HubA-WS", branch: "main", cwd: "/hub-a", available: true }],
      }));
      prevA.resolve(json({
        plan: { ...planA, tasks: [{ ...planA.tasks[0], workspace_resolved: { machine: "mac-1", path: "/hub-a/leaked" } }] },
      }));
    });
    await flush();
    expect(host.textContent).not.toContain("HubA-WS");
    expect(host.textContent).not.toContain("/hub-a/leaked");

    // Hub B's requests should succeed and render cleanly.
    const wsB = flights.filter((f) => f.url.endsWith("/workspaces")).at(-1)!;
    expect(wsB.owner).toBe(credentialOwner());
    await act(async () => {
      wsB.resolve(json({
        workspaces: [{ id: "ws-hub-b", machine_id: "mac-1", title: "HubB-WS", branch: "dev", cwd: "/hub-b", available: true }],
      }));
    });
    await act(async () => { await vi.advanceTimersByTimeAsync(210); });
    const prevB = flights.filter((f) => f.url.includes("/workspace-preview")).at(-1)!;
    await act(async () => {
      prevB.resolve(json({
        plan: { ...planA, tasks: [{ ...planA.tasks[0], workspace_resolved: { machine: "mac-1", path: "/hub-b/ok" } }] },
      }));
    });
    await flush();
    expect(host.textContent).toContain("HubB-WS");
    expect(host.querySelector("[data-workspace-path]")?.textContent).toBe("/hub-b/ok");
  });

  it("seeded MBT: fences workspace list and debounced preview across plan/mode/owner switches and unmount", async () => {
    installFetch(true);
    const planIds = ["plan-1", "plan-2"] as const;
    const modes = ["new", "existing", "none"] as const;

    const stats = {
      planSwitches: 0,
      modeSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      wsCurrentResolved: 0,
      previewCurrentResolved: 0,
      previewRejected: 0,
      staleSettled: 0,
      abortedFlights: 0,
    };

    for (const seed of [31, 61, 97, 139]) {
      const rng = createPrng(seed);
      flights = [];
      nextId = 0;
      const ownerTag = new Map<string, string>();
      let ownerIdx = 0;
      let mounted = true;
      let planId: (typeof planIds)[number] = "plan-1";
      let mode: (typeof modes)[number] = "existing";

      const switchOwner = async () => {
        ownerIdx++;
        const tag = `o${seed}_${ownerIdx}`;
        await act(async () => setToken(`mbt-twc-${tag}`));
        ownerTag.set(credentialOwner(), tag);
      };

      const renderCtrl = async () => {
        activeDispatchConv = `conv-${planId}`;
        const workspace = mode === "existing" ? { existing: "/repo" } : mode === "new" ? { new: { branch: "" } } : "none" as const;
        const plan = makePlan(planId, `conv-${planId}`, {
          workspace,
          workspace_resolved: { machine: "mac-1", path: `/orig/${planId}` },
        });
        await act(async () => {
          root.render(mounted ? <TaskWorkspaceControls plan={plan} index={0} mode={mode} onChange={() => {}} /> : null);
        });
      };

      await switchOwner();
      await renderCtrl();

      for (let step = 0; step < 65; step++) {
        const curOwner = credentialOwner();
        const curTag = ownerTag.get(curOwner)!;
        const pending = flights.filter((f) => !f.settled);

        if (mounted) {
          const text = host.textContent ?? "";
          // Invariant 1: any rendered workspace option MUST match the active owner and conversation.
          const wsMatch = text.match(/WS\[([^|\]]+)\|([^\]]+)\]/);
          if (wsMatch) {
            expect(wsMatch[1]).toBe(curTag);
            expect(wsMatch[2]).toBe(`conv-${planId}`);
          }
          // Invariant 2: any rendered preview path or error MUST match the active owner and plan.
          const pathText = host.querySelector("[data-workspace-path]")?.textContent ?? "";
          const prevMatch = pathText.match(/PREV\[([^|\]]+)\|([^\]]+)\]/);
          if (prevMatch) {
            expect(prevMatch[1]).toBe(curTag);
            expect(prevMatch[2]).toBe(planId);
          }
        }

        const roll = rng.int(100);
        if (mounted && roll < 16) {
          planId = planId === "plan-1" ? "plan-2" : "plan-1";
          stats.planSwitches++;
          await renderCtrl();
        } else if (mounted && roll < 30) {
          mode = rng.pick(modes.filter((m) => m !== mode));
          stats.modeSwitches++;
          await renderCtrl();
        } else if (roll < 42) {
          await switchOwner();
          stats.ownerSwitches++;
        } else if (roll < 50) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await renderCtrl();
        } else if (roll < 68) {
          await act(async () => { await vi.advanceTimersByTimeAsync(210); });
        } else if (pending.length > 0) {
          const live = pending.filter((f) => !f.aborted && f.owner === curOwner);
          const flight = live.length > 0 && rng.bool(0.65) ? rng.pick(live) : rng.pick(pending);
          const fTag = ownerTag.get(flight.owner) ?? "unk";
          const isWs = flight.url.endsWith("/workspaces");
          const planMatch = flight.url.match(/\/task-plans\/([^/]+)\/workspace-preview/);
          const fPlan: string = planMatch ? decodeURIComponent(planMatch[1]!) : planId;
          const sameOwner = mounted && !flight.aborted && flight.owner === curOwner;

          if (isWs) {
            await act(async () => {
              flight.resolve(json({
                workspaces: [{ id: `w-${flight.id}`, machine_id: "mac-1", title: `WS[${fTag}|${flight.conv}]`, branch: "b", cwd: "/c", available: true }],
              }));
            });
            await flush();
            if (sameOwner && mode === "existing" && flight.conv === `conv-${planId}`) stats.wsCurrentResolved++;
            else stats.staleSettled++;
          } else if (rng.bool(0.65)) {
            await act(async () => {
              flight.resolve(json({
                plan: { id: fPlan, tasks: [{ workspace_resolved: { machine: "mac-1", path: `PREV[${fTag}|${fPlan}]` } }] },
              }));
            });
            await flush();
            if (sameOwner && fPlan === planId) stats.previewCurrentResolved++;
            else stats.staleSettled++;
          } else {
            await act(async () => {
              flight.resolve(json({ error: `PREV[${fTag}|${fPlan}]` }, 500));
            });
            await flush();
            if (sameOwner && fPlan === planId) stats.previewRejected++;
            else stats.staleSettled++;
          }
        }
      }

      stats.abortedFlights += flights.filter((f) => f.aborted).length;
      for (const f of flights.filter((x) => !x.settled)) {
        await act(async () => f.resolve(json({ workspaces: [], plan: { tasks: [] } })));
      }
      await flush();
    }

    expect(stats.planSwitches).toBeGreaterThan(5);
    expect(stats.modeSwitches).toBeGreaterThan(5);
    expect(stats.ownerSwitches).toBeGreaterThan(5);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.wsCurrentResolved).toBeGreaterThan(3);
    expect(stats.previewCurrentResolved).toBeGreaterThan(3);
    expect(stats.previewRejected).toBeGreaterThan(1);
    expect(stats.staleSettled).toBeGreaterThan(2);
    expect(stats.abortedFlights).toBeGreaterThan(3);
  });
});
