// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";

const { launcherModelsMock, refreshChannelMock, executionChannelsMock } = vi.hoisted(() => ({
  launcherModelsMock: vi.fn(),
  refreshChannelMock: vi.fn(),
  executionChannelsMock: vi.fn(),
}));

vi.mock("../../lib/launcher-models", async (orig) => ({
  ...(await orig<typeof import("../../lib/launcher-models")>()),
  launcherModels: launcherModelsMock,
}));

vi.mock("./api", async (orig) => ({
  ...(await orig<typeof import("./api")>()),
  refreshExecutionChannelModels: refreshChannelMock,
}));

vi.mock("../../lib/execution", async (orig) => ({
  ...(await orig<typeof import("../../lib/execution")>()),
  executionChannels: executionChannelsMock,
}));

import { ApiError, credentialOwner, isAbort, setToken } from "../../lib/api";
import { discoverGatewayModels, discoverNativeModels } from "./discovery";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

describe("execution-pools discovery fencing", () => {
  beforeEach(() => {
    launcherModelsMock.mockReset();
    refreshChannelMock.mockReset();
    executionChannelsMock.mockReset();
    setToken("owner-a");
  });

  afterEach(() => {
    setToken("");
  });

  it("stops discoverNativeModels on credential switch, aborts in-flight machine signal, and never returns partial models", async () => {
    const m1 = deferred<{ models: Array<{ id: string }> }>();
    const m2 = deferred<{ models: Array<{ id: string }> }>();
    const signals: Array<AbortSignal | undefined> = [];
    const seenOwners: string[] = [];

    launcherModelsMock.mockImplementation((machineId: string, _rt: string, opts?: { signal?: AbortSignal }) => {
      seenOwners.push(credentialOwner());
      signals.push(opts?.signal);
      return machineId === "m1" ? m1.promise : m2.promise;
    });

    const req = discoverNativeModels("claude", {
      machines: [{ id: "m1", name: "Mac 1" }, { id: "m2", name: "Mac 2" }, { id: "m3", name: "Mac 3" }],
    });

    expect(launcherModelsMock).toHaveBeenCalledTimes(1);
    const ownerA = seenOwners[0]!;
    m1.resolve({ models: [{ id: "claude-opus-4" }] });
    for (let i = 0; i < 6; i += 1) await Promise.resolve();

    // Machine 2 is now in flight under Owner A.
    expect(launcherModelsMock).toHaveBeenCalledTimes(2);
    expect(seenOwners[1]).toBe(ownerA);
    expect(signals[1]?.aborted).toBe(false);

    // Switch credentials to Owner B while Machine 2 is in flight.
    setToken("owner-b");
    expect(signals[1]?.aborted).toBe(true);

    // Even if Machine 2 resolves or rejects with a non-abort error, discoverNativeModels must reject with AbortError
    // and never query Machine 3 or return Machine 1's partial models.
    m2.reject(new ApiError(502, "upstream reset", {}));

    const err = await req.catch((e: unknown) => e);
    expect(isAbort(err)).toBe(true);
    expect(launcherModelsMock).toHaveBeenCalledTimes(2);
    expect(seenOwners.every((o) => o === ownerA)).toBe(true);
  });

  it("rejects discoverNativeModels with AbortError across an A -> B -> A credential cycle", async () => {
    const m1 = deferred<{ models: Array<{ id: string }> }>();
    launcherModelsMock.mockReturnValueOnce(m1.promise);

    const req = discoverNativeModels("codex", {
      machines: [{ id: "m1" }, { id: "m2" }],
    });

    setToken("owner-b");
    setToken("owner-a");
    m1.resolve({ models: [{ id: "codex-1" }] });

    const err = await req.catch((e: unknown) => e);
    expect(isAbort(err)).toBe(true);
    expect(launcherModelsMock).toHaveBeenCalledTimes(1);
  });

  it("fences discoverGatewayModels against pre-abort, mid-refresh abort, and credential switch before executionChannels", async () => {
    // 1) Already-aborted signal must not even trigger refreshExecutionChannelModels.
    const preAborted = new AbortController();
    preAborted.abort();
    const errPre = await discoverGatewayModels("gw-main", { signal: preAborted.signal }).catch((e: unknown) => e);
    expect(isAbort(errPre)).toBe(true);
    expect(refreshChannelMock).not.toHaveBeenCalled();
    expect(executionChannelsMock).not.toHaveBeenCalled();

    // 2) Credential switch while refreshExecutionChannelModels is in flight aborts its signal and blocks executionChannels.
    const refresh1 = deferred<{ ok: boolean }>();
    let refreshSignal: AbortSignal | undefined;
    refreshChannelMock.mockImplementationOnce((_name: string, opts?: { signal?: AbortSignal }) => {
      refreshSignal = opts?.signal;
      return refresh1.promise;
    });

    const req1 = discoverGatewayModels("gw-main");
    expect(refreshChannelMock).toHaveBeenCalledTimes(1);
    expect(refreshSignal?.aborted).toBe(false);

    setToken("owner-b");
    expect(refreshSignal?.aborted).toBe(true);

    // Even if refresh resolves anyway, executionChannels() must NOT be called under owner-b.
    refresh1.resolve({ ok: true });
    const err1 = await req1.catch((e: unknown) => e);
    expect(isAbort(err1)).toBe(true);
    expect(executionChannelsMock).not.toHaveBeenCalled();

    // 3) Outer signal aborts just as refresh resolves: executionChannels() must NOT be called.
    const ac = new AbortController();
    const refresh2 = deferred<{ ok: boolean }>();
    refreshChannelMock.mockReturnValueOnce(refresh2.promise);

    const req2 = discoverGatewayModels("gw-main", { signal: ac.signal });
    refresh2.resolve({ ok: true });
    ac.abort();
    const err2 = await req2.catch((e: unknown) => e);
    expect(isAbort(err2)).toBe(true);
    expect(executionChannelsMock).not.toHaveBeenCalled();
  });

  it("discards executionChannels response in discoverGatewayModels when credentials switch or signal aborts mid-catalog read", async () => {
    const refresh1 = deferred<{ ok: boolean }>();
    const catalog1 = deferred<{ channels: Array<{ name: string; models: Array<{ canonical: string }> }> }>();
    refreshChannelMock.mockReturnValueOnce(refresh1.promise);
    executionChannelsMock.mockReturnValueOnce(catalog1.promise);

    const req1 = discoverGatewayModels("gw-main");
    refresh1.resolve({ ok: true });
    for (let i = 0; i < 6; i += 1) await Promise.resolve();
    expect(executionChannelsMock).toHaveBeenCalledTimes(1);

    setToken("owner-b");
    catalog1.resolve({ channels: [{ name: "gw-main", models: [{ canonical: "stale-model" }] }] });
    const err1 = await req1.catch((e: unknown) => e);
    expect(isAbort(err1)).toBe(true);

    // Also normalizes catalog rejection after abort to AbortError.
    const ac = new AbortController();
    const refresh2 = deferred<{ ok: boolean }>();
    const catalog2 = deferred<{ channels: Array<{ name: string; models: Array<{ canonical: string }> }> }>();
    refreshChannelMock.mockReturnValueOnce(refresh2.promise);
    executionChannelsMock.mockReturnValueOnce(catalog2.promise);

    const req2 = discoverGatewayModels("gw-main", { signal: ac.signal });
    refresh2.resolve({ ok: true });
    for (let i = 0; i < 6; i += 1) await Promise.resolve();
    ac.abort();
    catalog2.reject(new ApiError(502, "gateway error", {}));
    const err2 = await req2.catch((e: unknown) => e);
    expect(isAbort(err2)).toBe(true);
  });

  it("bounded seeded MBT: preserves owner and abort fencing across interleaved native and gateway discovery flights", async () => {
    const stats = {
      validNative: 0,
      validGateway: 0,
      nativeOwnerSwitchBlocked: 0,
      gatewayRefreshToCatalogBlocked: 0,
      gatewayCatalogPostFetchBlocked: 0,
      abortSignalsPropagated: 0,
    };

    const owners = ["mbt-a", "mbt-b", "mbt-c"] as const;

    for (const seed of [17, 42, 99]) {
      const prng = createPrng(seed);
      let ownerIdx = 0;
      let credEpoch = 0;
      setToken(owners[ownerIdx]!);

      interface PendingOp {
        kind: "launcher" | "refresh" | "catalog";
        flight: Flight;
        machineId?: string;
        signal?: AbortSignal;
        gate: Deferred<unknown>;
      }

      interface Flight {
        kind: "native" | "gateway";
        owner: string;
        credEpoch: number;
        controller: AbortController;
        settled: boolean;
        promise: Promise<void>;
      }

      const flights: Flight[] = [];
      const pendingOps: PendingOp[] = [];
      let currentStartingFlight: Flight | null = null;
      let currentResolvingFlight: Flight | null = null;

      launcherModelsMock.mockImplementation((machineId: string, _rt: string, opts?: { signal?: AbortSignal }) => {
        const flight = currentStartingFlight ?? currentResolvingFlight;
        expect(flight).not.toBeNull();
        // Core invariant: every per-machine call runs strictly under its initiating flight's credential owner & epoch.
        expect(credentialOwner()).toBe(flight!.owner);
        expect(credEpoch).toBe(flight!.credEpoch);
        expect(flight!.controller.signal.aborted).toBe(false);
        const gate = deferred<unknown>();
        pendingOps.push({ kind: "launcher", flight: flight!, machineId, signal: opts?.signal, gate });
        return gate.promise;
      });

      refreshChannelMock.mockImplementation((_name: string, opts?: { signal?: AbortSignal }) => {
        const flight = currentStartingFlight;
        expect(flight).not.toBeNull();
        expect(credentialOwner()).toBe(flight!.owner);
        expect(credEpoch).toBe(flight!.credEpoch);
        const gate = deferred<unknown>();
        pendingOps.push({ kind: "refresh", flight: flight!, signal: opts?.signal, gate });
        return gate.promise;
      });

      executionChannelsMock.mockImplementation(() => {
        const flight = currentResolvingFlight;
        expect(flight).not.toBeNull();
        // Core invariant: executionChannels() MUST NEVER run after credential switch or abort.
        expect(credentialOwner()).toBe(flight!.owner);
        expect(credEpoch).toBe(flight!.credEpoch);
        expect(flight!.controller.signal.aborted).toBe(false);
        const gate = deferred<unknown>();
        pendingOps.push({ kind: "catalog", flight: flight!, gate });
        return gate.promise;
      });

      const flush = async () => {
        for (let i = 0; i < 8; i += 1) await Promise.resolve();
      };

      const startFlight = (kind: "native" | "gateway") => {
        const controller = new AbortController();
        const flight: Flight = {
          kind,
          owner: credentialOwner(),
          credEpoch,
          controller,
          settled: false,
          promise: Promise.resolve(),
        };
        currentStartingFlight = flight;
        const p =
          kind === "native"
            ? discoverNativeModels("claude", {
                machines: [{ id: "m1" }, { id: "m2" }],
                signal: controller.signal,
              })
            : discoverGatewayModels("gw-main", { signal: controller.signal });
        currentStartingFlight = null;

        flight.promise = p.then(
          () => {
            flight.settled = true;
            // Core invariant: a flight may ONLY succeed if its owner, epoch, and signal remain valid.
            expect(credentialOwner()).toBe(flight.owner);
            expect(credEpoch).toBe(flight.credEpoch);
            expect(flight.controller.signal.aborted).toBe(false);
            if (kind === "native") stats.validNative += 1;
            else stats.validGateway += 1;
          },
          () => {
            flight.settled = true;
          },
        );
        flights.push(flight);
      };

      for (let step = 0; step < 110; step += 1) {
        const roll = prng.int(100);
        if (roll < 30 || pendingOps.length === 0) {
          startFlight(prng.int(2) === 0 ? "native" : "gateway");
        } else if (roll < 82) {
          const idx = prng.int(pendingOps.length);
          const op = pendingOps.splice(idx, 1)[0]!;
          const beforeOps = pendingOps.length;
          const stale = op.flight.credEpoch !== credEpoch || op.flight.controller.signal.aborted;

          currentResolvingFlight = op.flight;
          if (op.kind === "launcher") {
            if (prng.int(5) === 0) op.gate.reject(new ApiError(502, "node err", {}));
            else op.gate.resolve({ models: [{ id: `model-${op.machineId}` }] });
          } else if (op.kind === "refresh") {
            op.gate.resolve({ ok: true });
          } else {
            op.gate.resolve({ channels: [{ name: "gw-main", models: [{ canonical: "gw-model" }] }] });
          }
          await flush();
          currentResolvingFlight = null;

          if (stale) {
            expect(pendingOps.length).toBe(beforeOps);
            if (op.kind === "launcher" && op.flight.credEpoch !== credEpoch) stats.nativeOwnerSwitchBlocked += 1;
            if (op.kind === "refresh") stats.gatewayRefreshToCatalogBlocked += 1;
            if (op.kind === "catalog") stats.gatewayCatalogPostFetchBlocked += 1;
          }
        } else if (roll < 92) {
          const beforeSignals = pendingOps.filter((o) => o.signal && !o.signal.aborted && o.flight.credEpoch === credEpoch);
          ownerIdx = (ownerIdx + 1) % owners.length;
          credEpoch += 1;
          setToken(owners[ownerIdx]!);
          for (const op of beforeSignals) {
            expect(op.signal?.aborted).toBe(true);
            stats.abortSignalsPropagated += 1;
          }
        } else {
          const active = flights.filter((f) => !f.settled && !f.controller.signal.aborted);
          if (active.length > 0) {
            const chosen = active[prng.int(active.length)]!;
            chosen.controller.abort();
            await flush();
          }
        }
      }

      // Cleanly settle all remaining pending operations.
      for (const f of flights) {
        if (!f.settled) f.controller.abort();
      }
      while (pendingOps.length > 0) {
        const op = pendingOps.pop()!;
        op.gate.reject(new DOMException("aborted", "AbortError"));
      }
      await flush();
      await Promise.all(flights.map((f) => f.promise));
    }

    // Anti-vacuity assertions
    expect(stats.validNative).toBeGreaterThan(3);
    expect(stats.validGateway).toBeGreaterThan(3);
    expect(stats.nativeOwnerSwitchBlocked).toBeGreaterThan(3);
    expect(stats.gatewayRefreshToCatalogBlocked).toBeGreaterThan(2);
    expect(stats.gatewayCatalogPostFetchBlocked).toBeGreaterThan(2);
    expect(stats.abortSignalsPropagated).toBeGreaterThan(3);
  });
});
