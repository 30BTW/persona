// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../../test/mbt-engine";

const mocks = vi.hoisted(() => ({
  api: vi.fn(),
  toast: vi.fn(),
  refreshAssistant: vi.fn(() => Promise.resolve()),
}));

vi.mock("../../../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../../lib/api")>();
  return { ...actual, api: mocks.api };
});

vi.mock("../../../lib/store", () => ({
  useStore: (selector: (state: { readOnlySession: boolean }) => unknown) =>
    selector({ readOnlySession: false }),
  refreshAssistant: mocks.refreshAssistant,
}));

vi.mock("../../../ui/atoms", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../../ui/atoms")>();
  return { ...actual, toast: mocks.toast };
});

import { initI18n } from "../../../i18n";
import { credentialOwner, setToken } from "../../../lib/api";
import { TimelineAssistantBehaviorSection } from "./BackgroundBehaviorSection";

interface BehaviorProfile {
  manager: string;
  main_tasks_quiet: boolean;
  main_background_to_notifications: boolean;
  interject_background: boolean;
}

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeProfile(
  manager: string,
  overrides: Partial<BehaviorProfile> = {},
): BehaviorProfile {
  return {
    manager,
    main_tasks_quiet: false,
    main_background_to_notifications: false,
    interject_background: false,
    ...overrides,
  };
}

const flush = async (ticks = 5) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

describe("TimelineAssistantBehaviorSection concurrency, owner, and unmount fencing", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("en");
    mocks.api.mockReset();
    mocks.toast.mockClear();
    mocks.refreshAssistant.mockClear();
    setToken("tok-hub-a", "id-a");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    await initI18n("zh-Hans");
  });

  const deliverySwitch = () =>
    host.querySelector<HTMLButtonElement>('[data-testid="uil-tl-behavior-delivery-row"] button[role="switch"]');
  const quietSwitch = () =>
    host.querySelector<HTMLButtonElement>('[data-testid="uil-tl-behavior-quiet-row"] button[role="switch"]');
  const rhythmSelect = () =>
    host.querySelector<HTMLSelectElement>('[data-testid="uil-tl-rhythm-select"]');

  it("blocks same-tick double-clicks and disables all behavior controls while a PUT is in flight", async () => {
    const putGate = deferred<BehaviorProfile>();
    const putCalls: Array<Record<string, unknown>> = [];

    mocks.api.mockImplementation((_path: string, init?: { method?: string; json?: Record<string, unknown> }) => {
      if (init?.method === "PUT") {
        putCalls.push(init.json ?? {});
        return putGate.promise;
      }
      return Promise.resolve(makeProfile("mgr-1"));
    });

    await act(async () => {
      root.render(<TimelineAssistantBehaviorSection managerId="mgr-1" assistantName="Alpha" />);
    });
    await flush();

    // Same-tick double-click on delivery AND click on quiet must issue only ONE PUT.
    await act(async () => {
      deliverySwitch()!.click();
      deliverySwitch()!.click();
      quietSwitch()!.click();
    });

    expect(putCalls).toHaveLength(1);
    expect(putCalls[0]).toEqual({ main_background_to_notifications: true });
    // All three controls must be disabled while any write is in flight.
    expect(deliverySwitch()!.disabled).toBe(true);
    expect(quietSwitch()!.disabled).toBe(true);
    expect(rhythmSelect()!.disabled).toBe(true);

    await act(async () => {
      putGate.resolve(makeProfile("mgr-1", { main_background_to_notifications: true }));
    });
    await flush();

    expect(deliverySwitch()!.disabled).toBe(false);
    expect(quietSwitch()!.disabled).toBe(false);
    expect(rhythmSelect()!.disabled).toBe(false);
    expect(deliverySwitch()!.getAttribute("aria-checked")).toBe("true");
    expect(mocks.refreshAssistant).toHaveBeenCalledTimes(1);
  });

  it("re-fetches and isolates GET/PUT responses across credentialOwner switches for the same managerId", async () => {
    const getHubA = deferred<BehaviorProfile>();
    const getHubB = deferred<BehaviorProfile>();
    const putHubA = deferred<BehaviorProfile>();
    let getCount = 0;

    mocks.api.mockImplementation((_path: string, init?: { method?: string }) => {
      if (init?.method === "PUT") return putHubA.promise;
      getCount += 1;
      return getCount === 1 ? getHubA.promise : getHubB.promise;
    });

    await act(async () => {
      root.render(<TimelineAssistantBehaviorSection managerId="same-mgr" assistantName="Alpha" />);
    });
    await act(async () => {
      getHubA.resolve(makeProfile("same-mgr", { main_background_to_notifications: false, main_tasks_quiet: false }));
    });
    await flush();

    // Start a PUT on Hub A.
    await act(async () => {
      deliverySwitch()!.click();
    });

    // Switch credential owner while keeping the exact same managerId.
    await act(async () => {
      setToken("tok-hub-b", "id-b");
    });
    await flush();

    // Must immediately re-fetch /assistant for Hub B and hide Hub A switches while loading.
    expect(getCount).toBe(2);
    expect(deliverySwitch()).toBeNull();

    // Resolve Hub B GET with distinct values.
    await act(async () => {
      getHubB.resolve(makeProfile("same-mgr", { main_background_to_notifications: false, main_tasks_quiet: true }));
    });
    await flush();
    expect(quietSwitch()!.getAttribute("aria-checked")).toBe("true");
    expect(deliverySwitch()!.getAttribute("aria-checked")).toBe("false");

    // Late resolution of Hub A PUT MUST NOT overwrite Hub B switches or call refreshAssistant().
    await act(async () => {
      putHubA.resolve(makeProfile("same-mgr", { main_background_to_notifications: true, main_tasks_quiet: false }));
    });
    await flush();

    expect(deliverySwitch()!.getAttribute("aria-checked")).toBe("false");
    expect(quietSwitch()!.getAttribute("aria-checked")).toBe("true");
    expect(mocks.refreshAssistant).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("delivers same-owner refreshAssistant reconciliation after local unmount while suppressing cross-owner refresh and toasts", async () => {
    const putSameOwner = deferred<BehaviorProfile>();
    const putCrossOwner = deferred<BehaviorProfile>();
    let putIdx = 0;

    mocks.api.mockImplementation((_path: string, init?: { method?: string }) => {
      if (init?.method === "PUT") {
        putIdx += 1;
        return putIdx === 1 ? putSameOwner.promise : putCrossOwner.promise;
      }
      return Promise.resolve(makeProfile("mgr-1"));
    });

    // 1. Local unmount on the SAME hub/owner -> confirmed write MUST still call refreshAssistant().
    await act(async () => {
      root.render(<TimelineAssistantBehaviorSection managerId="mgr-1" assistantName="Alpha" />);
    });
    await flush();
    await act(async () => {
      deliverySwitch()!.click();
    });
    act(() => root.unmount());
    await act(async () => {
      putSameOwner.resolve(makeProfile("mgr-1", { main_background_to_notifications: true }));
    });
    await flush();
    expect(mocks.refreshAssistant).toHaveBeenCalledTimes(1);
    expect(mocks.toast).not.toHaveBeenCalled();

    // 2. Local unmount followed by credentialOwner switch -> MUST NOT call refreshAssistant() or toast.
    mocks.refreshAssistant.mockClear();
    root = createRoot(host);
    await act(async () => {
      root.render(<TimelineAssistantBehaviorSection managerId="mgr-1" assistantName="Alpha" />);
    });
    await flush();
    await act(async () => {
      deliverySwitch()!.click();
    });
    act(() => root.unmount());
    setToken("tok-hub-b", "id-b");
    await act(async () => {
      putCrossOwner.resolve(makeProfile("mgr-1", { main_background_to_notifications: true }));
    });
    await flush();
    expect(mocks.refreshAssistant).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();

    root = createRoot(host);
  });

  it("preserves single-flight PUTs, owner/manager isolation, and zero stale commits under seeded random interleavings", async () => {
    const SEEDS = 16;
    const STEPS = 70;

    let currentGetsResolved = 0;
    let staleGetsSettled = 0;
    let currentPutsResolved = 0;
    let currentPutsRejected = 0;
    let stalePutsSettled = 0;
    let blockedDuplicateWrites = 0;
    let ownerSwitches = 0;
    let managerSwitches = 0;

    for (let seed = 1; seed <= SEEDS; seed++) {
      const prng = createPrng(seed * 6151);
      let manager: "A" | "B" = "A";
      let hub: "H1" | "H2" = "H1";
      setToken(`tok-${seed}-H1`, `id-${seed}-0`);
      mocks.toast.mockClear();
      mocks.refreshAssistant.mockClear();

      interface GetFlight {
        id: number;
        owner: string;
        manager: string;
        epoch: number;
        aborted: boolean;
        gate: Deferred<BehaviorProfile>;
        settled: boolean;
      }
      interface PutFlight {
        id: number;
        owner: string;
        manager: string;
        epoch: number;
        payload: Partial<BehaviorProfile>;
        gate: Deferred<BehaviorProfile>;
        settled: boolean;
      }

      let modelEpoch = 0;
      let nextGetId = 0;
      let nextPutId = 0;
      const getFlights: GetFlight[] = [];
      const putFlights: PutFlight[] = [];

      // Authoritative state per (owner, manager).
      const truth = new Map<string, BehaviorProfile>();
      const stateFor = (owner: string, mgr: string) => {
        const k = `${owner}\0${mgr}`;
        let p = truth.get(k);
        if (!p) {
          p = makeProfile(mgr, {
            main_tasks_quiet: prng.bool(),
            main_background_to_notifications: prng.bool(),
            interject_background: prng.bool(),
          });
          truth.set(k, p);
        }
        return p;
      };

      mocks.api.mockImplementation(
        (_path: string, init?: { method?: string; headers?: HeadersInit; json?: Partial<BehaviorProfile>; signal?: AbortSignal }) => {
          const headers = new Headers(init?.headers);
          const reqMgr = headers.get("X-Persona-Manager") ?? "";
          const reqOwner = credentialOwner();
          if (init?.method === "PUT") {
            // Single-flight invariant per epoch: at most 1 unsettled PUT for the current epoch.
            const activeInEpoch = putFlights.filter((f) => !f.settled && f.epoch === modelEpoch);
            expect(activeInEpoch.length).toBe(0);
            const gate = deferred<BehaviorProfile>();
            putFlights.push({
              id: ++nextPutId,
              owner: reqOwner,
              manager: reqMgr,
              epoch: modelEpoch,
              payload: init.json ?? {},
              gate,
              settled: false,
            });
            return gate.promise;
          }
          const gate = deferred<BehaviorProfile>();
          const f: GetFlight = {
            id: ++nextGetId,
            owner: reqOwner,
            manager: reqMgr,
            epoch: modelEpoch,
            aborted: false,
            gate,
            settled: false,
          };
          // Reject odd-ID GETs on abort, keep even-ID GETs pending to test post-await defense-in-depth.
          init?.signal?.addEventListener("abort", () => {
            f.aborted = true;
            if (f.id % 2 === 1 && !f.settled) {
              f.settled = true;
              f.gate.reject(Object.assign(new Error("aborted"), { name: "AbortError" }));
            }
          });
          getFlights.push(f);
          return gate.promise;
        },
      );

      const renderCurrent = async () => {
        await act(async () => {
          root.render(<TimelineAssistantBehaviorSection managerId={manager} assistantName={`Mgr-${manager}`} />);
        });
      };

      await renderCurrent();

      for (let step = 0; step < STEPS; step++) {
        const curOwner = credentialOwner();
        const pendingGets = getFlights.filter((f) => !f.settled);
        const pendingPuts = putFlights.filter((f) => !f.settled);
        const isCurrentGet = (f: GetFlight) =>
          f.epoch === modelEpoch && f.owner === curOwner && f.manager === manager && !f.aborted;
        const isCurrentPut = (f: PutFlight) =>
          f.epoch === modelEpoch && f.owner === curOwner && f.manager === manager;

        const roll = prng.next();
        const delBtn = deliverySwitch();
        const qBtn = quietSwitch();

        if (pendingGets.length > 0 && roll < 0.28) {
          const stale = pendingGets.filter((f) => !isCurrentGet(f));
          const live = pendingGets.filter((f) => isCurrentGet(f));
          const pickStale = stale.length > 0 && (live.length === 0 || prng.next() < 0.45);
          const f = pickStale ? prng.pick(stale) : prng.pick(live);
          const wasCurrent = isCurrentGet(f);
          f.settled = true;

          const snap = stateFor(f.owner, f.manager);
          await act(async () => {
            if (prng.next() < 0.85) f.gate.resolve({ ...snap });
            else f.gate.reject(new Error(`get-err-${f.id}`));
          });
          await flush(3);

          if (wasCurrent) currentGetsResolved += 1;
          else staleGetsSettled += 1;
        } else if (pendingPuts.length > 0 && roll < 0.56) {
          const stale = pendingPuts.filter((f) => !isCurrentPut(f));
          const live = pendingPuts.filter((f) => isCurrentPut(f));
          const pickStale = stale.length > 0 && (live.length === 0 || prng.next() < 0.5);
          const f = pickStale ? prng.pick(stale) : prng.pick(live);
          const wasCurrent = isCurrentPut(f);
          f.settled = true;

          const beforeToast = mocks.toast.mock.calls.length;
          const beforeRefresh = mocks.refreshAssistant.mock.calls.length;
          const succeed = prng.next() < 0.7;

          await act(async () => {
            if (succeed) {
              const cur = stateFor(f.owner, f.manager);
              const next: BehaviorProfile = { ...cur, ...f.payload, manager: f.manager };
              truth.set(`${f.owner}\0${f.manager}`, next);
              f.gate.resolve(next);
            } else {
              f.gate.reject(new Error(`put-err-${f.id}`));
            }
          });
          await flush(3);

          if (wasCurrent) {
            if (succeed) {
              currentPutsResolved += 1;
              expect(mocks.toast.mock.calls.length - beforeToast).toBe(0);
              const expectedRefresh =
                "main_background_to_notifications" in f.payload || "interject_background" in f.payload ? 1 : 0;
              expect(mocks.refreshAssistant.mock.calls.length - beforeRefresh).toBe(expectedRefresh);
            } else {
              currentPutsRejected += 1;
              expect(mocks.toast.mock.calls.length - beforeToast).toBe(1);
              expect(mocks.refreshAssistant.mock.calls.length - beforeRefresh).toBe(0);
            }
          } else {
            stalePutsSettled += 1;
            expect(mocks.toast.mock.calls.length - beforeToast).toBe(0);
            expect(mocks.refreshAssistant.mock.calls.length - beforeRefresh).toBe(0);
          }
        } else if (delBtn && !delBtn.disabled && qBtn && !qBtn.disabled && roll < 0.78) {
          const beforePuts = putFlights.length;
          const burst = prng.next() < 0.65 ? 2 : 1;
          const clickDelivery = prng.bool();
          await act(async () => {
            for (let k = 0; k < burst; k++) {
              if (clickDelivery) delBtn.click();
              else qBtn.click();
            }
            if (burst === 2) {
              if (clickDelivery) qBtn.click();
              else delBtn.click();
            }
          });
          expect(putFlights.length - beforePuts).toBe(1);
          if (burst === 2) blockedDuplicateWrites += 1;
        } else if (roll < 0.89) {
          hub = hub === "H1" ? "H2" : "H1";
          ownerSwitches += 1;
          modelEpoch += 1;
          await act(async () => {
            setToken(`tok-${seed}-${hub}-${step}`, `id-${seed}-${step}`);
          });
          await flush(2);
        } else {
          manager = manager === "A" ? "B" : "A";
          managerSwitches += 1;
          modelEpoch += 1;
          await renderCurrent();
          await flush(2);
        }

        // Invariant: if there is an active PUT for the current epoch, ALL controls must be disabled.
        const hasLivePut = putFlights.some((f) => !f.settled && isCurrentPut(f));
        const dNow = deliverySwitch();
        const qNow = quietSwitch();
        const rNow = rhythmSelect();
        if (hasLivePut && dNow && qNow && rNow) {
          expect(dNow.disabled).toBe(true);
          expect(qNow.disabled).toBe(true);
          expect(rNow.disabled).toBe(true);
        }
      }

      // Clean unmount.
      act(() => root.unmount());
      for (const f of getFlights) {
        if (!f.settled) {
          f.settled = true;
          f.gate.resolve(stateFor(f.owner, f.manager));
        }
      }
      for (const f of putFlights) {
        if (!f.settled) {
          f.settled = true;
          f.gate.reject(new Error("post-unmount"));
        }
      }
      await flush(3);
      root = createRoot(host);
    }

    expect(currentGetsResolved).toBeGreaterThanOrEqual(30);
    expect(staleGetsSettled).toBeGreaterThanOrEqual(15);
    expect(currentPutsResolved).toBeGreaterThanOrEqual(15);
    expect(currentPutsRejected).toBeGreaterThanOrEqual(8);
    expect(stalePutsSettled).toBeGreaterThanOrEqual(10);
    expect(blockedDuplicateWrites).toBeGreaterThanOrEqual(15);
    expect(ownerSwitches).toBeGreaterThanOrEqual(15);
    expect(managerSwitches).toBeGreaterThanOrEqual(15);
  });
});
