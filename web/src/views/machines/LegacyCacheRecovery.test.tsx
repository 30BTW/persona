// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { CleanupResult, Diagnosis, DiagnosisCache } from "../../lib/machine-diagnosis";
import type { Machine } from "../../lib/types";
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
  cleanup: vi.fn(),
  reload: vi.fn(),
  cachesByMachine: {} as Record<string, DiagnosisCache[]>,
}));

vi.mock("../../lib/machine-diagnosis", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/machine-diagnosis")>();
  return { ...real, cleanup: (...args: unknown[]) => mocks.cleanup(...args) };
});
vi.mock("./AlertParts", async (importOriginal) => {
  const real = await importOriginal<typeof import("./AlertParts")>();
  return {
    ...real,
    useDiagnosis: (mid: string) => {
      const data: Diagnosis = {
        disk: {
          volumes: [],
          folders: [],
          caches: mocks.cachesByMachine[mid] ?? [],
        },
      } as unknown as Diagnosis;
      return { read: { state: "ok", data }, reload: mocks.reload };
    },
  };
});

import { LegacyCacheRecovery } from "./LegacyCacheRecovery";

function makeMachine(id: string): Machine {
  return { id, name: id, online: true } as Machine;
}

function makeCache(id: string, bytes = 1024, in_use = false): DiagnosisCache {
  return { id, path: `/cache/${id}`, bytes, in_use };
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const cleanOpenBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="clean-selected"]');
const cleanConfirmBtn = () => document.querySelector<HTMLButtonElement>('[data-testid="clean-confirm"]');
const cleanupResultEl = () => host.querySelector<HTMLElement>('[data-testid="cleanup-result"]');

beforeEach(async () => {
  await initI18n("en");
  mocks.cleanup.mockReset();
  mocks.reload.mockReset();
  mocks.cachesByMachine = {
    "box-a": [makeCache("npm-cache", 2048)],
    "box-b": [makeCache("go-build", 4096)],
  };
  await act(async () => setToken("lcr-init"));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  await initI18n("zh-Hans");
});

describe("LegacyCacheRecovery fencing", () => {
  it("blocks same-tick double cleanup, snapshots confirmed selection, and fences machine/owner switches and unmount", async () => {
    interface PendingCleanup {
      id: number;
      machineId: string;
      cacheIds: string[];
      owner: string;
      settled: boolean;
      resolve: (r: CleanupResult) => void;
      reject: (e: Error) => void;
    }
    const calls: PendingCleanup[] = [];
    mocks.cleanup.mockImplementation((machineId: string, cacheIds: string[]) =>
      new Promise<CleanupResult>((resolve, reject) => {
        const entry: PendingCleanup = {
          id: calls.length + 1,
          machineId,
          cacheIds,
          owner: credentialOwner(),
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        calls.push(entry);
      }),
    );

    await act(async () => setToken("lcr-owner-a"));
    await act(async () => root.render(<LegacyCacheRecovery machine={makeMachine("box-a")} />));
    await flush();

    // 1. Open confirmation dialog with [npm-cache], then simulate background diagnosis adding pip-cache
    // while the confirmation dialog is open -> Confirm must delete ONLY the snapshotted [npm-cache],
    // and same-tick double-click must dispatch only ONE cleanup call!
    await act(async () => cleanOpenBtn()!.click());
    await flush();
    mocks.cachesByMachine["box-a"] = [makeCache("npm-cache", 2048), makeCache("pip-cache", 4096)];
    await act(async () => root.render(<LegacyCacheRecovery machine={makeMachine("box-a")} />));
    await flush();

    await act(async () => {
      cleanConfirmBtn()!.click();
      cleanConfirmBtn()!.click();
    });
    expect(calls).toHaveLength(1);
    expect(calls[0].cacheIds).toEqual(["npm-cache"]);

    // 2. Switch machine to box-b while box-a cleanup is in flight -> dialog resets immediately,
    // and box-a resolving must NOT populate box-b's cleanup-result or call reload() on box-b!
    await act(async () => root.render(<LegacyCacheRecovery machine={makeMachine("box-b")} />));
    await flush();
    expect(cleanConfirmBtn()).toBeNull();
    expect(cleanupResultEl()).toBeNull();

    await act(async () =>
      calls[0].resolve({ freed_bytes: 2048, items: [{ id: "npm-cache", bytes: 2048, status: "cleaned" }] }),
    );
    await flush();
    expect(cleanupResultEl()).toBeNull();
    expect(mocks.reload).not.toHaveBeenCalled();

    // 3. Start cleanup on box-b, switch credential owner -> resolving must NOT populate result or call reload().
    await act(async () => cleanOpenBtn()!.click());
    await flush();
    await act(async () => cleanConfirmBtn()!.click());
    expect(calls).toHaveLength(2);
    await act(async () => setToken("lcr-owner-b"));
    await flush();
    expect(cleanConfirmBtn()).toBeNull();

    await act(async () =>
      calls[1].resolve({ freed_bytes: 4096, items: [{ id: "go-build", bytes: 4096, status: "cleaned" }] }),
    );
    await flush();
    expect(cleanupResultEl()).toBeNull();
    expect(mocks.reload).not.toHaveBeenCalled();

    // 4. Unmount while cleanup is in flight -> resolving must NOT call reload().
    await act(async () => cleanOpenBtn()!.click());
    await flush();
    await act(async () => cleanConfirmBtn()!.click());
    expect(calls).toHaveLength(3);
    await act(async () => root.render(null));
    await act(async () =>
      calls[2].resolve({ freed_bytes: 4096, items: [{ id: "go-build", bytes: 4096, status: "cleaned" }] }),
    );
    await flush();
    expect(mocks.reload).not.toHaveBeenCalled();
  });

  it("maintains cleanup fencing invariants across seeded random interleavings (MBT)", async () => {
    interface InFlight {
      id: number;
      machineId: string;
      cacheIds: string[];
      owner: string;
      settled: boolean;
      resolve: (r: CleanupResult) => void;
      reject: (e: Error) => void;
    }
    const flights: InFlight[] = [];
    const reloadLog: { owner: string; machineId: string }[] = [];

    let curMachine = "box-a";
    mocks.cleanup.mockImplementation((machineId: string, cacheIds: string[]) =>
      new Promise<CleanupResult>((resolve, reject) => {
        const entry: InFlight = {
          id: flights.length + 1,
          machineId,
          cacheIds,
          owner: credentialOwner(),
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        flights.push(entry);
      }),
    );
    mocks.reload.mockImplementation(() => {
      reloadLog.push({ owner: credentialOwner(), machineId: curMachine });
    });

    const stats = {
      cleanups: 0,
      doubleCleanupsBlocked: 0,
      machineSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      resolves: 0,
      rejects: 0,
      staleSuppressed: 0,
    };

    for (const seed of [11, 29, 53, 89]) {
      const rng = createPrng(seed);
      flights.length = 0;
      reloadLog.length = 0;

      let ownerIdx = 0;
      curMachine = "box-a";
      let mounted = true;
      let scopeEpoch = 0;
      const flightEpoch = new Map<number, number>();

      const switchOwner = async () => {
        ownerIdx++;
        await act(async () => setToken(`mbt-lcr-${seed}-${ownerIdx}`));
      };
      await switchOwner();

      const renderCur = async () => {
        await act(async () =>
          root.render(mounted ? <LegacyCacheRecovery machine={makeMachine(curMachine)} /> : null),
        );
      };
      await renderCur();
      await flush();

      for (let step = 0; step < 55; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (mounted && roll < 30) {
          if (!cleanConfirmBtn()) {
            const openBtn = cleanOpenBtn();
            if (openBtn && !openBtn.disabled) {
              await act(async () => openBtn.click());
              await flush();
            }
          }
          const cfm = cleanConfirmBtn();
          if (cfm && !cfm.disabled) {
            const before = flights.length;
            const dbl = rng.bool(0.5);
            await act(async () => {
              cfm.click();
              if (dbl) cfm.click();
            });
            expect(flights.length - before).toBe(1);
            flightEpoch.set(flights[flights.length - 1].id, scopeEpoch);
            stats.cleanups++;
            if (dbl) stats.doubleCleanupsBlocked++;
          }
        } else if (mounted && roll < 46) {
          curMachine = curMachine === "box-a" ? "box-b" : "box-a";
          scopeEpoch++;
          stats.machineSwitches++;
          await renderCur();
          await flush();
          expect(cleanConfirmBtn()).toBeNull();
          expect(cleanupResultEl()).toBeNull();
        } else if (roll < 60) {
          await switchOwner();
          scopeEpoch++;
          stats.ownerSwitches++;
          await renderCur();
          await flush();
          if (mounted) {
            expect(cleanConfirmBtn()).toBeNull();
            expect(cleanupResultEl()).toBeNull();
          }
        } else if (roll < 70) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await renderCur();
          await flush();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const curOwner = credentialOwner();
          const reloadsBefore = reloadLog.length;
          const isLocal = mounted && flight.owner === curOwner && flightEpoch.get(flight.id) === scopeEpoch;

          if (rng.bool(0.65)) {
            stats.resolves++;
            await act(async () =>
              flight.resolve({
                freed_bytes: 1024,
                items: flight.cacheIds.map((id) => ({ id, bytes: 1024, status: "cleaned" })),
              }),
            );
            await flush();
            if (!isLocal) {
              expect(reloadLog.length).toBe(reloadsBefore);
              stats.staleSuppressed++;
            } else {
              expect(reloadLog.length).toBe(reloadsBefore + 1);
            }
          } else {
            stats.rejects++;
            await act(async () => flight.reject(new Error(`err-${flight.id}`)));
            await flush();
            expect(reloadLog.length).toBe(reloadsBefore);
          }
        }
      }

      for (const flight of flights.filter((f) => !f.settled)) {
        await act(async () => flight.resolve({ freed_bytes: 0, items: [] }));
        await flush();
      }
    }

    // Anti-vacuity assertions.
    expect(stats.cleanups).toBeGreaterThan(8);
    expect(stats.doubleCleanupsBlocked).toBeGreaterThan(2);
    expect(stats.machineSwitches).toBeGreaterThan(4);
    expect(stats.ownerSwitches).toBeGreaterThan(4);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.resolves).toBeGreaterThan(4);
    expect(stats.rejects).toBeGreaterThan(1);
    expect(stats.staleSuppressed).toBeGreaterThan(0);
  });
});
