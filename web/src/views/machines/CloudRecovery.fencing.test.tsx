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

const mocks = vi.hoisted(() => ({
  api: vi.fn(),
  runCloudAction: vi.fn(),
  reloadCloud: vi.fn(() => Promise.resolve()),
  refreshMachines: vi.fn(() => Promise.resolve()),
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (...args: unknown[]) => mocks.api(...args),
  };
});

vi.mock("../../lib/cloud-hosts", async (orig) => {
  const real = await orig<typeof import("../../lib/cloud-hosts")>();
  return {
    ...real,
    runCloudAction: (...args: unknown[]) => mocks.runCloudAction(...args),
    reloadCloud: () => mocks.reloadCloud(),
    useCloudStore: () => ({ providers: [], bindings: [] }),
  };
});

vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return {
    ...real,
    refresh: () => mocks.refreshMachines(),
  };
});

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
});

import { initI18n } from "../../i18n";
import { ApiError, credentialOwner, setToken } from "../../lib/api";
import { cloudAccountID, cloudInstanceID, cloudMachineID, cloudProviderID, type CloudInstanceState, type CloudMachine } from "../../lib/extension-wire";
import { useCloudRecovery, type Recovery } from "./CloudRecovery";

const makeCm = (mid: string, state: CloudInstanceState = "stopped"): CloudMachine => ({
  bound: true,
  host: {
    extension: "example-cloud",
    provider: cloudProviderID("main"),
    provider_name: "Example Cloud",
    vendor: "examplecloud",
    machine_id: cloudMachineID(mid),
    instance: {
      account: cloudAccountID("team"),
      id: cloudInstanceID(`i-${mid}`),
      display_name: mid,
      state,
      region: "region-a",
      zone: "region-a-1",
    },
    actions: [{ action: "start", safety: "confirm" }],
  },
});

const flush = async (ticks = 4) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

let latest: Recovery;
function Harness(props: {
  mid: string;
  online: boolean;
  cm: CloudMachine | null;
  read: (refresh?: boolean) => Promise<void>;
  onStarted: (next: (now: CloudMachine) => CloudMachine) => void;
}) {
  latest = useCloudRecovery(props);
  return (
    <div
      data-testid="state"
      data-attempt={latest.attempt ? `${latest.attempt.kind}:${latest.attempt.state}` : "none"}
      data-error={latest.attempt && "failure" in latest.attempt ? (latest.attempt.failure?.error ?? "") : ""}
      data-checking={String(latest.checking)}
      data-followed={String(latest.followed)}
    />
  );
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken("tok-a", "id-a");
  mocks.api.mockReset();
  mocks.runCloudAction.mockReset();
  mocks.reloadCloud.mockReset();
  mocks.reloadCloud.mockImplementation(() => Promise.resolve());
  mocks.refreshMachines.mockReset();
  mocks.refreshMachines.mockImplementation(() => Promise.resolve());
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
});

describe("useCloudRecovery scope, owner, and single-flight fencing", () => {
  it("prevents duplicate starts and fences stale start settlements across machine and credential-owner switches", async () => {
    const startM1 = deferred<{ host?: CloudMachine["host"]; recovery?: CloudMachine["recovery"] }>();
    const startM2 = deferred<{ host?: CloudMachine["host"]; recovery?: CloudMachine["recovery"] }>();
    mocks.runCloudAction
      .mockImplementationOnce(() => startM1.promise)
      .mockImplementationOnce(() => startM2.promise);

    const startedTargets: string[] = [];
    let currentMid = "m1";
    const read = vi.fn(() => Promise.resolve());
    const onStarted = vi.fn(() => { startedTargets.push(`${credentialOwner()}:${currentMid}`); });

    const renderView = (mid: string) => {
      currentMid = mid;
      act(() => {
        root.render(<Harness mid={mid} online={false} cm={makeCm(mid, "stopped")} read={read} onStarted={onStarted} />);
      });
    };

    renderView("m1");
    await flush();

    // Synchronous double press must dispatch only one runCloudAction.
    await act(async () => {
      void latest.press();
      void latest.press();
    });
    expect(mocks.runCloudAction).toHaveBeenCalledTimes(1);
    expect(latest.attempt).toEqual({ kind: "start", state: "asking" });

    // Switch to m2 while m1's start is still in flight.
    renderView("m2");
    await flush();
    expect(latest.attempt).toBeNull();
    expect(latest.followed).toBe(false);

    // Resolving m1's start must NOT mutate m2 or invoke onStarted.
    await act(async () => {
      startM1.resolve({ recovery: { phase: "starting", started_at: "2026-12-28T00:00:00Z" } });
    });
    await flush();
    expect(startedTargets).toEqual([]);
    expect(latest.attempt).toBeNull();

    // Start m2 under Hub A, then switch credential owner to Hub B before it resolves.
    await act(async () => {
      void latest.press();
    });
    expect(mocks.runCloudAction).toHaveBeenCalledTimes(2);
    expect(latest.attempt).toEqual({ kind: "start", state: "asking" });

    await act(async () => {
      setToken("tok-b", "id-b");
    });
    await flush();
    expect(latest.attempt).toBeNull();

    await act(async () => {
      startM2.resolve({ recovery: { phase: "starting", started_at: "2026-12-28T00:00:00Z" } });
    });
    await flush();
    expect(startedTargets).toEqual([]);
    expect(mocks.reloadCloud).not.toHaveBeenCalled();
  });

  it("resets reconnect promise, cancels lost-answer retry loop, and blocks duplicate/stale reconnects across scope switches", async () => {
    vi.useFakeTimers();
    const read = vi.fn(() => Promise.resolve());
    const onStarted = vi.fn();

    // 1) Start m1 and have it fail with a lost-answer network error, entering the LOST_LOOKS retry loop.
    const startErr = deferred<never>();
    mocks.runCloudAction.mockImplementationOnce(() => startErr.promise);
    act(() => {
      root.render(<Harness mid="m1" online={false} cm={makeCm("m1", "stopped")} read={read} onStarted={onStarted} />);
    });
    await flush();

    await act(async () => {
      void latest.press();
    });
    await act(async () => {
      startErr.reject(new TypeError("Failed to fetch"));
    });
    await flush();
    expect(read).toHaveBeenCalledTimes(1);

    // Switch to m2 while m1 is sleeping inside the LOST_LOOKS loop.
    act(() => {
      root.render(<Harness mid="m2" online={false} cm={makeCm("m2", "running")} read={read} onStarted={onStarted} />);
    });
    await flush();

    // Advancing past all 5 LOST_LOOK_MS sleeps must NOT trigger extra reads or set m1's failure on m2,
    // and must NOT auto-fire POST /machines/m2/reconnect from m1's promise ref!
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_000);
    });
    await flush();
    expect(read).toHaveBeenCalledTimes(1);
    expect(latest.attempt).toBeNull();
    expect(mocks.api).not.toHaveBeenCalled();

    // 2) Rapid double connect() on m2 sends only one POST; switching to m3 before rejection fences stale error.
    const reconn = deferred<unknown>();
    mocks.api.mockImplementationOnce(() => reconn.promise);
    await act(async () => {
      void latest.connect();
      void latest.connect();
    });
    expect(mocks.api).toHaveBeenCalledTimes(1);
    expect(latest.attempt).toEqual({ kind: "reconnect", state: "waiting" });

    act(() => {
      root.render(<Harness mid="m3" online={false} cm={makeCm("m3", "running")} read={read} onStarted={onStarted} />);
    });
    await flush();
    expect(latest.attempt).toBeNull();

    await act(async () => {
      reconn.reject(new ApiError(500, "m2-reconnect-boom", { error: "m2-reconnect-boom" }));
    });
    await flush();
    expect(latest.attempt).toBeNull();
  });

  it("maintains scope isolation and single-flight invariants across seeded random interleavings (MBT)", async () => {
    const seeds = [5, 19, 41, 67, 97, 131];
    let midSwitches = 0;
    let ownerSwitches = 0;
    let duplicateClicksBlocked = 0;
    let currentSettled = 0;
    let staleSettled = 0;

    interface Flight {
      kind: "start" | "reconnect" | "read";
      owner: string;
      mid: string;
      gate: Deferred<unknown>;
      settled: boolean;
    }

    for (const seed of seeds) {
      const prng = createPrng(seed);
      const flights: Flight[] = [];
      let tokSeq = 0;
      let mid = "m1";
      let state: CloudInstanceState = "stopped";
      let online = false;

      mocks.runCloudAction.mockImplementation((reqMid: string) => {
        const gate = deferred<unknown>();
        flights.push({ kind: "start", owner: credentialOwner(), mid: reqMid, gate, settled: false });
        return gate.promise;
      });
      mocks.api.mockImplementation((path: string) => {
        const m = path.match(/^\/machines\/([^/]+)\/reconnect$/);
        const reqMid = m ? decodeURIComponent(m[1]) : mid;
        const gate = deferred<unknown>();
        flights.push({ kind: "reconnect", owner: credentialOwner(), mid: reqMid, gate, settled: false });
        return gate.promise;
      });
      const read = (): Promise<void> => {
        const gate = deferred<unknown>();
        flights.push({ kind: "read", owner: credentialOwner(), mid, gate, settled: false });
        return gate.promise.then(() => undefined);
      };
      const onStarted = () => {
        // Every onStarted must fire only for the currently active (owner, mid).
        const lastStart = [...flights].reverse().find((f) => f.kind === "start" && f.settled);
        expect(lastStart).toBeTruthy();
        expect(lastStart!.owner).toBe(credentialOwner());
        expect(lastStart!.mid).toBe(mid);
      };

      const renderCurrent = () => {
        act(() => {
          root.render(<Harness mid={mid} online={online} cm={makeCm(mid, state)} read={read} onStarted={onStarted} />);
        });
      };

      await act(async () => {
        setToken(`tok-mbt-${seed}-${++tokSeq}`, `id-mbt-${seed}-${tokSeq}`);
      });
      renderCurrent();
      await flush(3);

      for (let step = 0; step < 45; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = prng.next();

        if (pending.length > 0 && roll < 0.45) {
          const f = prng.pick(pending);
          f.settled = true;
          const isCurrent = f.owner === credentialOwner() && f.mid === mid;
          await act(async () => {
            if (f.kind === "read") {
              f.gate.resolve(undefined);
            } else if (prng.bool(0.45)) {
              const tag = `ERR_${f.owner}_${f.mid}#`;
              f.gate.reject(new ApiError(500, tag, { error: tag }));
            } else if (f.kind === "start") {
              f.gate.resolve({ recovery: { phase: "starting", started_at: "2026-12-28T00:00:00Z" } });
            } else {
              f.gate.resolve({ ok: true });
            }
          });
          await flush(3);
          if (isCurrent) currentSettled += 1;
          else staleSettled += 1;
        } else if (roll < 0.68) {
          const beforeCount = flights.length;
          await act(async () => {
            if (prng.bool(0.5)) {
              void latest.press();
              void latest.press();
            } else {
              void latest.connect();
              void latest.connect();
            }
          });
          const added = flights.length - beforeCount;
          expect(added).toBeLessThanOrEqual(1);
          if (added === 1) duplicateClicksBlocked += 1;
          await flush(2);
        } else if (roll < 0.82) {
          mid = mid === "m1" ? "m2" : "m1";
          state = prng.pick(["stopped", "running"] as const);
          online = false;
          midSwitches += 1;
          renderCurrent();
          await flush(2);
        } else {
          ownerSwitches += 1;
          await act(async () => {
            setToken(`tok-mbt-${seed}-${++tokSeq}`, `id-mbt-${seed}-${tokSeq}`);
          });
          await flush(2);
        }

        // Invariant: any rendered error marker must belong to the active (owner, mid).
        const err = latest.attempt && "failure" in latest.attempt ? (latest.attempt.failure?.error ?? "") : "";
        for (const match of err.matchAll(/ERR_(credential-\d+)_(m\d+)#/g)) {
          expect(match[1]).toBe(credentialOwner());
          expect(match[2]).toBe(mid);
        }
      }

      act(() => root.unmount());
      for (const f of flights) {
        if (!f.settled) {
          f.settled = true;
          f.gate.resolve(undefined);
        }
      }
      await flush(2);
      root = createRoot(host);
    }

    // Anti-vacuity assertions.
    expect(midSwitches).toBeGreaterThanOrEqual(15);
    expect(ownerSwitches).toBeGreaterThanOrEqual(15);
    expect(duplicateClicksBlocked).toBeGreaterThanOrEqual(15);
    expect(currentSettled).toBeGreaterThanOrEqual(15);
    expect(staleSettled).toBeGreaterThanOrEqual(15);
  });
});
