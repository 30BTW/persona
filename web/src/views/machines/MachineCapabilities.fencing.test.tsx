// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";

interface Deferred<T = unknown> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T = unknown>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

interface Flight {
  id: number;
  mid: string;
  owner: string;
  signal?: AbortSignal;
  gate: Deferred<{ launchers: { name: string; agent?: string }[] }>;
  settled: boolean;
}

const mockHub = vi.hoisted(() => ({
  onRequest: null as ((path: string, init?: { signal?: AbortSignal }) => Promise<unknown>) | null,
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: vi.fn((path: string, init?: { signal?: AbortSignal }) => {
      if (mockHub.onRequest) return mockHub.onRequest(path, init);
      return Promise.resolve({ launchers: [] });
    }),
  };
});

vi.mock("../../lib/machine-diagnosis", () => ({
  onToolsChange: () => () => {},
  requestTools: () => {},
  toolsOf: () => undefined,
}));

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  g.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
  g.matchMedia ??= (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} });
});

import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { Machine } from "../../lib/types";
import { MachineCapabilities, resetCapabilityCache } from "./MachineCapabilities";

const makeMachine = (id: string, online = true): Machine => ({
  id,
  name: `Box ${id}`,
  online,
  os: "linux",
  system: { cores: 4, memory: 8 * 1024 * 1024 * 1024 },
});

const flush = async (ticks = 4) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
};

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken("tok-init", "id-init");
  resetCapabilityCache();
  mockHub.onRequest = null;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  mockHub.onRequest = null;
  resetCapabilityCache();
});

describe("MachineCapabilities credential-owner fencing and pool isolation", () => {
  it("evicts cached launchers and fences in-flight responses when credential owner switches", async () => {
    const flights: Flight[] = [];
    let seq = 0;
    mockHub.onRequest = (path, init) => {
      const m = path.match(/^\/machines\/([^/]+)\/launchers$/);
      if (!m) throw new Error(`unexpected path: ${path}`);
      const gate = deferred<{ launchers: { name: string; agent?: string }[] }>();
      flights.push({ id: ++seq, mid: decodeURIComponent(m[1]), owner: credentialOwner(), signal: init?.signal, gate, settled: false });
      return gate.promise;
    };

    const machines = [makeMachine("m1")];
    act(() => root.render(<MachineCapabilities machines={machines} metrics={null} launcherIssues={() => 0} onAlert={() => {}} />));
    await flush();
    expect(flights).toHaveLength(1);
    const ownerA = flights[0].owner;

    // Resolve Hub A's launchers and verify it renders.
    await act(async () => {
      flights[0].settled = true;
      flights[0].gate.resolve({ launchers: [{ name: "hubA-entry", agent: "claude" }] });
    });
    await flush();
    expect(host.textContent).toContain("hubA-entry");

    // Start a second online machine on Hub A that stays in flight across hub switch.
    const twoMachines = [makeMachine("m1"), makeMachine("m2")];
    act(() => root.render(<MachineCapabilities machines={twoMachines} metrics={null} launcherIssues={() => 0} onAlert={() => {}} />));
    await flush();
    const m2HubA = flights.find((f) => f.mid === "m2" && f.owner === ownerA);
    expect(m2HubA).toBeTruthy();

    // Switch credential owner to Hub B.
    await act(async () => {
      setToken("tok-b", "id-b");
    });
    await flush();
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);

    // Hub A's cached entry must be evicted immediately and in-flight Hub A request aborted.
    expect(host.textContent).not.toContain("hubA-entry");
    expect(m2HubA!.signal?.aborted).toBe(true);

    // Hub B must issue fresh requests for both m1 and m2.
    const hubBFlights = flights.filter((f) => f.owner === ownerB);
    expect(hubBFlights.map((f) => f.mid).sort()).toEqual(["m1", "m2"]);

    // Late resolution of Hub A's m2 must NOT leak into Hub B's DOM or cache.
    await act(async () => {
      m2HubA!.settled = true;
      m2HubA!.gate.resolve({ launchers: [{ name: "stale-hubA-m2", agent: "codex" }] });
    });
    await flush();
    expect(host.textContent).not.toContain("stale-hubA-m2");

    // Resolving Hub B's flights populates Hub B's entries cleanly.
    await act(async () => {
      for (const f of hubBFlights) {
        f.settled = true;
        f.gate.resolve({ launchers: [{ name: `hubB-${f.mid}`, agent: "claude" }] });
      }
    });
    await flush();
    expect(host.textContent).toContain("hubB-m1");
    expect(host.textContent).toContain("hubB-m2");
    expect(host.textContent).not.toContain("hubA-entry");
  });

  it("drops queued old-owner machines and preserves the 3-request concurrency cap after stale settlements", async () => {
    const flights: Flight[] = [];
    let seq = 0;
    mockHub.onRequest = (path, init) => {
      const m = path.match(/^\/machines\/([^/]+)\/launchers$/);
      if (!m) throw new Error(`unexpected path: ${path}`);
      const gate = deferred<{ launchers: { name: string; agent?: string }[] }>();
      flights.push({ id: ++seq, mid: decodeURIComponent(m[1]), owner: credentialOwner(), signal: init?.signal, gate, settled: false });
      return gate.promise;
    };

    const hubAMachines = [makeMachine("a1"), makeMachine("a2"), makeMachine("a3"), makeMachine("a4"), makeMachine("a5")];
    act(() => root.render(<MachineCapabilities machines={hubAMachines} metrics={null} launcherIssues={() => 0} onAlert={() => {}} />));
    await flush();
    const ownerA = credentialOwner();
    // Only 3 concurrent requests should have launched; a4 and a5 remain queued.
    expect(flights.filter((f) => f.owner === ownerA)).toHaveLength(3);

    // Switch to Hub B with a different set of 5 machines.
    const hubBMachines = [makeMachine("b1"), makeMachine("b2"), makeMachine("b3"), makeMachine("b4"), makeMachine("b5")];
    await act(async () => {
      setToken("tok-pool-b", "id-pool-b");
      root.render(<MachineCapabilities machines={hubBMachines} metrics={null} launcherIssues={() => 0} onAlert={() => {}} />);
    });
    await flush();
    const ownerB = credentialOwner();

    // Hub A's queued a4/a5 must never be dispatched under Hub B.
    expect(flights.filter((f) => f.owner === ownerB && f.mid.startsWith("a"))).toHaveLength(0);
    // Hub B starts with at most 3 concurrent requests.
    expect(flights.filter((f) => f.owner === ownerB && !f.settled)).toHaveLength(3);

    // Settling all 3 stale Hub A requests must NOT drive launchersRunning negative or open >3 Hub B slots.
    await act(async () => {
      for (const f of flights.filter((x) => x.owner === ownerA && !x.settled)) {
        f.settled = true;
        f.gate.resolve({ launchers: [{ name: `stale-${f.mid}`, agent: "claude" }] });
      }
    });
    await flush();
    expect(flights.filter((f) => f.owner === ownerB && !f.settled)).toHaveLength(3);
    expect(host.textContent).not.toContain("stale-");

    // Completing one Hub B request opens exactly one slot for b4.
    const firstB = flights.find((f) => f.owner === ownerB && !f.settled)!;
    await act(async () => {
      firstB.settled = true;
      firstB.gate.resolve({ launchers: [{ name: `live-${firstB.mid}`, agent: "claude" }] });
    });
    await flush();
    expect(flights.filter((f) => f.owner === ownerB && !f.settled)).toHaveLength(3);
    expect(flights.filter((f) => f.owner === ownerB)).toHaveLength(4);
    expect(host.textContent).toContain(`live-${firstB.mid}`);
  });

  it("holds owner isolation and concurrency bounds across seeded random interleavings (MBT)", async () => {
    const seeds = [11, 29, 47, 73, 101, 137];
    let ownerSwitches = 0;
    let currentSettled = 0;
    let staleSettled = 0;
    let abortedCount = 0;
    let cacheResets = 0;

    for (const seed of seeds) {
      const prng = createPrng(seed);
      const flights: Flight[] = [];
      let seq = 0;
      let tokenIdx = 0;

      mockHub.onRequest = (path, init) => {
        const m = path.match(/^\/machines\/([^/]+)\/launchers$/);
        if (!m) throw new Error(`unexpected path: ${path}`);
        const gate = deferred<{ launchers: { name: string; agent?: string }[] }>();
        flights.push({ id: ++seq, mid: decodeURIComponent(m[1]), owner: credentialOwner(), signal: init?.signal, gate, settled: false });
        return gate.promise;
      };

      const machinePool = ["m1", "m2", "m3", "m4", "m5"];
      let activeMachines = [makeMachine("m1"), makeMachine("m2"), makeMachine("m3"), makeMachine("m4")];

      await act(async () => {
        setToken(`tok-s${seed}-${++tokenIdx}`, `id-s${seed}-${tokenIdx}`);
        resetCapabilityCache();
        root.render(<MachineCapabilities machines={activeMachines} metrics={null} launcherIssues={() => 0} onAlert={() => {}} />);
      });
      await flush(3);

      for (let step = 0; step < 45; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = prng.next();

        if (pending.length > 0 && roll < 0.5) {
          const f = prng.pick(pending);
          f.settled = true;
          const wasCurrent = f.owner === credentialOwner() && !f.signal?.aborted;
          if (f.signal?.aborted) abortedCount += 1;
          await act(async () => {
            if (prng.bool(0.15)) {
              f.gate.reject(new Error("transient failure"));
            } else {
              f.gate.resolve({ launchers: [{ name: `L_${f.owner}_${f.mid}#`, agent: "claude" }] });
            }
          });
          await flush(3);
          if (wasCurrent) currentSettled += 1;
          else staleSettled += 1;
        } else if (roll < 0.72) {
          ownerSwitches += 1;
          await act(async () => {
            setToken(`tok-s${seed}-${++tokenIdx}`, `id-s${seed}-${tokenIdx}`);
          });
          await flush(3);
        } else if (roll < 0.88) {
          const subset = machinePool.filter(() => prng.bool(0.75));
          activeMachines = (subset.length ? subset : ["m1"]).map((id) => makeMachine(id, prng.bool(0.85)));
          await act(async () => {
            root.render(<MachineCapabilities machines={activeMachines} metrics={null} launcherIssues={() => 0} onAlert={() => {}} />);
          });
          await flush(3);
        } else {
          cacheResets += 1;
          await act(async () => {
            resetCapabilityCache();
            root.render(<MachineCapabilities machines={[...activeMachines]} metrics={null} launcherIssues={() => 0} onAlert={() => {}} />);
          });
          await flush(3);
        }

        // Invariant 1: every rendered launcher marker must belong to the active credential owner.
        const activeOwner = credentialOwner();
        const text = host.textContent ?? "";
        for (const match of text.matchAll(/L_(credential-\d+)_(m\d+)#/g)) {
          expect(match[1]).toBe(activeOwner);
        }

        // Invariant 2: live non-aborted requests for the current owner never exceed the 3-slot pool.
        const liveForCurrent = flights.filter((f) => !f.settled && !f.signal?.aborted && f.owner === activeOwner);
        expect(liveForCurrent.length).toBeLessThanOrEqual(3);
      }

      act(() => root.unmount());
      for (const f of flights) {
        if (!f.settled) {
          f.settled = true;
          f.gate.reject(new Error("cleanup"));
        }
      }
      await flush(2);
      root = createRoot(host);
    }

    // Anti-vacuity assertions.
    expect(ownerSwitches).toBeGreaterThanOrEqual(20);
    expect(currentSettled).toBeGreaterThanOrEqual(20);
    expect(staleSettled).toBeGreaterThanOrEqual(15);
    expect(abortedCount).toBeGreaterThanOrEqual(15);
    expect(cacheResets).toBeGreaterThanOrEqual(10);
  });
});
