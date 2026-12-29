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
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (...args: unknown[]) => mocks.api(...args),
  };
});

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
});

import { initI18n, t } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { ModelDraft, ModelProvider, ModelPurpose } from "../../lib/model-config";
import type { ProviderModel } from "../../lib/providers";
import { DirectAPIEditor } from "./DirectAPIEditor";

const flush = async (ticks = 4) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const basePurpose: ModelPurpose = {
  id: "inbox.triage",
  name: "Triage",
  group: "Direct API",
  kind: "api",
  revision: 1,
  override: {},
  effective: {},
  fields: ["model", "effort"],
};

const baseProvider: ModelProvider = {
  id: "launcher.gateway",
  name: "Gateway",
  kind: "api",
  api: "responses",
  model: "raw-default",
};

const baseDraft: ModelDraft = {
  provider: "launcher.gateway",
  model: "raw-a",
  effort: "low",
  runtime: "",
};

let host: HTMLDivElement;
let root: Root;

const testButton = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find(
    (b) => b.textContent === t("settings-modelconfiguration.api_test"),
  )!;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken("tok-a", "id-a");
  mocks.api.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("DirectAPIEditor credential-owner fencing", () => {
  it("aborts discovery and probe, clears verified state, and re-discovers when credential owner switches", async () => {
    const discA = deferred<{ models: ProviderModel[] }>();
    const probeA = deferred<{ ok: boolean; ms: number; effort?: string }>();
    const discB = deferred<{ models: ProviderModel[] }>();
    const probeSignals: (AbortSignal | undefined)[] = [];
    const probeAuthChecks: Array<() => boolean> = [];

    mocks.api.mockImplementation((path: string, init?: { signal?: AbortSignal; isAuthContextCurrent?: () => boolean }) => {
      if (path === "/launchers/discover") {
        return mocks.api.mock.calls.filter((c) => c[0] === "/launchers/discover").length === 1 ? discA.promise : discB.promise;
      }
      if (path === "/launchers/test") {
        probeSignals.push(init?.signal);
        if (init?.isAuthContextCurrent) probeAuthChecks.push(init.isAuthContextCurrent);
        return probeA.promise;
      }
      throw new Error(`unexpected path ${path}`);
    });

    act(() => {
      root.render(
        <DirectAPIEditor
          manager="mgr-1"
          purpose={basePurpose}
          provider={baseProvider}
          draft={baseDraft}
          disabled={false}
          effortAllowed
          onChange={() => {}}
        />,
      );
    });
    await flush();

    // Resolve Hub A discovery with Hub A's model alias.
    await act(async () => {
      discA.resolve({ models: [{ id: "hubA-only", name: "HubA Alias", efforts: ["low", "high"] }] });
    });
    await flush();
    expect(host.textContent).toContain("HubA Alias");

    // Start probe on Hub A, then switch credential owner to Hub B before it finishes.
    await act(async () => testButton().click());
    await flush();
    expect(probeAuthChecks[0]?.()).toBe(true);

    await act(async () => {
      setToken("tok-b", "id-b");
    });
    await flush();

    // Hub A's probe must be aborted and auth check invalidated; Hub A's discovered alias cleared; Hub B re-discovers.
    expect(probeSignals[0]?.aborted).toBe(true);
    expect(probeAuthChecks[0]?.()).toBe(false);
    expect(host.textContent).not.toContain("HubA Alias");
    expect(mocks.api.mock.calls.filter((c) => c[0] === "/launchers/discover")).toHaveLength(2);

    // Late probe resolution from Hub A must NOT mark Hub B as verified!
    await act(async () => {
      probeA.resolve({ ok: true, ms: 42, effort: "low" });
    });
    await flush();
    expect(host.textContent).not.toContain(t("settings-modelconfiguration.api_test_ok", { ms: 42 }));
    expect(host.textContent).toContain(t("settings-modelconfiguration.api_test_unverified"));

    // Resolve Hub B discovery cleanly.
    await act(async () => {
      discB.resolve({ models: [{ id: "hubB-only", name: "HubB Alias", efforts: ["low"] }] });
    });
    await flush();
    expect(host.textContent).toContain("HubB Alias");
    expect(host.textContent).not.toContain("HubA Alias");
  });

  it("clears previously verified badge synchronously on credential-owner switch", async () => {
    mocks.api.mockImplementation((path: string) => {
      if (path === "/launchers/discover") return Promise.resolve({ models: [{ id: "raw-a", name: "Model A" }] });
      if (path === "/launchers/test") return Promise.resolve({ ok: true, ms: 15, effort: "low" });
      throw new Error(`unexpected path ${path}`);
    });

    act(() => {
      root.render(
        <DirectAPIEditor
          manager="mgr-1"
          purpose={basePurpose}
          provider={baseProvider}
          draft={baseDraft}
          disabled={false}
          effortAllowed
          onChange={() => {}}
        />,
      );
    });
    await flush();
    await act(async () => testButton().click());
    await flush();
    expect(host.textContent).toContain(t("settings-modelconfiguration.api_test_ok", { ms: 15 }));

    // Switching credential owner must clear Hub A's verified status immediately.
    await act(async () => {
      setToken("tok-b2", "id-b2");
    });
    expect(host.textContent).not.toContain(t("settings-modelconfiguration.api_test_ok", { ms: 15 }));
    expect(host.textContent).toContain(t("settings-modelconfiguration.api_test_unverified"));
  });

  it("maintains owner and target isolation across seeded random interleavings (MBT)", async () => {
    const seeds = [9, 27, 49, 71, 99, 133];
    let ownerSwitches = 0;
    let targetSwitches = 0;
    let currentSettled = 0;
    let staleSettled = 0;
    let probesStarted = 0;

    interface Flight {
      kind: "discover" | "test";
      owner: string;
      manager: string;
      model: string;
      signal?: AbortSignal;
      gate: Deferred<unknown>;
      settled: boolean;
    }

    for (const seed of seeds) {
      const prng = createPrng(seed);
      const flights: Flight[] = [];
      let tokSeq = 0;
      let manager = "mgr-1";
      let model = "raw-a";

      mocks.api.mockImplementation((path: string, init?: { signal?: AbortSignal }) => {
        const gate = deferred<unknown>();
        flights.push({
          kind: path === "/launchers/discover" ? "discover" : "test",
          owner: credentialOwner(),
          manager,
          model,
          signal: init?.signal,
          gate,
          settled: false,
        });
        return gate.promise;
      });

      const renderActive = () => {
        act(() => {
          root.render(
            <DirectAPIEditor
              manager={manager}
              purpose={basePurpose}
              provider={baseProvider}
              draft={{ ...baseDraft, model }}
              disabled={false}
              effortAllowed
              onChange={() => {}}
            />,
          );
        });
      };

      await act(async () => {
        setToken(`tok-dae-${seed}-${++tokSeq}`, `id-dae-${seed}-${tokSeq}`);
      });
      renderActive();
      await flush(3);

      for (let step = 0; step < 45; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = prng.next();

        if (pending.length > 0 && roll < 0.48) {
          const f = prng.pick(pending);
          f.settled = true;
          const isCurrent = f.owner === credentialOwner() && f.manager === manager && (f.kind === "discover" || f.model === model) && !f.signal?.aborted;
          await act(async () => {
            if (f.kind === "discover") {
              f.gate.resolve({ models: [{ id: `MOD_${f.owner}_${f.manager}#`, name: `MOD_${f.owner}_${f.manager}#` }] });
            } else if (prng.bool(0.5)) {
              f.gate.resolve({ ok: false, error: `PERR_${f.owner}_${f.manager}_${f.model}#`, code: "other" });
            } else {
              f.gate.resolve({ ok: true, ms: 10 + step, effort: "low" });
            }
          });
          await flush(3);
          if (isCurrent) currentSettled += 1;
          else staleSettled += 1;
        } else if (roll < 0.68) {
          const before = flights.filter((f) => f.kind === "test").length;
          await act(async () => {
            testButton().click();
            testButton().click();
          });
          const added = flights.filter((f) => f.kind === "test").length - before;
          expect(added).toBeLessThanOrEqual(1);
          if (added === 1) probesStarted += 1;
          await flush(2);
        } else if (roll < 0.84) {
          manager = prng.pick(["mgr-1", "mgr-2"] as const);
          model = prng.pick(["raw-a", "raw-b"] as const);
          targetSwitches += 1;
          renderActive();
          await flush(2);
        } else {
          ownerSwitches += 1;
          await act(async () => {
            setToken(`tok-dae-${seed}-${++tokSeq}`, `id-dae-${seed}-${tokSeq}`);
          });
          await flush(2);
        }

        const activeOwner = credentialOwner();
        const text = host.textContent ?? "";
        for (const m of text.matchAll(/MOD_(credential-\d+)_(mgr-\d+)#/g)) {
          expect(m[1]).toBe(activeOwner);
          expect(m[2]).toBe(manager);
        }
        for (const m of text.matchAll(/PERR_(credential-\d+)_(mgr-\d+)_(raw-[ab])#/g)) {
          expect(m[1]).toBe(activeOwner);
          expect(m[2]).toBe(manager);
          expect(m[3]).toBe(model);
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
    expect(targetSwitches).toBeGreaterThanOrEqual(15);
    expect(probesStarted).toBeGreaterThanOrEqual(15);
    expect(currentSettled).toBeGreaterThanOrEqual(20);
    expect(staleSettled).toBeGreaterThanOrEqual(15);
  });
});
