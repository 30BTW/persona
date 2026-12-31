// @vitest-environment jsdom
// Request fencing tests for useWorkDir (Issue #51147): blocks same-tick double submits,
// isolates credential owners and machines, suppresses stale GET/PUT responses after switch/unmount,
// and exercises randomized interleavings via createPrng.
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
  onHello: () => () => {},
}));
vi.mock("../../ui/atoms", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../ui/atoms")>();
  return { ...real, toast: (...args: unknown[]) => mocks.toast(...args) };
});

import { WorkDirSetting } from "./WorkDirSetting";

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

let host: HTMLDivElement;
let root: Root;

const input = () => host.querySelector<HTMLInputElement>('input[type="text"]');
const saveBtn = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "Save");
const setInputValue = (el: HTMLInputElement, value: string) => {
  const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
};

beforeEach(async () => {
  mocks.toast.mockReset();
  await initI18n("en");
  await act(async () => setToken("wd-init"));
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

describe("useWorkDir fencing", () => {
  it("blocks same-tick double submits, isolates credential owners and machines, and suppresses stale toasts", async () => {
    interface PendingFetch {
      id: number;
      method: string;
      machineId: string;
      owner: string;
      path?: string;
      settled: boolean;
      resolve: (r: Response) => void;
      reject: (e: unknown) => void;
    }
    const reqs: PendingFetch[] = [];
    vi.stubGlobal("fetch", vi.fn((url: RequestInfo | URL, init?: RequestInit) =>
      new Promise<Response>((resolve, reject) => {
        const method = init?.method ?? "GET";
        const m = /\/machines\/([^/?]+)\/work-dir/.exec(String(url));
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        const entry: PendingFetch = {
          id: reqs.length + 1,
          method,
          machineId: m ? decodeURIComponent(m[1]) : "",
          owner: credentialOwner(),
          path: body?.path,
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

    await act(async () => setToken("wd-owner-a"));
    await act(async () => root.render(<WorkDirSetting machineID="box-a" machineName="Box A" online />));
    await flush();
    expect(reqs).toHaveLength(1);
    expect(reqs[0].method).toBe("GET");

    await act(async () => reqs[0].resolve(json({ effective: "/srv/a", pending: "", source: "default", error_code: "" })));
    await flush();
    expect(host.querySelector('[data-testid="work-dir-effective"]')?.textContent).toBe("/srv/a");

    // 1. Same-tick double click dispatches only one PUT.
    await act(async () => {
      setInputValue(input()!, "/srv/a-next");
    });
    await act(async () => {
      saveBtn()!.click();
      saveBtn()!.click();
    });
    expect(reqs.filter((r) => r.method === "PUT")).toHaveLength(1);
    expect(saveBtn()?.disabled).toBe(true);

    // 2. Switching credential owner with the SAME machineID resets state and starts a new GET.
    await act(async () => setToken("wd-owner-b"));
    await flush();
    expect(host.querySelector('[data-testid="work-dir-effective"]')).toBeNull();
    const ownerBGet = reqs.find((r) => r.method === "GET" && r.owner === credentialOwner());
    expect(ownerBGet).toBeDefined();

    // Owner A's PUT settling after owner switch must NOT leak state or toast onto Owner B.
    const ownerAPut = reqs.find((r) => r.method === "PUT")!;
    await act(async () => ownerAPut.resolve(json({ effective: "/srv/a", pending: "/srv/a-next", source: "default", error_code: "" })));
    await flush();
    expect(host.querySelector('[data-testid="work-dir-effective"]')).toBeNull();
    expect(mocks.toast).not.toHaveBeenCalled();

    // Owner B loads cleanly.
    await act(async () => ownerBGet!.resolve(json({ effective: "/srv/b", pending: "", source: "setting", error_code: "" })));
    await flush();
    expect(host.querySelector('[data-testid="work-dir-effective"]')?.textContent).toBe("/srv/b");

    // 3. Start PUT on box-a, switch to box-b, settle box-a PUT -> must NOT leak onto box-b.
    await act(async () => {
      setInputValue(input()!, "/srv/b-next");
    });
    await act(async () => {
      saveBtn()!.click();
    });
    const boxAPut = reqs[reqs.length - 1];
    expect(boxAPut.method).toBe("PUT");
    await act(async () => root.render(<WorkDirSetting machineID="box-b" machineName="Box B" online />));
    await flush();
    await act(async () => boxAPut.resolve(json({ effective: "/srv/stale", pending: "/srv/stale-next", source: "setting", error_code: "" })));
    await flush();
    expect(host.querySelector('[data-testid="work-dir-effective"]')).toBeNull();

    // 4. Resolve box-b GET, start PUT, unmount, settle -> must NOT toast after unmount.
    const boxBGet = reqs.find((r) => r.method === "GET" && r.machineId === "box-b" && !r.settled)!;
    await act(async () => boxBGet.resolve(json({ effective: "/srv/box-b", pending: "", source: "default", error_code: "" })));
    await flush();
    await act(async () => {
      setInputValue(input()!, "/srv/box-b-next");
    });
    await act(async () => {
      saveBtn()!.click();
    });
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
      path?: string;
      settled: boolean;
      resolve: (r: Response) => void;
      reject: (e: unknown) => void;
    }
    const flights: InFlight[] = [];

    vi.stubGlobal("fetch", vi.fn((url: RequestInfo | URL, init?: RequestInit) =>
      new Promise<Response>((resolve, reject) => {
        const method = (init?.method ?? "GET") as "GET" | "PUT";
        const m = /\/machines\/([^/?]+)\/work-dir/.exec(String(url));
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        const entry: InFlight = {
          id: flights.length + 1,
          method,
          owner: credentialOwner(),
          machineId: m ? decodeURIComponent(m[1]) : "",
          path: body?.path,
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
      machineSwitches: 0,
      ownerSwitches: 0,
      staleSuppressed: 0,
    };

    for (const seed of [17, 41, 73]) {
      const rng = createPrng(seed);
      flights.length = 0;
      mocks.toast.mockClear();

      let ownerIdx = 0;
      const switchOwner = async () => {
        ownerIdx++;
        await act(async () => setToken(`mbt-wd-${seed}-${ownerIdx}`));
      };

      await switchOwner();
      let curMachine = "box-a";
      let mounted = true;
      const renderCur = async () => {
        await act(async () =>
          root.render(mounted ? <WorkDirSetting machineID={curMachine} machineName={curMachine} online /> : null),
        );
      };
      await renderCur();
      await flush();

      for (let step = 0; step < 40; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (mounted && roll < 28) {
          const inp = input();
          if (inp && !inp.disabled) {
            await act(async () => {
              setInputValue(inp, `/srv/mbt/${curMachine}/${step}`);
            });
            const btn = saveBtn();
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
          }
        } else if (roll < 44) {
          curMachine = curMachine === "box-a" ? "box-b" : "box-a";
          stats.machineSwitches++;
          await renderCur();
          await flush();
        } else if (roll < 58) {
          await switchOwner();
          stats.ownerSwitches++;
          await flush();
          if (mounted) expect(host.querySelector('[data-testid="work-dir-effective"]')).toBeNull();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const sameScope = flight.owner === credentialOwner() && flight.machineId === curMachine;
          const marker = `/srv/${flight.owner}/${flight.machineId}`;
          if (flight.method === "GET") {
            stats.getsResolved++;
            await act(async () =>
              flight.resolve(json({ effective: marker, pending: "", source: "default", error_code: "" })),
            );
            await flush();
            if (mounted && sameScope) {
              expect(host.querySelector('[data-testid="work-dir-effective"]')?.textContent).toBe(marker);
            } else if (!sameScope) {
              expect(host.querySelector('[data-testid="work-dir-effective"]')?.textContent).not.toBe(marker);
              stats.staleSuppressed++;
            }
          } else {
            const nextMarker = `/srv/${flight.owner}/${flight.machineId}/next`;
            await act(async () =>
              flight.resolve(json({ effective: marker, pending: nextMarker, source: "setting", error_code: "" })),
            );
            await flush();
            if (!sameScope) {
              expect(host.querySelector('[data-testid="work-dir-effective"]')?.textContent).not.toBe(marker);
              stats.staleSuppressed++;
            }
          }
        }
      }

      for (const flight of flights.filter((f) => !f.settled)) {
        await act(async () =>
          flight.resolve(json({ effective: "/srv/end", pending: "", source: "default", error_code: "" })),
        );
        await flush();
      }
    }

    expect(stats.getsResolved).toBeGreaterThan(3);
    expect(stats.machineSwitches).toBeGreaterThan(3);
    expect(stats.ownerSwitches).toBeGreaterThan(2);
    expect(stats.staleSuppressed).toBeGreaterThan(0);
  });
});
