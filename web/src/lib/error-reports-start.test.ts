// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import * as apiMod from "./api";
import { sendWebMeasures, TELEMETRY_KEEPALIVE_MAX_BYTES, watchTelemetryStacks, type TelemetryStackBridge } from "./error-reports-start";
import type { SdkReporter } from "./error-reports";
import type { SentryHandle } from "./sentry/sentry-start";
import type { Measure } from "./web-telemetry";

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function fakeSdkHandle(id: string): SentryHandle & { stopped: boolean; setActive: (v: boolean) => void } {
  let alive = true;
  return {
    get stopped() {
      return !alive;
    },
    setActive(v: boolean) {
      alive = v;
    },
    active: () => alive,
    trace: (kind) => (alive ? { traceId: `${id.padEnd(32, "a")}`, parentSpanId: kind === "view" ? "b".repeat(16) : undefined, sampled: true } : null),
    captureFetch: (run) => ({ result: run(), trace: alive ? { traceId: `${id.padEnd(32, "a")}`, sampled: true } : null }),
    capture: vi.fn(),
    crumb: vi.fn(),
    stop() {
      alive = false;
    },
  };
}

const flushMicrotasks = async () => {
  for (let i = 0; i < 6; i++) await Promise.resolve();
};

describe("sendWebMeasures", () => {
  afterEach(() => vi.restoreAllMocks());

  it("sets keepalive=true for /telemetry/web payloads within TELEMETRY_KEEPALIVE_MAX_BYTES", async () => {
    const spy = vi.spyOn(apiMod, "api").mockResolvedValue({ enabled: true });
    const ok = await sendWebMeasures([
      { name: "lcp", value: 1200 },
      { name: "inp", value: 90 },
      { name: "cls", value: 15 },
    ]);
    expect(ok).toBe(true);
    expect(spy).toHaveBeenCalledWith("/telemetry/web", {
      method: "POST",
      json: {
        measures: [
          { name: "lcp", value: 1200 },
          { name: "inp", value: 90 },
          { name: "cls", value: 15 },
        ],
      },
      keepalive: true,
    });
  });

  it("disables keepalive when the serialized body exceeds TELEMETRY_KEEPALIVE_MAX_BYTES", async () => {
    const spy = vi.spyOn(apiMod, "api").mockResolvedValue({ enabled: true });
    const huge: Measure[] = Array.from({ length: 2_500 }, (_, i) => ({ name: "long_frame", value: 100 + i }));
    expect(new TextEncoder().encode(JSON.stringify({ measures: huge })).byteLength).toBeGreaterThan(TELEMETRY_KEEPALIVE_MAX_BYTES);
    await sendWebMeasures(huge);
    expect(spy).toHaveBeenCalledWith("/telemetry/web", expect.objectContaining({ keepalive: false }));
  });

  it("returns false when the server responds enabled=false", async () => {
    vi.spyOn(apiMod, "api").mockResolvedValue({ enabled: false });
    await expect(sendWebMeasures([{ name: "lcp", value: 500 }])).resolves.toBe(false);
  });
});

describe("watchTelemetryStacks", () => {
  it("waits for Sentry SDK initialization before starting RUM when both features arrive together", async () => {
    let feats: string[] = ["telemetry_sdk", "telemetry_rum"];
    const listeners = new Set<() => void>();
    const order: string[] = [];
    const sdkReady = deferred<SentryHandle | null>();
    const rumStops: ReturnType<typeof vi.fn>[] = [];
    const sdkChanges: (SdkReporter | null)[] = [];
    let rumBridge: TelemetryStackBridge | null = null;

    const dispose = watchTelemetryStacks({
      features: () => feats,
      subscribe: (fn) => {
        listeners.add(fn);
        return () => listeners.delete(fn);
      },
      loadSdk: () => {
        order.push("sdk:start");
        return sdkReady.promise;
      },
      loadRum: async (bridge) => {
        order.push(`rum:start(sdk=${bridge.sdk()})`);
        rumBridge = bridge;
        const stop = vi.fn(() => order.push("rum:stop"));
        rumStops.push(stop);
        return stop;
      },
      onSdkChange: (s) => sdkChanges.push(s),
    });

    await flushMicrotasks();
    // RUM must NOT have started while SDK is still initializing (prevents double fetch-hook / traceparent race).
    expect(order).toEqual(["sdk:start"]);
    expect(rumStops).toHaveLength(0);

    const handle = fakeSdkHandle("1");
    sdkReady.resolve(handle);
    await flushMicrotasks();

    expect(order).toEqual(["sdk:start", "rum:start(sdk=true)"]);
    expect(sdkChanges).toEqual([handle]);
    expect(rumBridge!.sdk()).toBe(true);
    expect(rumBridge!.sdkTrace.trace("op")?.traceId).toBe("1".padEnd(32, "a"));

    // If Sentry self-stops (e.g. server returned enabled=false), bridge.sdk() immediately drops to false.
    handle.setActive(false);
    expect(rumBridge!.sdk()).toBe(false);
    expect(rumBridge!.sdkTrace.trace("op")).toBeNull();

    dispose();
    expect(rumStops[0]).toHaveBeenCalledTimes(1);
    expect(handle.stopped).toBe(true);
  });

  it("stops an already-running pure RUM before starting Sentry SDK, then restarts RUM after SDK", async () => {
    let feats: string[] = ["telemetry_rum"];
    const listeners = new Set<() => void>();
    const notify = () => listeners.forEach((fn) => fn());
    const order: string[] = [];
    const sdkReady = deferred<SentryHandle | null>();

    const dispose = watchTelemetryStacks({
      features: () => feats,
      subscribe: (fn) => {
        listeners.add(fn);
        return () => listeners.delete(fn);
      },
      loadSdk: () => {
        order.push("sdk:start");
        return sdkReady.promise;
      },
      loadRum: async (bridge) => {
        order.push(`rum:start(sdk=${bridge.sdk()})`);
        return () => order.push("rum:stop");
      },
      onSdkChange: () => {},
    });

    await flushMicrotasks();
    expect(order).toEqual(["rum:start(sdk=false)"]);

    // Now telemetry_sdk turns on: RUM must unhook fetch first so Sentry wraps fetch inner and RUM wraps fetch outer.
    feats = ["telemetry_rum", "telemetry_sdk"];
    notify();
    await flushMicrotasks();
    expect(order).toEqual(["rum:start(sdk=false)", "rum:stop", "sdk:start"]);

    sdkReady.resolve(fakeSdkHandle("2"));
    await flushMicrotasks();
    expect(order).toEqual(["rum:start(sdk=false)", "rum:stop", "sdk:start", "rum:start(sdk=true)"]);
    dispose();
  });

  it("fences rapid feature toggles during async SDK startup and falls back cleanly on SDK failure", async () => {
    let feats: string[] = ["telemetry_sdk", "telemetry_rum"];
    const listeners = new Set<() => void>();
    const notify = () => listeners.forEach((fn) => fn());
    const firstSdk = deferred<SentryHandle | null>();
    const secondSdk = deferred<SentryHandle | null>();
    let sdkCalls = 0;
    const rumStarts: boolean[] = [];
    const sdkChanges: (SdkReporter | null)[] = [];

    const dispose = watchTelemetryStacks({
      features: () => feats,
      subscribe: (fn) => {
        listeners.add(fn);
        return () => listeners.delete(fn);
      },
      loadSdk: () => {
        sdkCalls += 1;
        return sdkCalls === 1 ? firstSdk.promise : secondSdk.promise;
      },
      loadRum: async (bridge) => {
        rumStarts.push(bridge.sdk());
        return () => {};
      },
      onSdkChange: (s) => sdkChanges.push(s),
    });

    await flushMicrotasks();
    // Toggle telemetry_sdk off before the first loadSdk resolves.
    feats = ["telemetry_rum"];
    notify();
    const staleHandle = fakeSdkHandle("3");
    firstSdk.resolve(staleHandle);
    await flushMicrotasks();

    // Stale SDK handle is stopped immediately and never installed; RUM starts in pure mode.
    expect(staleHandle.stopped).toBe(true);
    expect(sdkChanges).toEqual([]);
    expect(rumStarts).toEqual([false]);

    // Toggle telemetry_sdk back on, but loadSdk fails -> RUM falls back to pure mode without retry loops.
    feats = ["telemetry_sdk", "telemetry_rum"];
    notify();
    await flushMicrotasks();
    secondSdk.resolve(null);
    await flushMicrotasks();
    expect(sdkCalls).toBe(2);
    expect(rumStarts).toEqual([false, false]);

    // Unrelated store updates must not re-attempt a failed SDK load while telemetry_sdk stays on.
    notify();
    notify();
    await flushMicrotasks();
    expect(sdkCalls).toBe(2);
    dispose();
  });

  it("keeps RUM running in pure mode when telemetry_sdk turns off", async () => {
    let feats: string[] = ["telemetry_sdk", "telemetry_rum"];
    const listeners = new Set<() => void>();
    const notify = () => listeners.forEach((fn) => fn());
    const handle = fakeSdkHandle("4");
    let rumStopCalls = 0;
    let rumBridge: TelemetryStackBridge | null = null;
    const sdkChanges: (SdkReporter | null)[] = [];

    const dispose = watchTelemetryStacks({
      features: () => feats,
      subscribe: (fn) => {
        listeners.add(fn);
        return () => listeners.delete(fn);
      },
      loadSdk: async () => handle,
      loadRum: async (bridge) => {
        rumBridge = bridge;
        return () => {
          rumStopCalls += 1;
        };
      },
      onSdkChange: (s) => sdkChanges.push(s),
    });

    await flushMicrotasks();
    expect(rumBridge!.sdk()).toBe(true);
    expect(sdkChanges).toEqual([handle]);

    feats = ["telemetry_rum"];
    notify();
    await flushMicrotasks();
    expect(handle.stopped).toBe(true);
    expect(sdkChanges).toEqual([handle, null]);
    expect(rumStopCalls).toBe(0);
    expect(rumBridge!.sdk()).toBe(false);
    dispose();
    expect(rumStopCalls).toBe(1);
  });
});
