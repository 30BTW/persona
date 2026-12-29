// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { MachineHandoffRequest } from "../../lib/machine-handoff-wire";
import type { Machine, Session } from "../../lib/types";
import { createPrng } from "../../test/mbt-engine";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({
    matches: false,
    media,
    addEventListener() {},
    removeEventListener() {},
  })) as typeof window.matchMedia;
});

const mocks = vi.hoisted(() => ({
  queueMachineHandoff: vi.fn(),
  navigate: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../lib/machine-handoff", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/machine-handoff")>();
  return { ...real, queueMachineHandoff: (...args: unknown[]) => mocks.queueMachineHandoff(...args) };
});
vi.mock("../../lib/machine-diagnosis", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/machine-diagnosis")>();
  return { ...real, onToolsChange: () => () => {}, requestTools: () => {}, toolsOf: () => undefined };
});
vi.mock("../../lib/router", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/router")>();
  return { ...real, navigate: (...args: unknown[]) => mocks.navigate(...args) };
});
vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    getState: () => ({
      ...real.getState(),
      assistant: { manager: "assistant", machine_id: "hub-box", main_machine_id: "hub-box" },
    }),
  };
});
vi.mock("../../ui/atoms", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../ui/atoms")>();
  return { ...real, toast: (...args: unknown[]) => mocks.toast(...args) };
});

import { HandoffStep } from "./AlertHandoff";

function makeMachine(id: string): Machine {
  return { id, name: id, online: true, manager: "assistant" } as Machine;
}

function makeSession(id: string, machineId: string): Session {
  return {
    session_id: id,
    machine_id: machineId,
    title: id,
    status: "idle",
    todo: { id: `todo-${id}`, title: `Task ${id}` },
  } as unknown as Session;
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const nextBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="handoff-next"]');
const confirmBtn = () => document.querySelector<HTMLButtonElement>('[data-testid="handoff-confirm"]');

beforeEach(async () => {
  await initI18n("en");
  mocks.queueMachineHandoff.mockReset();
  mocks.navigate.mockReset();
  mocks.toast.mockReset();
  await act(async () => setToken("ah-init"));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  await initI18n("zh-Hans");
});

describe("AlertHandoff HandoffStep fencing", () => {
  it("blocks same-tick double confirm, resets across source/owner switches, fences toast navigation, and refreshes request_id after success", async () => {
    interface PendingHandoff {
      id: number;
      request: MachineHandoffRequest;
      owner: string;
      settled: boolean;
      resolve: (r: { conversation: string }) => void;
      reject: (e: Error) => void;
    }
    const calls: PendingHandoff[] = [];
    mocks.queueMachineHandoff.mockImplementation((request: MachineHandoffRequest) =>
      new Promise<{ conversation: string }>((resolve, reject) => {
        const entry: PendingHandoff = {
          id: calls.length + 1,
          request,
          owner: credentialOwner(),
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        calls.push(entry);
      }),
    );

    const srcA = makeMachine("src-a");
    const srcB = makeMachine("src-b");
    const dst = makeMachine("dst-1");
    const onDone = vi.fn();

    await act(async () => setToken("ah-owner-a"));
    await act(async () =>
      root.render(
        <HandoffStep
          source={srcA}
          agents={[makeSession("s-a1", "src-a")]}
          machines={[dst]}
          metrics={null}
          launcherIssues={() => 0}
          onBack={() => {}}
          onDone={onDone}
        />,
      ),
    );
    await flush();

    // Open confirm dialog and double-click Confirm in the same tick -> only ONE queueMachineHandoff call.
    await act(async () => nextBtn()!.click());
    await flush();
    await act(async () => {
      confirmBtn()!.click();
      confirmBtn()!.click();
    });
    expect(calls).toHaveLength(1);

    // Switch source machine in place while handoff is in flight -> dialog resets, old handoff settling must NOT
    // call onDone or toast on src-b.
    await act(async () =>
      root.render(
        <HandoffStep
          source={srcB}
          agents={[makeSession("s-b1", "src-b")]}
          machines={[dst]}
          metrics={null}
          launcherIssues={() => 0}
          onBack={() => {}}
          onDone={onDone}
        />,
      ),
    );
    await flush();
    expect(confirmBtn()).toBeNull();

    await act(async () => calls[0].resolve({ conversation: "conv-a" }));
    await flush();
    expect(onDone).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();

    // Start handoff on src-b, then switch credential owner -> resolving must NOT toast or call onDone.
    await act(async () => nextBtn()!.click());
    await flush();
    await act(async () => confirmBtn()!.click());
    expect(calls).toHaveLength(2);
    await act(async () => setToken("ah-owner-b"));
    await flush();
    expect(confirmBtn()).toBeNull();
    await act(async () => calls[1].resolve({ conversation: "conv-b" }));
    await flush();
    expect(onDone).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();

    // Complete a normal handoff on owner-b -> toast action must check credentialOwner before navigating,
    // and a subsequent handoff on the same selection gets a fresh request_id.
    await act(async () => nextBtn()!.click());
    await flush();
    await act(async () => confirmBtn()!.click());
    expect(calls).toHaveLength(3);
    const firstReqId = calls[2].request.request_id;
    await act(async () => calls[2].resolve({ conversation: "conv-c" }));
    await flush();
    expect(onDone).toHaveBeenCalledTimes(1);
    expect(mocks.toast).toHaveBeenCalledTimes(1);

    // Start another handoff on the same selection -> must use a fresh request_id (previous succeeded).
    await act(async () => nextBtn()!.click());
    await flush();
    await act(async () => confirmBtn()!.click());
    expect(calls).toHaveLength(4);
    expect(calls[3].request.request_id).not.toBe(firstReqId);

    // Switching owner invalidates the earlier toast's "View progress" navigation action.
    const toastAction = mocks.toast.mock.calls[0][2] as { run: () => void };
    await act(async () => setToken("ah-owner-c"));
    toastAction.run();
    expect(mocks.navigate).not.toHaveBeenCalled();

    // Rejecting call 3 after owner switch must not toast.
    await act(async () => calls[3].reject(new Error("late-owner-b-fail")));
    await flush();
    expect(mocks.toast).toHaveBeenCalledTimes(1);
  });

  it("maintains handoff fencing invariants across seeded random interleavings (MBT)", async () => {
    interface InFlight {
      id: number;
      sourceId: string;
      owner: string;
      settled: boolean;
      resolve: (r: { conversation: string }) => void;
      reject: (e: Error) => void;
    }
    const flights: InFlight[] = [];
    const doneLog: { owner: string; sourceId: string }[] = [];

    mocks.queueMachineHandoff.mockImplementation((req: MachineHandoffRequest) =>
      new Promise<{ conversation: string }>((resolve, reject) => {
        const entry: InFlight = {
          id: flights.length + 1,
          sourceId: String(req.source_machine_id),
          owner: credentialOwner(),
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        flights.push(entry);
      }),
    );

    const dst = makeMachine("dst-1");
    const stats = {
      submits: 0,
      doubleSubmitsBlocked: 0,
      sourceSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      resolves: 0,
      rejects: 0,
      crossScopeSuppressed: 0,
    };

    for (const seed of [17, 39, 63, 91]) {
      const rng = createPrng(seed);
      flights.length = 0;
      doneLog.length = 0;
      mocks.toast.mockClear();

      let ownerIdx = 0;
      let curSource = "src-a";
      let mounted = true;
      let scopeEpoch = 0;
      const flightEpoch = new Map<number, number>();

      const switchOwner = async () => {
        ownerIdx++;
        await act(async () => setToken(`mbt-ah-${seed}-${ownerIdx}`));
      };
      await switchOwner();

      const renderCur = async () => {
        if (!mounted) {
          await act(async () => root.render(null));
          return;
        }
        const boundSrc = curSource;
        await act(async () =>
          root.render(
            <HandoffStep
              source={makeMachine(boundSrc)}
              agents={[makeSession(`sess-${boundSrc}`, boundSrc)]}
              machines={[dst]}
              metrics={null}
              launcherIssues={() => 0}
              onBack={() => {}}
              onDone={() => doneLog.push({ owner: credentialOwner(), sourceId: boundSrc })}
            />,
          ),
        );
      };
      await renderCur();
      await flush();

      for (let step = 0; step < 55; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (mounted && roll < 30) {
          if (!confirmBtn()) {
            const nxt = nextBtn();
            if (nxt && !nxt.disabled) {
              await act(async () => nxt.click());
              await flush();
            }
          }
          const cfm = confirmBtn();
          if (cfm && !cfm.disabled) {
            const before = flights.length;
            const dbl = rng.bool(0.5);
            await act(async () => {
              cfm.click();
              if (dbl) cfm.click();
            });
            expect(flights.length - before).toBe(1);
            flightEpoch.set(flights[flights.length - 1].id, scopeEpoch);
            stats.submits++;
            if (dbl) stats.doubleSubmitsBlocked++;
          }
        } else if (mounted && roll < 46) {
          curSource = curSource === "src-a" ? "src-b" : "src-a";
          scopeEpoch++;
          stats.sourceSwitches++;
          await renderCur();
          await flush();
          expect(confirmBtn()).toBeNull();
        } else if (roll < 60) {
          await switchOwner();
          scopeEpoch++;
          stats.ownerSwitches++;
          await renderCur();
          await flush();
          if (mounted) expect(confirmBtn()).toBeNull();
        } else if (roll < 70) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await renderCur();
          await flush();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const curOwner = credentialOwner();
          const donesBefore = doneLog.length;
          const toastsBefore = mocks.toast.mock.calls.length;
          const sameOwner = flight.owner === curOwner;
          const sameEpoch = flightEpoch.get(flight.id) === scopeEpoch;

          if (rng.bool(0.65)) {
            stats.resolves++;
            await act(async () => flight.resolve({ conversation: `conv-${flight.id}` }));
            await flush();
            if (!sameOwner || !sameEpoch) {
              expect(doneLog.length).toBe(donesBefore);
              expect(mocks.toast.mock.calls.length).toBe(toastsBefore);
              stats.crossScopeSuppressed++;
            } else if (!mounted) {
              expect(doneLog.length).toBe(donesBefore);
            } else {
              expect(doneLog.length).toBe(donesBefore + 1);
            }
          } else {
            stats.rejects++;
            await act(async () => flight.reject(new Error(`err-${flight.id}`)));
            await flush();
            if (!mounted || !sameOwner || !sameEpoch) {
              expect(mocks.toast.mock.calls.length).toBe(toastsBefore);
              if (!sameOwner || !sameEpoch) stats.crossScopeSuppressed++;
            }
          }
        }
      }

      for (const flight of flights.filter((f) => !f.settled)) {
        await act(async () => flight.resolve({ conversation: `drain-${flight.id}` }));
        await flush();
      }
    }

    // Anti-vacuity assertions.
    expect(stats.submits).toBeGreaterThan(8);
    expect(stats.doubleSubmitsBlocked).toBeGreaterThan(2);
    expect(stats.sourceSwitches).toBeGreaterThan(4);
    expect(stats.ownerSwitches).toBeGreaterThan(4);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.resolves).toBeGreaterThan(4);
    expect(stats.rejects).toBeGreaterThan(1);
    expect(stats.crossScopeSuppressed).toBeGreaterThan(0);
  });
});
