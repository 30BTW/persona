// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { createPrng } from "../../test/mbt-engine";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const mocks = vi.hoisted(() => ({
  toast: vi.fn(),
}));

vi.mock("../../lib/store", () => ({
  onHubEvent: () => () => {},
  onHello: () => () => {},
}));
vi.mock("../../ui/atoms", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../ui/atoms")>();
  return { ...real, toast: (...args: unknown[]) => mocks.toast(...args) };
});

import { PersonaSessionFilter } from "./PersonaSessionFilter";

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

let host: HTMLDivElement;
let root: Root;

const sw = () => host.querySelector<HTMLButtonElement>('button[role="switch"]');

beforeEach(async () => {
  mocks.toast.mockReset();
  await initI18n("en");
  await act(async () => setToken("psf-init"));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("usePersonaSessionFilter fencing", () => {
  it("blocks same-tick double toggles, isolates credential owners and machines, and suppresses stale toasts", async () => {
    interface PendingFetch {
      id: number;
      method: string;
      machineId: string;
      owner: string;
      next?: boolean;
      settled: boolean;
      resolve: (r: Response) => void;
      reject: (e: unknown) => void;
    }
    const reqs: PendingFetch[] = [];
    vi.stubGlobal("fetch", vi.fn((url: RequestInfo | URL, init?: RequestInit) =>
      new Promise<Response>((resolve, reject) => {
        const method = init?.method ?? "GET";
        const m = /\/machines\/([^/?]+)\/persona-session-filter/.exec(String(url));
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        const entry: PendingFetch = {
          id: reqs.length + 1,
          method,
          machineId: m ? decodeURIComponent(m[1]) : "",
          owner: credentialOwner(),
          next: body?.on,
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        init?.signal?.addEventListener("abort", () => {
          if (!entry.settled) entry.reject(new DOMException("aborted", "AbortError"));
        }, { once: true });
        reqs.push(entry);
      }),
    ));

    await act(async () => setToken("psf-owner-a"));
    await act(async () => root.render(<PersonaSessionFilter machineID="box-a" />));
    await flush();
    expect(reqs).toHaveLength(1);
    expect(reqs[0].method).toBe("GET");

    await act(async () => reqs[0].resolve(json({ on: false, source: "machine" })));
    await flush();
    expect(sw()?.getAttribute("aria-checked")).toBe("false");

    // 1. Same-tick double click dispatches only one PUT.
    await act(async () => {
      sw()!.click();
      sw()!.click();
    });
    expect(reqs.filter((r) => r.method === "PUT")).toHaveLength(1);
    expect(sw()?.disabled).toBe(true);

    // 2. Switching credential owner with the SAME machineID resets state and starts a new GET.
    await act(async () => setToken("psf-owner-b"));
    await flush();
    expect(sw()).toBeNull();
    const ownerBGet = reqs.find((r) => r.method === "GET" && r.owner === credentialOwner());
    expect(ownerBGet).toBeDefined();

    // Owner A's PUT settling after owner switch must NOT leak state or toast onto Owner B.
    const ownerAPut = reqs.find((r) => r.method === "PUT")!;
    await act(async () => ownerAPut.resolve(json({ on: true, source: "machine" })));
    await flush();
    expect(sw()).toBeNull();

    // Owner B loads as false.
    await act(async () => ownerBGet!.resolve(json({ on: false, source: "machine" })));
    await flush();
    expect(sw()?.getAttribute("aria-checked")).toBe("false");

    // 3. Start PUT on box-a, switch to box-b, reject box-a PUT -> must NOT toast on box-b.
    await act(async () => sw()!.click());
    const boxAPut = reqs[reqs.length - 1];
    expect(boxAPut.method).toBe("PUT");
    await act(async () => root.render(<PersonaSessionFilter machineID="box-b" />));
    await flush();
    await act(async () => boxAPut.reject(new Error("box-a-fail")));
    await flush();
    expect(mocks.toast).not.toHaveBeenCalled();

    // 4. Resolve box-b GET, start PUT, unmount, reject -> must NOT toast after unmount.
    const boxBGet = reqs.find((r) => r.method === "GET" && r.machineId === "box-b" && !r.settled)!;
    await act(async () => boxBGet.resolve(json({ on: true, source: "machine" })));
    await flush();
    await act(async () => sw()!.click());
    const boxBPut = reqs[reqs.length - 1];
    expect(boxBPut.method).toBe("PUT");
    await act(async () => root.render(null));
    await act(async () => boxBPut.reject(new Error("after-unmount")));
    await flush();
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("maintains read/write isolation across seeded random interleavings (MBT)", async () => {
    interface InFlight {
      id: number;
      method: "GET" | "PUT";
      owner: string;
      machineId: string;
      next?: boolean;
      settled: boolean;
      resolve: (r: Response) => void;
      reject: (e: unknown) => void;
    }
    const flights: InFlight[] = [];
    const serverOn = new Map<string, boolean>();

    vi.stubGlobal("fetch", vi.fn((url: RequestInfo | URL, init?: RequestInit) =>
      new Promise<Response>((resolve, reject) => {
        const method = (init?.method ?? "GET") as "GET" | "PUT";
        const m = /\/machines\/([^/?]+)\/persona-session-filter/.exec(String(url));
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        const entry: InFlight = {
          id: flights.length + 1,
          method,
          owner: credentialOwner(),
          machineId: m ? decodeURIComponent(m[1]) : "",
          next: body?.on,
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        init?.signal?.addEventListener("abort", () => {
          if (!entry.settled) entry.reject(new DOMException("aborted", "AbortError"));
        }, { once: true });
        flights.push(entry);
      }),
    ));

    const stats = {
      getsResolved: 0,
      putsDispatched: 0,
      doubleClicksBlocked: 0,
      putsResolved: 0,
      putsRejected: 0,
      machineSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      staleSuppressed: 0,
    };

    for (const seed of [23, 53, 79, 101]) {
      const rng = createPrng(seed);
      flights.length = 0;
      serverOn.clear();
      mocks.toast.mockClear();

      let ownerIdx = 0;
      const switchOwner = async () => {
        ownerIdx++;
        await act(async () => setToken(`mbt-psf-${seed}-${ownerIdx}`));
      };

      await switchOwner();
      let curMachine = "box-a";
      let mounted = true;

      const renderCur = async () => {
        await act(async () => root.render(mounted ? <PersonaSessionFilter machineID={curMachine} /> : null));
      };
      await renderCur();
      await flush();

      for (let step = 0; step < 50; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (mounted && roll < 26) {
          const btn = sw();
          if (btn && !btn.disabled) {
            const putsBefore = flights.filter((f) => f.method === "PUT").length;
            const dbl = rng.bool(0.5);
            await act(async () => {
              btn.click();
              if (dbl) btn.click();
            });
            const putsAfter = flights.filter((f) => f.method === "PUT").length;
            expect(putsAfter - putsBefore).toBe(1);
            stats.putsDispatched++;
            if (dbl) stats.doubleClicksBlocked++;
          }
        } else if (roll < 42) {
          curMachine = curMachine === "box-a" ? "box-b" : "box-a";
          stats.machineSwitches++;
          await renderCur();
          await flush();
        } else if (roll < 58) {
          await switchOwner();
          stats.ownerSwitches++;
          await flush();
          if (mounted) expect(sw()).toBeNull();
        } else if (roll < 68) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await renderCur();
          await flush();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const curOwner = credentialOwner();
          const toastsBefore = mocks.toast.mock.calls.length;
          const sameScope = flight.owner === curOwner && flight.machineId === curMachine;
          const key = `${flight.owner}\0${flight.machineId}`;

          if (flight.method === "GET") {
            const val = serverOn.get(key) ?? false;
            stats.getsResolved++;
            await act(async () => flight.resolve(json({ on: val, source: "machine" })));
            await flush();
            if (!sameScope) stats.staleSuppressed++;
          } else {
            if (rng.bool(0.65)) {
              stats.putsResolved++;
              serverOn.set(key, Boolean(flight.next));
              await act(async () => flight.resolve(json({ on: Boolean(flight.next), source: "machine" })));
            } else {
              stats.putsRejected++;
              await act(async () => flight.reject(new Error(`put-err-${flight.id}`)));
            }
            await flush();
            if (!mounted || !sameScope) {
              expect(mocks.toast.mock.calls.length).toBe(toastsBefore);
              if (!sameScope) stats.staleSuppressed++;
            }
          }
        }
      }

      for (const flight of flights.filter((f) => !f.settled)) {
        await act(async () => flight.resolve(json({ on: false, source: "machine" })));
        await flush();
      }
    }

    // Anti-vacuity assertions.
    expect(stats.getsResolved).toBeGreaterThan(5);
    expect(stats.putsDispatched).toBeGreaterThan(5);
    expect(stats.doubleClicksBlocked).toBeGreaterThan(2);
    expect(stats.putsResolved).toBeGreaterThan(2);
    expect(stats.putsRejected).toBeGreaterThan(1);
    expect(stats.machineSwitches).toBeGreaterThan(3);
    expect(stats.ownerSwitches).toBeGreaterThan(3);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.staleSuppressed).toBeGreaterThan(0);
  });
});
