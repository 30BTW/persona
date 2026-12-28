// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { StopOutcome } from "../../lib/machine-handoff";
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
  stopAgents: vi.fn(),
  refresh: vi.fn(),
}));

vi.mock("../../lib/machine-handoff", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/machine-handoff")>();
  return { ...real, stopAgents: (...args: unknown[]) => mocks.stopAgents(...args) };
});
vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return { ...real, refresh: (...args: unknown[]) => mocks.refresh(...args) };
});
vi.mock("./AlertParts", async (importOriginal) => {
  const real = await importOriginal<typeof import("./AlertParts")>();
  return {
    ...real,
    useDiagnosis: () => ({ read: { state: "ok", data: { processes: { count: 0, mem_total: 0, groups: [] } } }, reload: vi.fn() }),
  };
});

import { PressureSection } from "./AlertPressure";

function makeMachine(id: string): Machine {
  return { id, name: id, online: true } as Machine;
}

function makeIdleSession(id: string, machineId: string): Session {
  return {
    session_id: id,
    machine_id: machineId,
    title: id,
    status: "idle",
    alive: true,
    activity: "idle",
  } as unknown as Session;
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const stopOpenBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="stop-idle"]');
const stopConfirmBtn = () => document.querySelector<HTMLButtonElement>('[data-testid="stop-confirm"]');
const outcomeBox = () => host.querySelector<HTMLElement>('[data-testid="stop-outcome"]');

beforeEach(async () => {
  await initI18n("en");
  mocks.stopAgents.mockReset();
  mocks.refresh.mockReset().mockResolvedValue(undefined);
  await act(async () => setToken("ap-init"));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  await initI18n("zh-Hans");
});

describe("AlertPressure PressureActions fencing", () => {
  it("blocks same-tick double stop, resets across machine/owner switches, and reconciles same-owner unmount refresh", async () => {
    interface PendingStop {
      id: number;
      sessions: Session[];
      owner: string;
      settled: boolean;
      resolve: (out: StopOutcome[]) => void;
      reject: (e: Error) => void;
    }
    const calls: PendingStop[] = [];
    mocks.stopAgents.mockImplementation((list: Session[]) =>
      new Promise<StopOutcome[]>((resolve, reject) => {
        const entry: PendingStop = {
          id: calls.length + 1,
          sessions: list,
          owner: credentialOwner(),
          settled: false,
          resolve: (out) => { entry.settled = true; resolve(out); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        calls.push(entry);
      }),
    );

    const mA = makeMachine("box-a");
    const mB = makeMachine("box-b");
    const sA = [makeIdleSession("sess-a", "box-a")];
    const sB = [makeIdleSession("sess-b", "box-b")];

    await act(async () => setToken("ap-owner-a"));
    await act(async () => root.render(<PressureSection kind="memory" machine={mA} agents={sA} agentsKnown="yes" />));
    await flush();

    // 1. Open confirmation and double-click Confirm in the same tick -> only ONE stopAgents call.
    await act(async () => stopOpenBtn()!.click());
    await flush();
    await act(async () => {
      stopConfirmBtn()!.click();
      stopConfirmBtn()!.click();
    });
    expect(calls).toHaveLength(1);

    // 2. Switch machine from box-a to box-b while box-a's stopAgents is in flight:
    // confirmation dialog closes immediately, and box-a settling does NOT display box-a's outcome on box-b,
    // while still refreshing store because the credential owner is the same.
    await act(async () => root.render(<PressureSection kind="memory" machine={mB} agents={sB} agentsKnown="yes" />));
    await flush();
    expect(stopConfirmBtn()).toBeNull();
    expect(outcomeBox()).toBeNull();

    await act(async () => calls[0].resolve([{ session: sA[0], ok: true }]));
    await flush();
    expect(outcomeBox()).toBeNull();
    expect(mocks.refresh).toHaveBeenCalledTimes(1);

    // 3. Start stop on box-b, then switch credential owner -> resolving must NOT call refresh() on the new owner or show outcome.
    await act(async () => stopOpenBtn()!.click());
    await flush();
    await act(async () => stopConfirmBtn()!.click());
    expect(calls).toHaveLength(2);

    await act(async () => setToken("ap-owner-b"));
    await flush();
    expect(stopConfirmBtn()).toBeNull();
    await act(async () => calls[1].resolve([{ session: sB[0], ok: true }]));
    await flush();
    expect(mocks.refresh).toHaveBeenCalledTimes(1);
    expect(outcomeBox()).toBeNull();

    // 4. Local unmount within the same credential owner still reconciles via refresh() on success.
    await act(async () => stopOpenBtn()!.click());
    await flush();
    await act(async () => stopConfirmBtn()!.click());
    expect(calls).toHaveLength(3);
    await act(async () => root.render(null));
    await act(async () => calls[2].resolve([{ session: sB[0], ok: true }]));
    await flush();
    expect(mocks.refresh).toHaveBeenCalledTimes(2);
  });

  it("maintains stop fencing and owner refresh invariants across seeded random interleavings (MBT)", async () => {
    interface InFlight {
      id: number;
      machineId: string;
      session: Session;
      owner: string;
      settled: boolean;
      resolve: (out: StopOutcome[]) => void;
      reject: (e: Error) => void;
    }
    const flights: InFlight[] = [];
    const refreshOwners: string[] = [];

    mocks.stopAgents.mockImplementation((list: Session[]) =>
      new Promise<StopOutcome[]>((resolve, reject) => {
        const entry: InFlight = {
          id: flights.length + 1,
          machineId: list[0]?.machine_id ?? "",
          session: list[0],
          owner: credentialOwner(),
          settled: false,
          resolve: (out) => { entry.settled = true; resolve(out); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        flights.push(entry);
      }),
    );
    mocks.refresh.mockImplementation(async () => {
      refreshOwners.push(credentialOwner());
    });

    const stats = {
      stops: 0,
      doubleStopsBlocked: 0,
      machineSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      resolves: 0,
      rejects: 0,
      sameOwnerUnmountRefreshes: 0,
      crossOwnerSuppressed: 0,
    };

    for (const seed of [13, 37, 67, 97]) {
      const rng = createPrng(seed);
      flights.length = 0;
      refreshOwners.length = 0;

      let ownerIdx = 0;
      let curMachine = "box-a";
      let mounted = true;

      const switchOwner = async () => {
        ownerIdx++;
        await act(async () => setToken(`mbt-ap-${seed}-${ownerIdx}`));
      };
      await switchOwner();

      const renderCur = async () => {
        if (!mounted) {
          await act(async () => root.render(null));
          return;
        }
        await act(async () =>
          root.render(
            <PressureSection
              kind="memory"
              machine={makeMachine(curMachine)}
              agents={[makeIdleSession(`sess-${curMachine}`, curMachine)]}
              agentsKnown="yes"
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
          if (!stopConfirmBtn()) {
            const openBtn = stopOpenBtn();
            if (openBtn && !openBtn.disabled) {
              await act(async () => openBtn.click());
              await flush();
            }
          }
          const cfm = stopConfirmBtn();
          if (cfm && !cfm.disabled) {
            const before = flights.length;
            const dbl = rng.bool(0.5);
            await act(async () => {
              cfm.click();
              if (dbl) cfm.click();
            });
            expect(flights.length - before).toBe(1);
            stats.stops++;
            if (dbl) stats.doubleStopsBlocked++;
          }
        } else if (mounted && roll < 46) {
          curMachine = curMachine === "box-a" ? "box-b" : "box-a";
          stats.machineSwitches++;
          await renderCur();
          await flush();
          expect(stopConfirmBtn()).toBeNull();
          expect(outcomeBox()).toBeNull();
        } else if (roll < 60) {
          await switchOwner();
          stats.ownerSwitches++;
          await renderCur();
          await flush();
          if (mounted) {
            expect(stopConfirmBtn()).toBeNull();
            expect(outcomeBox()).toBeNull();
          }
        } else if (roll < 72) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await renderCur();
          await flush();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const curOwner = credentialOwner();
          const refreshesBefore = refreshOwners.length;
          const sameOwner = flight.owner === curOwner;

          if (rng.bool(0.7)) {
            stats.resolves++;
            await act(async () => flight.resolve([{ session: flight.session, ok: true }]));
            await flush();
            if (!sameOwner) {
              expect(refreshOwners.length).toBe(refreshesBefore);
              stats.crossOwnerSuppressed++;
            } else {
              expect(refreshOwners.length).toBe(refreshesBefore + 1);
              if (!mounted) stats.sameOwnerUnmountRefreshes++;
            }
          } else {
            stats.rejects++;
            await act(async () => flight.reject(new Error(`err-${flight.id}`)));
            await flush();
            expect(refreshOwners.length).toBe(refreshesBefore);
          }
        }
      }

      for (const flight of flights.filter((f) => !f.settled)) {
        await act(async () => flight.resolve([{ session: flight.session, ok: true }]));
        await flush();
      }
    }

    // Anti-vacuity assertions.
    expect(stats.stops).toBeGreaterThan(8);
    expect(stats.doubleStopsBlocked).toBeGreaterThan(2);
    expect(stats.machineSwitches).toBeGreaterThan(4);
    expect(stats.ownerSwitches).toBeGreaterThan(4);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.resolves).toBeGreaterThan(4);
    expect(stats.rejects).toBeGreaterThan(1);
    expect(stats.sameOwnerUnmountRefreshes).toBeGreaterThan(0);
    expect(stats.crossOwnerSuppressed).toBeGreaterThan(0);
  });
});
