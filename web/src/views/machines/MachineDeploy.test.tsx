// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { Machine } from "../../lib/types";
import { createPrng } from "../../test/mbt-engine";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const mocks = vi.hoisted(() => ({
  api: vi.fn(),
  refresh: vi.fn(),
  toast: vi.fn(),
  machines: [] as Machine[],
}));

vi.mock("../../lib/api", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/api")>();
  return { ...real, api: (...args: unknown[]) => mocks.api(...args) };
});
vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    getState: () => ({ ...real.getState(), machines: mocks.machines }),
    refresh: (...args: unknown[]) => mocks.refresh(...args),
  };
});
vi.mock("../../ui/atoms", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../ui/atoms")>();
  return { ...real, toast: (...args: unknown[]) => mocks.toast(...args) };
});

import { MachineDeploy, useDeploy } from "./MachineDeploy";

function makeMachine(id: string): Machine {
  return {
    id,
    name: id,
    kind: "ssh",
    online: true,
    can_deploy: true,
    node_mismatch: true,
  } as Machine;
}

function DeployHarness({ machine }: { machine: Machine }) {
  const { pending, deploy, error } = useDeploy(machine);
  return (
    <div data-testid="deploy-harness" data-machine={machine.id}>
      <button type="button" data-testid="deploy-btn" disabled={pending} onClick={() => void deploy()}>
        deploy
      </button>
      <span data-testid="deploy-pending">{String(pending)}</span>
      <span data-testid="deploy-error">{error}</span>
    </div>
  );
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const btn = () => host.querySelector<HTMLButtonElement>('[data-testid="deploy-btn"]');
const pendingText = () => host.querySelector('[data-testid="deploy-pending"]')?.textContent ?? "";
const errorTextNode = () => host.querySelector('[data-testid="deploy-error"]')?.textContent ?? "";

beforeEach(async () => {
  await initI18n("en");
  mocks.api.mockReset();
  mocks.refresh.mockReset().mockResolvedValue(undefined);
  mocks.toast.mockReset();
  mocks.machines = [makeMachine("box-a"), makeMachine("box-b")];
  await act(async () => setToken("deploy-init"));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  await initI18n("zh-Hans");
});

describe("MachineDeploy fencing", () => {
  it("isolates deploy admission per credential owner, resets machine errors across switches, and reconciles same-owner unmount", async () => {
    interface PendingDeploy {
      id: number;
      machineId: string;
      owner: string;
      settled: boolean;
      resolve: () => void;
      reject: (e: Error) => void;
    }
    const calls: PendingDeploy[] = [];
    mocks.api.mockImplementation((path: string) =>
      new Promise<void>((resolve, reject) => {
        const match = /^\/machines\/([^/]+)\/deploy$/.exec(path);
        const entry: PendingDeploy = {
          id: calls.length + 1,
          machineId: match ? decodeURIComponent(match[1]) : "",
          owner: credentialOwner(),
          settled: false,
          resolve: () => { entry.settled = true; resolve(); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        calls.push(entry);
      }),
    );

    await act(async () => setToken("deploy-owner-a"));
    await act(async () => root.render(<DeployHarness machine={makeMachine("box-a")} />));
    await flush();

    // 1. Same-tick double click dispatches only one POST.
    await act(async () => {
      btn()!.click();
      btn()!.click();
    });
    expect(calls).toHaveLength(1);
    expect(pendingText()).toBe("true");

    // 2. Switching credential owner with the SAME machine id ("box-a") must NOT be blocked by Hub A's in-flight request!
    await act(async () => setToken("deploy-owner-b"));
    await flush();
    expect(pendingText()).toBe("false");

    await act(async () => btn()!.click());
    expect(calls).toHaveLength(2);
    expect(calls[1].machineId).toBe("box-a");
    expect(pendingText()).toBe("true");

    // Hub A's older deploy resolving must NOT clear Hub B's pending flag or call refresh() on Hub B.
    await act(async () => calls[0].resolve());
    await flush();
    expect(pendingText()).toBe("true");
    expect(mocks.refresh).not.toHaveBeenCalled();

    // Hub B's deploy fails -> error shown for Hub B's box-a.
    await act(async () => calls[1].reject(new Error("hub-b-refused")));
    await flush();
    expect(pendingText()).toBe("false");
    expect(errorTextNode()).toBe("hub-b-refused");
    expect(mocks.toast).toHaveBeenCalledWith(t("machines-machinedeploy.failed", { error: "hub-b-refused" }), "error");

    // 3. Switching to box-b resets error immediately, and an older machine's failure does not leak into box-b.
    await act(async () => root.render(<DeployHarness machine={makeMachine("box-b")} />));
    await flush();
    expect(errorTextNode()).toBe("");
    expect(pendingText()).toBe("false");

    await act(async () => btn()!.click());
    expect(calls).toHaveLength(3);
    await act(async () => root.render(<DeployHarness machine={makeMachine("box-a")} />));
    await flush();
    expect(pendingText()).toBe("false");

    const toastBefore = mocks.toast.mock.calls.length;
    await act(async () => calls[2].reject(new Error("box-b-late-fail")));
    await flush();
    expect(errorTextNode()).toBe("");
    expect(mocks.toast.mock.calls.length).toBe(toastBefore);

    // 4. Local unmount within the same credential owner still reconciles store via refresh() on success,
    // while suppressing error toast if rejected after unmount.
    await act(async () => btn()!.click());
    expect(calls).toHaveLength(4);
    await act(async () => root.render(null));
    await act(async () => calls[3].resolve());
    await flush();
    expect(mocks.refresh).toHaveBeenCalledTimes(1);

    await act(async () => root.render(<MachineDeploy machine={makeMachine("box-a")} />));
    await flush();
    const deployBtn = host.querySelector<HTMLButtonElement>("button")!;
    await act(async () => deployBtn.click());
    expect(calls).toHaveLength(5);
    await act(async () => root.render(null));
    const toastBeforeUnmountFail = mocks.toast.mock.calls.length;
    await act(async () => calls[4].reject(new Error("after-unmount")));
    await flush();
    expect(mocks.toast.mock.calls.length).toBe(toastBeforeUnmountFail);
  });

  it("maintains per-(owner, machine) admission and error isolation across seeded random interleavings (MBT)", async () => {
    interface InFlight {
      id: number;
      machineId: string;
      owner: string;
      settled: boolean;
      resolve: () => void;
      reject: (e: Error) => void;
    }
    const flights: InFlight[] = [];
    const refreshLog: { ownerAtRefresh: string }[] = [];

    mocks.api.mockImplementation((path: string) =>
      new Promise<void>((resolve, reject) => {
        const match = /^\/machines\/([^/]+)\/deploy$/.exec(path);
        const entry: InFlight = {
          id: flights.length + 1,
          machineId: match ? decodeURIComponent(match[1]) : "",
          owner: credentialOwner(),
          settled: false,
          resolve: () => { entry.settled = true; resolve(); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        flights.push(entry);
      }),
    );
    mocks.refresh.mockImplementation(async () => {
      refreshLog.push({ ownerAtRefresh: credentialOwner() });
    });

    const stats = {
      clicks: 0,
      doubleClicks: 0,
      machineSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      resolves: 0,
      rejects: 0,
      sameOwnerUnmountRefreshes: 0,
      crossOwnerSuppressed: 0,
      crossOwnerParallelAdmission: 0,
    };

    const seeds = [7, 19, 41, 73];
    for (const seed of seeds) {
      const rng = createPrng(seed);
      flights.length = 0;
      refreshLog.length = 0;
      mocks.toast.mockClear();

      const owners = ["mbt-dep-a", "mbt-dep-b", "mbt-dep-c"] as const;
      const machines = ["box-a", "box-b"] as const;
      let ownerIdx = 0;
      let ownerGen = 0;
      await act(async () => setToken(`${owners[ownerIdx]}-${seed}-${ownerGen}`));
      let curMachine: string = machines[0];
      let mounted = true;

      const renderCurrent = async () => {
        if (!mounted) {
          await act(async () => root.render(null));
          return;
        }
        await act(async () => root.render(<DeployHarness machine={makeMachine(curMachine)} />));
      };
      await renderCurrent();

      for (let step = 0; step < 50; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (mounted && roll < 30) {
          const curOwner = credentialOwner();
          const alreadyInFlightSameScope = pending.some((f) => f.owner === curOwner && f.machineId === curMachine);
          const otherOwnerInFlightSameMachine = pending.some((f) => f.owner !== curOwner && f.machineId === curMachine);
          expect(pendingText()).toBe(String(alreadyInFlightSameScope));

          if (!alreadyInFlightSameScope) {
            const before = flights.length;
            const dbl = rng.bool(0.45);
            await act(async () => {
              btn()!.click();
              if (dbl) btn()!.click();
            });
            stats.clicks++;
            if (dbl) stats.doubleClicks++;
            expect(flights.length - before).toBe(1);
            if (otherOwnerInFlightSameMachine) stats.crossOwnerParallelAdmission++;
          }
        } else if (roll < 46) {
          curMachine = curMachine === machines[0] ? machines[1] : machines[0];
          stats.machineSwitches++;
          await renderCurrent();
          if (mounted) expect(errorTextNode()).toBe("");
        } else if (roll < 62) {
          ownerIdx = (ownerIdx + 1) % owners.length;
          ownerGen++;
          await act(async () => setToken(`${owners[ownerIdx]}-${seed}-${ownerGen}`));
          stats.ownerSwitches++;
          await renderCurrent();
          if (mounted) {
            expect(errorTextNode()).toBe("");
            expect(pendingText()).toBe("false");
          }
        } else if (roll < 72) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await renderCurrent();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const ownerBefore = credentialOwner();
          const refreshesBefore = refreshLog.length;
          const toastsBefore = mocks.toast.mock.calls.length;
          const sameOwner = flight.owner === ownerBefore;

          if (rng.bool(0.6)) {
            stats.resolves++;
            await act(async () => flight.resolve());
            await flush();
            if (!sameOwner) {
              expect(refreshLog.length).toBe(refreshesBefore);
              stats.crossOwnerSuppressed++;
            } else {
              expect(refreshLog.length).toBe(refreshesBefore + 1);
              if (!mounted) stats.sameOwnerUnmountRefreshes++;
            }
          } else {
            stats.rejects++;
            await act(async () => flight.reject(new Error(`err-${flight.id}`)));
            await flush();
            if (!mounted || !sameOwner || flight.machineId !== curMachine) {
              expect(mocks.toast.mock.calls.length).toBe(toastsBefore);
            }
          }
        }
      }

      // Drain remaining flights cleanly.
      for (const flight of flights.filter((f) => !f.settled)) {
        const ownerBefore = credentialOwner();
        const refreshesBefore = refreshLog.length;
        await act(async () => flight.resolve());
        await flush();
        if (flight.owner !== ownerBefore) {
          expect(refreshLog.length).toBe(refreshesBefore);
          stats.crossOwnerSuppressed++;
        }
      }
    }

    // Anti-vacuity assertions.
    expect(stats.clicks).toBeGreaterThan(10);
    expect(stats.doubleClicks).toBeGreaterThan(3);
    expect(stats.machineSwitches).toBeGreaterThan(5);
    expect(stats.ownerSwitches).toBeGreaterThan(5);
    expect(stats.unmounts).toBeGreaterThan(3);
    expect(stats.resolves).toBeGreaterThan(5);
    expect(stats.rejects).toBeGreaterThan(3);
    expect(stats.sameOwnerUnmountRefreshes).toBeGreaterThan(0);
    expect(stats.crossOwnerSuppressed).toBeGreaterThan(0);
    expect(stats.crossOwnerParallelAdmission).toBeGreaterThan(0);
  });
});
