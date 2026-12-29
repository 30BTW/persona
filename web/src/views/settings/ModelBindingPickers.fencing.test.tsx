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
  providerModels: vi.fn(),
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (...args: unknown[]) => mocks.api(...args),
  };
});

vi.mock("../../lib/launcher-models", async (orig) => {
  const real = await orig<typeof import("../../lib/launcher-models")>();
  return {
    ...real,
    providerModels: (...args: unknown[]) => mocks.providerModels(...args),
  };
});

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
});

import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { ModelProvider } from "../../lib/model-config";
import type { ProviderModel } from "../../lib/providers";
import { useDiscoveredApiModels, useLauncherModels } from "./ModelBindingPickers";

const flush = async (ticks = 4) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

let latestLauncher: ReturnType<typeof useLauncherModels>;
let latestApi: ReturnType<typeof useDiscoveredApiModels>;

function Harness({ providerId, apiProvider, manager, machine }: {
  providerId: string;
  apiProvider?: ModelProvider;
  manager?: string;
  machine?: string;
}) {
  latestLauncher = useLauncherModels(providerId, { manager, machine });
  latestApi = useDiscoveredApiModels(apiProvider, manager);
  const launcherIds = latestLauncher.list.status === "ready" ? (latestLauncher.list.list?.models.map((m) => m.id).join(",") ?? "") : "";
  const apiIds = latestApi.models.map((m) => m.id).join(",");
  return <div data-testid="probe">{`L:${latestLauncher.list.status}:${launcherIds}|A:${latestApi.listing}:${apiIds}:${latestApi.error}`}</div>;
}

const makeApiProvider = (id: string, saved: ProviderModel[] = []): ModelProvider => ({
  id: `launcher.${id}`,
  name: id,
  kind: "api",
  api: "responses",
  models: saved,
});

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken("tok-a", "id-a");
  mocks.api.mockReset();
  mocks.providerModels.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("ModelBindingPickers credential-owner and target fencing", () => {
  it("evicts and fences useLauncherModels across credential-owner switches", async () => {
    const reqA = deferred<{ models: { id: string; name: string }[]; machine: string }>();
    const reqB = deferred<{ models: { id: string; name: string }[]; machine: string }>();
    const signals: (AbortSignal | undefined)[] = [];

    mocks.providerModels
      .mockImplementationOnce((_pid: string, opts?: { signal?: AbortSignal }) => {
        signals.push(opts?.signal);
        return reqA.promise;
      })
      .mockImplementationOnce((_pid: string, opts?: { signal?: AbortSignal }) => {
        signals.push(opts?.signal);
        return reqB.promise;
      });

    act(() => root.render(<Harness providerId="launcher.claude" manager="mgr-1" />));
    await flush();
    expect(mocks.providerModels).toHaveBeenCalledTimes(1);

    // Switch credential owner while Hub A's request is still in flight.
    await act(async () => {
      setToken("tok-b", "id-b");
    });
    await flush();
    expect(signals[0]?.aborted).toBe(true);
    expect(mocks.providerModels).toHaveBeenCalledTimes(2);
    expect(latestLauncher.list.status).toBe("loading");

    // Late resolution from Hub A must NOT populate Hub B's launcher models.
    await act(async () => {
      reqA.resolve({ models: [{ id: "hubA-model", name: "Hub A" }], machine: "mac-a" });
    });
    await flush();
    expect(latestLauncher.list.status).toBe("loading");
    expect(host.textContent).not.toContain("hubA-model");

    // Hub B resolution renders cleanly, then switching again evicts Hub B's ready list synchronously.
    await act(async () => {
      reqB.resolve({ models: [{ id: "hubB-model", name: "Hub B" }], machine: "mac-b" });
    });
    await flush();
    expect(latestLauncher.list.status).toBe("ready");
    expect(host.textContent).toContain("hubB-model");

    const reqC = deferred<{ models: { id: string; name: string }[]; machine: string }>();
    mocks.providerModels.mockImplementationOnce(() => reqC.promise);
    await act(async () => {
      setToken("tok-c", "id-c");
    });
    expect(latestLauncher.list.status).toBe("loading");
    expect(host.textContent).not.toContain("hubB-model");
  });

  it("synchronously isolates useDiscoveredApiModels across provider and credential-owner switches", async () => {
    const discA = deferred<{ models: ProviderModel[]; error?: string }>();
    const discB = deferred<{ models: ProviderModel[]; error?: string }>();
    const authChecks: Array<() => boolean> = [];
    const signals: (AbortSignal | undefined)[] = [];

    mocks.api
      .mockImplementationOnce((_path: string, init?: { signal?: AbortSignal; isAuthContextCurrent?: () => boolean }) => {
        signals.push(init?.signal);
        if (init?.isAuthContextCurrent) authChecks.push(init.isAuthContextCurrent);
        return discA.promise;
      })
      .mockImplementationOnce((_path: string, init?: { signal?: AbortSignal; isAuthContextCurrent?: () => boolean }) => {
        signals.push(init?.signal);
        if (init?.isAuthContextCurrent) authChecks.push(init.isAuthContextCurrent);
        return discB.promise;
      });

    const prov1 = makeApiProvider("gw1");
    act(() => root.render(<Harness providerId="" apiProvider={prov1} manager="mgr-1" />));
    await flush();
    expect(mocks.api).toHaveBeenCalledTimes(1);
    expect(authChecks[0]?.()).toBe(true);

    // Resolve Hub A discovery for gw1.
    await act(async () => {
      discA.resolve({ models: [{ id: "hubA-api-model", name: "Hub A API" }] });
    });
    await flush();
    expect(latestApi.models.map((m) => m.id)).toEqual(["hubA-api-model"]);

    // Switch provider to gw2 -> synchronously clears hubA-api-model on the very render before effect runs!
    const prov2 = makeApiProvider("gw2");
    act(() => root.render(<Harness providerId="" apiProvider={prov2} manager="mgr-1" />));
    expect(latestApi.models).toEqual([]);
    await flush();
    expect(mocks.api).toHaveBeenCalledTimes(2);

    // Switch credential owner while gw2 discovery is in flight on Hub A.
    const discC = deferred<{ models: ProviderModel[]; error?: string }>();
    mocks.api.mockImplementationOnce(() => discC.promise);
    await act(async () => {
      setToken("tok-b", "id-b");
    });
    await flush();
    expect(signals[1]?.aborted).toBe(true);
    expect(authChecks[1]?.()).toBe(false);
    expect(mocks.api).toHaveBeenCalledTimes(3);

    // Late resolution from Hub A must NOT leak into Hub B.
    await act(async () => {
      discB.resolve({ models: [{ id: "stale-hubA-gw2", name: "Stale" }] });
    });
    await flush();
    expect(latestApi.models).toEqual([]);
    expect(host.textContent).not.toContain("stale-hubA-gw2");
  });

  it("holds owner and scope isolation across seeded random interleavings (MBT)", async () => {
    const seeds = [3, 17, 37, 61, 89, 127];
    let ownerSwitches = 0;
    let scopeSwitches = 0;
    let currentSettled = 0;
    let staleSettled = 0;

    interface Flight {
      kind: "launcher" | "api";
      owner: string;
      scopeTag: string;
      signal?: AbortSignal;
      gate: Deferred<unknown>;
      settled: boolean;
    }

    for (const seed of seeds) {
      const prng = createPrng(seed);
      const flights: Flight[] = [];
      let tokSeq = 0;
      let providerId = "launcher.p1";
      let apiName = "gw1";
      let manager = "mgr-1";

      mocks.providerModels.mockImplementation((pid: string, opts?: { manager?: string; signal?: AbortSignal }) => {
        const gate = deferred<unknown>();
        flights.push({
          kind: "launcher",
          owner: credentialOwner(),
          scopeTag: `${pid}@${opts?.manager ?? ""}`,
          signal: opts?.signal,
          gate,
          settled: false,
        });
        return gate.promise;
      });
      mocks.api.mockImplementation((_path: string, init?: { json?: { name?: string }; signal?: AbortSignal }) => {
        const gate = deferred<unknown>();
        flights.push({
          kind: "api",
          owner: credentialOwner(),
          scopeTag: `${init?.json?.name ?? apiName}@${manager}`,
          signal: init?.signal,
          gate,
          settled: false,
        });
        return gate.promise;
      });

      const renderActive = () => {
        act(() => {
          root.render(<Harness providerId={providerId} apiProvider={makeApiProvider(apiName)} manager={manager} />);
        });
      };

      await act(async () => {
        setToken(`tok-mbp-${seed}-${++tokSeq}`, `id-mbp-${seed}-${tokSeq}`);
      });
      renderActive();
      await flush(3);

      for (let step = 0; step < 45; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = prng.next();

        if (pending.length > 0 && roll < 0.52) {
          const f = prng.pick(pending);
          f.settled = true;
          const activeTag = f.kind === "launcher" ? `${providerId}@${manager}` : `${apiName}@${manager}`;
          const isCurrent = f.owner === credentialOwner() && f.scopeTag === activeTag && !f.signal?.aborted;
          await act(async () => {
            if (prng.bool(0.25)) {
              f.gate.reject(new Error(`ERR_${f.owner}_${f.scopeTag}#`));
            } else if (f.kind === "launcher") {
              f.gate.resolve({ models: [{ id: `LM_${f.owner}_${f.scopeTag}#`, name: "M" }], machine: "mac" });
            } else {
              f.gate.resolve({ models: [{ id: `AM_${f.owner}_${f.scopeTag}#`, name: "A" }] });
            }
          });
          await flush(3);
          if (isCurrent) currentSettled += 1;
          else staleSettled += 1;
        } else if (roll < 0.78) {
          providerId = prng.pick(["launcher.p1", "launcher.p2"] as const);
          apiName = prng.pick(["gw1", "gw2"] as const);
          manager = prng.pick(["mgr-1", "mgr-2"] as const);
          scopeSwitches += 1;
          renderActive();
          await flush(2);
        } else {
          ownerSwitches += 1;
          await act(async () => {
            setToken(`tok-mbp-${seed}-${++tokSeq}`, `id-mbp-${seed}-${tokSeq}`);
          });
          await flush(2);
        }

        const activeOwner = credentialOwner();
        const text = host.textContent ?? "";
        for (const m of text.matchAll(/LM_(credential-\d+)_([^#]+)#/g)) {
          expect(m[1]).toBe(activeOwner);
          expect(m[2]).toBe(`${providerId}@${manager}`);
        }
        for (const m of text.matchAll(/(?:AM|ERR)_(credential-\d+)_([^#]+)#/g)) {
          expect(m[1]).toBe(activeOwner);
          expect(m[2]).toBe(`${apiName}@${manager}`);
        }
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

    expect(ownerSwitches).toBeGreaterThanOrEqual(15);
    expect(scopeSwitches).toBeGreaterThanOrEqual(20);
    expect(currentSettled).toBeGreaterThanOrEqual(20);
    expect(staleSettled).toBeGreaterThanOrEqual(15);
  });
});
