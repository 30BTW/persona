// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { credentialOwner, setToken } from "../../../lib/api";
import { resetManagerChoice } from "../../../lib/manager-choice";
import { setRoster } from "../../../lib/managers";
import { createPrng } from "../../../test/mbt-engine";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const toastSpy = vi.hoisted(() => vi.fn());
vi.mock("../../../ui/atoms", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../../ui/atoms")>();
  return { ...real, toast: (...args: unknown[]) => toastSpy(...args) };
});

import { InboxForwardController } from "./InboxForwardController";

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

let host: HTMLDivElement;
let root: Root;

const switchBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="inbox-forward-toggle"]');

function renderController(manager?: string) {
  return act(async () => {
    root.render(
      <InboxForwardController
        manager={manager}
        render={(enabled, busy, toggle) => (
          <button
            type="button"
            data-testid="inbox-forward-toggle"
            aria-checked={enabled}
            disabled={busy}
            onClick={() => toggle(!enabled)}
          >
            {enabled ? "on" : "off"}
          </button>
        )}
      />,
    );
  });
}

beforeEach(async () => {
  toastSpy.mockReset();
  resetManagerChoice();
  await initI18n("en");
  await act(async () => setToken("ifc-init"));
  setRoster({
    default: "assistant",
    managers: [
      { id: "assistant", name: "Main", builtin: true, online: true },
      { id: "work", name: "Work", online: true },
    ],
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  setRoster(null);
  resetManagerChoice();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("InboxForwardController fencing", () => {
  it("blocks same-tick double toggles, fences stale reads against writes, and suppresses cross-scope or unmounted toasts", async () => {
    interface PendingFetch {
      id: number;
      method: string;
      manager: string | null;
      owner: string;
      body?: { inbox_todo_forward?: boolean };
      signal?: AbortSignal | null;
      settled: boolean;
      resolve: (r: Response) => void;
      reject: (e: unknown) => void;
    }
    const fetches: PendingFetch[] = [];
    const rosterReply = {
      default: "assistant",
      managers: [
        { id: "assistant", name: "Main", builtin: true, online: true },
        { id: "work", name: "Work", online: true },
      ],
    };
    vi.stubGlobal("fetch", vi.fn((url: RequestInfo | URL, init?: RequestInit) => {
      if (String(url).includes("/managers")) {
        return Promise.resolve(json(rosterReply));
      }
      return new Promise<Response>((resolve, reject) => {
        const method = init?.method ?? "GET";
        const manager = new Headers(init?.headers).get("X-Persona-Manager");
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        const entry: PendingFetch = {
          id: fetches.length + 1,
          method,
          manager,
          owner: credentialOwner(),
          body,
          signal: init?.signal,
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        init?.signal?.addEventListener("abort", () => {
          if (!entry.settled) entry.reject(new DOMException("aborted", "AbortError"));
        }, { once: true });
        fetches.push(entry);
      });
    }));

    await act(async () => setToken("ifc-owner-a"));
    await renderController("assistant");
    await flush();
    expect(fetches).toHaveLength(1);
    expect(fetches[0].method).toBe("GET");

    await act(async () => fetches[0].resolve(json({ inbox_todo_forward: false })));
    await flush();
    expect(switchBtn()?.getAttribute("aria-checked")).toBe("false");

    // 1. Same-tick double click must send only ONE PUT.
    await act(async () => {
      switchBtn()!.click();
      switchBtn()!.click();
    });
    expect(fetches.filter((f) => f.method === "PUT")).toHaveLength(1);
    expect(switchBtn()?.disabled).toBe(true);

    // 2. Switching manager mid-PUT remounts cleanly; old PUT rejecting must not toast.
    await renderController("work");
    await flush();
    const put1 = fetches.find((f) => f.method === "PUT")!;
    await act(async () => put1.reject(new Error("old-manager-boom")));
    await flush();
    expect(toastSpy).not.toHaveBeenCalled();

    // 3. Load work manager -> routing change starts a second GET; older GET resolving after newer GET must be ignored!
    const workGet1 = fetches.find((f) => f.method === "GET" && f.manager === "work")!;
    await act(async () => workGet1.resolve(json({ inbox_todo_forward: false })));
    await flush();
    expect(switchBtn()?.getAttribute("aria-checked")).toBe("false");

    // Trigger routing update (e.g. installing toggles) -> spawns a fresh GET on the same ForwardingState instance.
    await act(async () => {
      setRoster({
        default: "assistant",
        managers: [
          { id: "assistant", name: "Main", builtin: true, online: true },
          { id: "work", name: "Work", online: true, installing: "upgrading" },
        ],
      });
    });
    await flush();
    const routingGet = fetches[fetches.length - 1];
    expect(routingGet.method).toBe("GET");

    // User clicks toggle while routing GET is in flight -> PUT supersedes routing GET!
    await act(async () => switchBtn()!.click());
    const workPut = fetches[fetches.length - 1];
    expect(workPut.method).toBe("PUT");
    expect(workPut.body).toEqual({ inbox_todo_forward: true });

    // Resolve workPut -> enabled becomes true.
    await act(async () => workPut.resolve(json({ inbox_todo_forward: true })));
    await flush();
    expect(switchBtn()?.getAttribute("aria-checked")).toBe("true");

    // Even if an earlier GET somehow resolves late with false, enabled MUST stay true.
    if (!routingGet.settled) {
      await act(async () => routingGet.resolve(json({ inbox_todo_forward: false })));
      await flush();
    }
    expect(switchBtn()?.getAttribute("aria-checked")).toBe("true");

    // 4. Switching credential owner while PUT is in flight suppresses error toast.
    await act(async () => switchBtn()!.click());
    const put2 = fetches[fetches.length - 1];
    expect(put2.method).toBe("PUT");
    await act(async () => setToken("ifc-owner-b"));
    await flush();
    await act(async () => put2.reject(new Error("cross-owner-fail")));
    await flush();
    expect(toastSpy).not.toHaveBeenCalled();

    // 5. Unmounting while PUT is in flight suppresses error toast.
    const ownerBGet = fetches.find((f) => f.method === "GET" && f.owner === credentialOwner())!;
    await act(async () => ownerBGet.resolve(json({ inbox_todo_forward: true })));
    await flush();
    await act(async () => switchBtn()!.click());
    const put3 = fetches[fetches.length - 1];
    expect(put3.method).toBe("PUT");
    await act(async () => root.render(null));
    await act(async () => put3.reject(new Error("unmounted-fail")));
    await flush();
    expect(toastSpy).not.toHaveBeenCalled();
  });

  it("preserves read/write fencing across seeded random interleavings (MBT)", async () => {
    interface InFlight {
      id: number;
      method: "GET" | "PUT";
      owner: string;
      manager: string;
      next?: boolean;
      settled: boolean;
      resolve: (r: Response) => void;
      reject: (e: unknown) => void;
    }
    const flights: InFlight[] = [];
    const serverEnabled = new Map<string, boolean>();
    let currentRosterBody: {
      default: string;
      managers: { id: string; name: string; builtin?: boolean; online: boolean; installing?: string }[];
    } = {
      default: "assistant",
      managers: [
        { id: "assistant", name: "Main", builtin: true, online: true },
        { id: "work", name: "Work", online: true },
      ],
    };

    vi.stubGlobal("fetch", vi.fn((url: RequestInfo | URL, init?: RequestInit) => {
      if (String(url).includes("/managers")) {
        return Promise.resolve(json(currentRosterBody));
      }
      return new Promise<Response>((resolve, reject) => {
        const method = (init?.method ?? "GET") as "GET" | "PUT";
        const manager = new Headers(init?.headers).get("X-Persona-Manager") ?? "assistant";
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        const entry: InFlight = {
          id: flights.length + 1,
          method,
          owner: credentialOwner(),
          manager,
          next: body?.inbox_todo_forward,
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        init?.signal?.addEventListener("abort", () => {
          if (!entry.settled) entry.reject(new DOMException("aborted", "AbortError"));
        }, { once: true });
        flights.push(entry);
      });
    }));

    const stats = {
      getsResolved: 0,
      putsDispatched: 0,
      doubleClicksBlocked: 0,
      putsResolved: 0,
      putsRejected: 0,
      managerSwitches: 0,
      ownerSwitches: 0,
      routingChanges: 0,
      unmounts: 0,
      staleSuppressed: 0,
    };

    for (const seed of [17, 43, 67, 97]) {
      const rng = createPrng(seed);
      flights.length = 0;
      serverEnabled.clear();
      toastSpy.mockClear();

      let ownerIdx = 0;
      let curManager = "assistant";
      let installing = false;
      let mounted = true;

      const scopeKeyOf = (o: string, m: string) => `${o}\0${m}`;
      const applyRoster = () => {
        currentRosterBody = {
          default: "assistant",
          managers: [
            { id: "assistant", name: "Main", builtin: true, online: true, ...(installing ? { installing: "upgrading" } : {}) },
            { id: "work", name: "Work", online: true, ...(installing ? { installing: "upgrading" } : {}) },
          ],
        };
        setRoster(currentRosterBody);
      };

      const switchOwner = async () => {
        ownerIdx++;
        await act(async () => {
          setToken(`mbt-ifc-${seed}-${ownerIdx}`);
          applyRoster();
        });
      };

      await switchOwner();
      await renderController(curManager);
      await flush();

      for (let step = 0; step < 50; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (mounted && roll < 26) {
          const btn = switchBtn();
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
        } else if (roll < 38) {
          curManager = curManager === "assistant" ? "work" : "assistant";
          stats.managerSwitches++;
          if (mounted) await renderController(curManager);
          await flush();
        } else if (roll < 50) {
          await switchOwner();
          stats.ownerSwitches++;
          await flush();
        } else if (roll < 60) {
          installing = !installing;
          await act(async () => applyRoster());
          stats.routingChanges++;
          await flush();
        } else if (roll < 70) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          if (mounted) await renderController(curManager);
          else await act(async () => root.render(null));
          await flush();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const curOwner = credentialOwner();
          const toastsBefore = toastSpy.mock.calls.length;
          const sameScope = flight.owner === curOwner && flight.manager === curManager;
          const k = scopeKeyOf(flight.owner, flight.manager);

          if (flight.method === "GET") {
            const val = serverEnabled.get(k) ?? false;
            stats.getsResolved++;
            await act(async () => flight.resolve(json({ inbox_todo_forward: val })));
            await flush();
            if (!sameScope) stats.staleSuppressed++;
          } else {
            if (rng.bool(0.65)) {
              stats.putsResolved++;
              serverEnabled.set(k, Boolean(flight.next));
              await act(async () => flight.resolve(json({ inbox_todo_forward: Boolean(flight.next) })));
            } else {
              stats.putsRejected++;
              await act(async () => flight.reject(new Error(`put-err-${flight.id}`)));
            }
            await flush();
            if (!mounted || !sameScope) {
              expect(toastSpy.mock.calls.length).toBe(toastsBefore);
              if (!sameScope) stats.staleSuppressed++;
            }
          }
        }
      }

      for (const flight of flights.filter((f) => !f.settled)) {
        await act(async () => flight.resolve(json({ inbox_todo_forward: false })));
        await flush();
      }
    }

    // Anti-vacuity assertions.
    expect(stats.getsResolved).toBeGreaterThan(5);
    expect(stats.putsDispatched).toBeGreaterThan(5);
    expect(stats.doubleClicksBlocked).toBeGreaterThan(2);
    expect(stats.putsResolved).toBeGreaterThan(2);
    expect(stats.putsRejected).toBeGreaterThan(1);
    expect(stats.managerSwitches).toBeGreaterThan(3);
    expect(stats.ownerSwitches).toBeGreaterThan(3);
    expect(stats.routingChanges).toBeGreaterThan(3);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.staleSuppressed).toBeGreaterThan(0);
  });
});
