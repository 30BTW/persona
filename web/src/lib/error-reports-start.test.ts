// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import * as apiMod from "./api";
import { sendWebMeasures, TELEMETRY_KEEPALIVE_MAX_BYTES, watchTelemetryStacks, type TelemetryStackBridge } from "./error-reports-start";
import type { SdkReporter } from "./error-reports";
import type { SentryHandle } from "./sentry/sentry-start";
import { FLUSH_MS as TELEMETRY_FLUSH_MS, startWebTelemetry, type Measure } from "./web-telemetry";
import { runMbtAsync, type AsyncMbtModel } from "../test/mbt-engine";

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
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("defaults to keepalive=false for routine flushes and sets keepalive=true only when requested within TELEMETRY_KEEPALIVE_MAX_BYTES", async () => {
    const spy = vi.spyOn(apiMod, "api").mockResolvedValue({ enabled: true });
    const measures: Measure[] = [
      { name: "lcp", value: 1200 },
      { name: "inp", value: 90 },
      { name: "cls", value: 15 },
    ];
    await expect(sendWebMeasures(measures)).resolves.toBe(true);
    expect(spy).toHaveBeenLastCalledWith("/telemetry/web", {
      method: "POST",
      json: { measures },
      keepalive: false,
    });

    await expect(sendWebMeasures(measures, false)).resolves.toBe(true);
    expect(spy).toHaveBeenLastCalledWith("/telemetry/web", {
      method: "POST",
      json: { measures },
      keepalive: false,
    });

    await expect(sendWebMeasures(measures, true)).resolves.toBe(true);
    expect(spy).toHaveBeenLastCalledWith("/telemetry/web", {
      method: "POST",
      json: { measures },
      keepalive: true,
    });
  });

  it("disables keepalive even when requested if the serialized body exceeds TELEMETRY_KEEPALIVE_MAX_BYTES", async () => {
    const spy = vi.spyOn(apiMod, "api").mockResolvedValue({ enabled: true });
    const huge: Measure[] = Array.from({ length: 2_500 }, (_, i) => ({ name: "long_frame", value: 100 + i }));
    expect(new TextEncoder().encode(JSON.stringify({ measures: huge })).byteLength).toBeGreaterThan(TELEMETRY_KEEPALIVE_MAX_BYTES);
    await sendWebMeasures(huge, true);
    expect(spy).toHaveBeenCalledWith("/telemetry/web", expect.objectContaining({ keepalive: false }));
  });

  it("forwards startWebTelemetry's keepalive flag: false for periodic 60 s flushes, true for hide/pagehide flushes", async () => {
    vi.useFakeTimers();
    const spy = vi.spyOn(apiMod, "api").mockResolvedValue({ enabled: true });
    const observers = new Map<string, (entries: Array<PerformanceEntry & { interactionId?: number; value?: number; hadRecentInput?: boolean }>) => void>();
    let hideFn: (() => void) | null = null;
    const stop = startWebTelemetry({
      send: (measures, keepalive) => sendWebMeasures(measures, Boolean(keepalive)),
      enabled: () => true,
      navigation: () => undefined,
      observe: (type, onEntries) => {
        observers.set(type, onEntries);
        return () => observers.delete(type);
      },
      onHidden: (fn) => {
        hideFn = fn;
        return () => {
          hideFn = null;
        };
      },
    });

    // Periodic 60 s flush sends queued long frames with keepalive=false.
    observers.get("long-animation-frame")!([{ name: "long-animation-frame", entryType: "long-animation-frame", startTime: 100, duration: 120 } as PerformanceEntry]);
    await vi.advanceTimersByTimeAsync(TELEMETRY_FLUSH_MS);
    expect(spy).toHaveBeenCalledTimes(1);
    expect(spy).toHaveBeenLastCalledWith("/telemetry/web", {
      method: "POST",
      json: { measures: [{ name: "long_frame", value: 120 }] },
      keepalive: false,
    });

    // Hide/unload flush sends LCP/CLS with keepalive=true.
    observers.get("largest-contentful-paint")!([{ name: "", entryType: "largest-contentful-paint", startTime: 950, duration: 0 } as PerformanceEntry]);
    hideFn!();
    await Promise.resolve();
    expect(spy).toHaveBeenCalledTimes(2);
    expect(spy).toHaveBeenLastCalledWith("/telemetry/web", {
      method: "POST",
      json: {
        measures: [
          { name: "lcp", value: 950 },
          { name: "cls", value: 0 },
        ],
      },
      keepalive: true,
    });
    stop();
  });

  it("returns false when the server responds enabled=false", async () => {
    vi.spyOn(apiMod, "api").mockResolvedValue({ enabled: false });
    await expect(sendWebMeasures([{ name: "lcp", value: 500 }], true)).resolves.toBe(false);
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

  it("clears sdkFailed when telemetry_sdk toggles off and back on while loadRum is still in flight", async () => {
    let feats: string[] = ["telemetry_sdk", "telemetry_rum"];
    const listeners = new Set<() => void>();
    const notify = () => listeners.forEach((fn) => fn());
    const firstRum = deferred<(() => void) | null>();
    const secondRum = deferred<(() => void) | null>();
    let sdkCalls = 0;
    let rumCalls = 0;
    const rumStops: ReturnType<typeof vi.fn>[] = [];
    const sdkHandle = fakeSdkHandle("retry");

    const dispose = watchTelemetryStacks({
      features: () => feats,
      subscribe: (fn) => {
        listeners.add(fn);
        return () => listeners.delete(fn);
      },
      loadSdk: async () => {
        sdkCalls += 1;
        return sdkCalls === 1 ? null : sdkHandle;
      },
      loadRum: () => {
        rumCalls += 1;
        return rumCalls === 1 ? firstRum.promise : secondRum.promise;
      },
      onSdkChange: () => {},
    });

    await flushMicrotasks();
    // First loadSdk failed (sdkFailed=true), so reconciler is now awaiting firstRum.
    expect(sdkCalls).toBe(1);
    expect(rumCalls).toBe(1);

    // While firstRum is still pending, telemetry_sdk transiently turns off and back on.
    feats = ["telemetry_rum"];
    notify();
    feats = ["telemetry_sdk", "telemetry_rum"];
    notify();

    // When firstRum resolves, reconciler must fence it (needSdkFirst=true), retry loadSdk, then start secondRum.
    const staleRumStop = vi.fn();
    firstRum.resolve(staleRumStop);
    await flushMicrotasks();
    expect(staleRumStop).toHaveBeenCalledTimes(1);
    expect(sdkCalls).toBe(2);
    expect(rumCalls).toBe(2);

    const liveRumStop = vi.fn();
    rumStops.push(liveRumStop);
    secondRum.resolve(liveRumStop);
    await flushMicrotasks();
    expect(sdkHandle.stopped).toBe(false);
    expect(liveRumStop).toHaveBeenCalledTimes(0);

    dispose();
    expect(liveRumStop).toHaveBeenCalledTimes(1);
    expect(sdkHandle.stopped).toBe(true);
  });
});

describe("watchTelemetryStacks bounded seeded interleaving verification (MBT)", () => {
  type FeatureKey = "none" | "sdk" | "rum" | "both";
  type Action =
    | { type: "set_features"; value: FeatureKey }
    | { type: "notify" }
    | { type: "resolve_sdk_ok" }
    | { type: "resolve_sdk_null" }
    | { type: "reject_sdk" }
    | { type: "resolve_rum_ok" }
    | { type: "resolve_rum_null" }
    | { type: "reject_rum" }
    | { type: "sdk_self_stop" }
    | { type: "dispose" }
    | { type: "quiesce" };

  interface TrackedSdk extends SentryHandle {
    id: number;
    seq: number;
    stopped: boolean;
    stopCalls: number;
    setActive: (v: boolean) => void;
  }

  interface TrackedRum {
    id: number;
    seq: number;
    startedWithSdk: boolean;
    sdkActiveAtStart: boolean;
    stopped: boolean;
    stopCalls: number;
  }

  interface PendingSdk {
    id: number;
    d: ReturnType<typeof deferred<SentryHandle | null>>;
  }

  interface PendingRum {
    id: number;
    bridge: TelemetryStackBridge;
    d: ReturnType<typeof deferred<(() => void) | null>>;
  }

  interface HarnessState {
    feats: string[];
    disposed: boolean;
    refSdkFailed: boolean;
    refRumFailed: boolean;
    seq: number;
    nextId: number;
    listeners: Set<() => void>;
    dispose: () => void;
    installedSdk: SdkReporter | null;
    lastBridge: TelemetryStackBridge | null;
    allSdks: TrackedSdk[];
    liveSdks: Set<TrackedSdk>;
    allRums: TrackedRum[];
    liveRums: Set<TrackedRum>;
    pendingSdks: PendingSdk[];
    pendingRums: PendingRum[];
    unhandledRejections: unknown[];
  }

  const FEATURES: Record<FeatureKey, string[]> = {
    none: [],
    sdk: ["telemetry_sdk"],
    rum: ["telemetry_rum"],
    both: ["telemetry_sdk", "telemetry_rum"],
  };

  function createModel(): AsyncMbtModel<HarnessState, Action, { liveSdks: number; liveRums: number }> {
    const drain = async () => {
      for (let i = 0; i < 8; i++) await Promise.resolve();
    };

    const makeSdk = (s: HarnessState): TrackedSdk => {
      let alive = true;
      let stopped = false;
      const inst: TrackedSdk = {
        id: ++s.nextId,
        seq: ++s.seq,
        get stopped() {
          return stopped;
        },
        stopCalls: 0,
        setActive(v: boolean) {
          alive = v;
        },
        active: () => alive && !stopped,
        trace: () => (alive && !stopped ? { traceId: "a".repeat(32), parentSpanId: "b".repeat(16), sampled: true } : null),
        captureFetch: (run) => ({ result: run(), trace: alive && !stopped ? { traceId: "a".repeat(32), sampled: true } : null }),
        capture: () => {},
        crumb: () => {},
        stop() {
          inst.stopCalls += 1;
          stopped = true;
          alive = false;
          s.liveSdks.delete(inst);
        },
      };
      s.allSdks.push(inst);
      s.liveSdks.add(inst);
      return inst;
    };

    const makeRum = (s: HarnessState, bridge: TelemetryStackBridge): { inst: TrackedRum; stop: () => void } => {
      const soleSdk = s.liveSdks.size === 1 ? [...s.liveSdks][0]! : null;
      const inst: TrackedRum = {
        id: ++s.nextId,
        seq: ++s.seq,
        startedWithSdk: bridge.sdk(),
        sdkActiveAtStart: Boolean(soleSdk?.active()),
        stopped: false,
        stopCalls: 0,
      };
      s.allRums.push(inst);
      s.liveRums.add(inst);
      const stop = () => {
        inst.stopCalls += 1;
        inst.stopped = true;
        s.liveRums.delete(inst);
      };
      return { inst, stop };
    };

    return {
      name: "watchTelemetryStacks",
      async initial() {
        const s: HarnessState = {
          feats: [],
          disposed: false,
          refSdkFailed: false,
          refRumFailed: false,
          seq: 0,
          nextId: 0,
          listeners: new Set(),
          dispose: () => {},
          installedSdk: null,
          lastBridge: null,
          allSdks: [],
          liveSdks: new Set(),
          allRums: [],
          liveRums: new Set(),
          pendingSdks: [],
          pendingRums: [],
          unhandledRejections: [],
        };
        s.dispose = watchTelemetryStacks({
          features: () => s.feats,
          subscribe: (fn) => {
            s.listeners.add(fn);
            return () => s.listeners.delete(fn);
          },
          loadSdk: () => {
            const d = deferred<SentryHandle | null>();
            s.pendingSdks.push({ id: ++s.nextId, d });
            return d.promise;
          },
          loadRum: (bridge) => {
            s.lastBridge = bridge;
            const d = deferred<(() => void) | null>();
            s.pendingRums.push({ id: ++s.nextId, bridge, d });
            return d.promise;
          },
          onSdkChange: (sdk) => {
            s.installedSdk = sdk;
          },
        });
        await drain();
        return s;
      },
      actions(state, rng, stepIndex) {
        const out: Action[] = [];
        if (state.pendingSdks.length > 0) {
          out.push({ type: "resolve_sdk_ok" }, { type: "resolve_sdk_ok" }, { type: "resolve_sdk_null" }, { type: "reject_sdk" });
        }
        if (state.pendingRums.length > 0) {
          out.push({ type: "resolve_rum_ok" }, { type: "resolve_rum_ok" }, { type: "resolve_rum_null" }, { type: "reject_rum" });
        }
        if (!state.disposed) {
          for (const key of ["none", "sdk", "rum", "both"] as const) {
            out.push({ type: "set_features", value: key });
          }
          out.push({ type: "notify" });
          if (state.liveSdks.size > 0) out.push({ type: "sdk_self_stop" });
          if (stepIndex >= 25 && rng.bool(0.15)) out.push({ type: "dispose" });
          if (stepIndex % 9 === 8) out.push({ type: "quiesce" });
        } else if (out.length === 0) {
          // Even after disposal, keep verifying idempotent notify / no-op quiesce.
          out.push({ type: "quiesce" });
        }
        return out;
      },
      async step(state, action) {
        const settlePending = async (kind: "sdk" | "rum", mode: "ok" | "null" | "reject") => {
          if (kind === "sdk") {
            const p = state.pendingSdks.shift()!;
            if (mode === "ok") {
              p.d.resolve(makeSdk(state));
            } else {
              if (!state.disposed && state.feats.includes("telemetry_sdk")) state.refSdkFailed = true;
              if (mode === "null") p.d.resolve(null);
              else p.d.reject(new Error("sdk load failed"));
            }
          } else {
            const p = state.pendingRums.shift()!;
            if (mode === "ok") {
              p.d.resolve(makeRum(state, p.bridge).stop);
            } else {
              const stillWantRum = !state.disposed && state.feats.includes("telemetry_rum");
              const needSdkFirst = !state.disposed && state.feats.includes("telemetry_sdk") && state.liveSdks.size === 0 && !state.refSdkFailed;
              if (stillWantRum && !needSdkFirst) state.refRumFailed = true;
              if (mode === "null") p.d.resolve(null);
              else p.d.reject(new Error("rum load failed"));
            }
          }
          await drain();
        };

        switch (action.type) {
          case "set_features": {
            state.feats = FEATURES[action.value];
            if (!state.disposed) {
              if (!state.feats.includes("telemetry_sdk")) state.refSdkFailed = false;
              if (!state.feats.includes("telemetry_rum")) state.refRumFailed = false;
              state.listeners.forEach((fn) => fn());
            }
            await drain();
            break;
          }
          case "notify": {
            if (!state.disposed) state.listeners.forEach((fn) => fn());
            await drain();
            break;
          }
          case "resolve_sdk_ok":
            await settlePending("sdk", "ok");
            break;
          case "resolve_sdk_null":
            await settlePending("sdk", "null");
            break;
          case "reject_sdk":
            await settlePending("sdk", "reject");
            break;
          case "resolve_rum_ok":
            await settlePending("rum", "ok");
            break;
          case "resolve_rum_null":
            await settlePending("rum", "null");
            break;
          case "reject_rum":
            await settlePending("rum", "reject");
            break;
          case "sdk_self_stop": {
            for (const sdk of state.liveSdks) sdk.setActive(false);
            await drain();
            break;
          }
          case "dispose": {
            state.disposed = true;
            state.dispose();
            await drain();
            break;
          }
          case "quiesce": {
            let guard = 0;
            while ((state.pendingSdks.length > 0 || state.pendingRums.length > 0) && guard++ < 12) {
              if (state.pendingSdks.length > 0) await settlePending("sdk", "ok");
              if (state.pendingRums.length > 0) await settlePending("rum", "ok");
            }
            await drain();
            break;
          }
        }
        return { state, observed: { liveSdks: state.liveSdks.size, liveRums: state.liveRums.size } };
      },
      invariants({ stateAfter: s }) {
        const errs: string[] = [];
        if (s.liveSdks.size > 1) errs.push(`multiple live SDK instances: ${s.liveSdks.size}`);
        if (s.liveRums.size > 1) errs.push(`multiple live RUM instances: ${s.liveRums.size}`);
        if (s.pendingSdks.length + s.pendingRums.length > 1) {
          errs.push(`concurrent async loads: pendingSdks=${s.pendingSdks.length}, pendingRums=${s.pendingRums.length}`);
        }
        for (const sdk of s.allSdks) {
          if (sdk.stopCalls > 1) errs.push(`sdk #${sdk.id} stopped ${sdk.stopCalls} times`);
        }
        for (const rum of s.allRums) {
          if (rum.stopCalls > 1) errs.push(`rum #${rum.id} stopped ${rum.stopCalls} times`);
        }
        const liveSdk = s.liveSdks.size === 1 ? [...s.liveSdks][0]! : null;
        const liveRum = s.liveRums.size === 1 ? [...s.liveRums][0]! : null;
        if (s.installedSdk !== liveSdk) {
          errs.push(`onSdkChange drift: installed=${s.installedSdk ? "set" : "null"} vs liveSdk=${liveSdk ? "set" : "null"}`);
        }
        if (s.lastBridge && s.lastBridge.sdk() !== Boolean(liveSdk?.active())) {
          errs.push(`bridge.sdk()=${s.lastBridge.sdk()} !== liveSdk.active()=${Boolean(liveSdk?.active())}`);
        }
        if (liveSdk && liveRum) {
          if (liveRum.seq <= liveSdk.seq) {
            errs.push(`fetch-hook order violated: rum seq ${liveRum.seq} <= sdk seq ${liveSdk.seq}`);
          }
          if (liveRum.startedWithSdk !== liveRum.sdkActiveAtStart) {
            errs.push(`rum observed sdk=${liveRum.startedWithSdk} at start, expected ${liveRum.sdkActiveAtStart}`);
          }
        }
        if (s.disposed) {
          if (s.liveSdks.size !== 0 || s.liveRums.size !== 0 || s.installedSdk !== null) {
            errs.push(`leaked handle after dispose: liveSdks=${s.liveSdks.size}, liveRums=${s.liveRums.size}`);
          }
        } else if (s.pendingSdks.length === 0 && s.pendingRums.length === 0) {
          const wantSdk = s.feats.includes("telemetry_sdk");
          const wantRum = s.feats.includes("telemetry_rum");
          if (wantSdk && !s.refSdkFailed && !liveSdk) errs.push("quiescent: expected live SDK");
          if (!wantSdk && liveSdk) errs.push("quiescent: unexpected live SDK");
          if (wantRum && !s.refRumFailed && !liveRum) errs.push("quiescent: expected live RUM");
          if (!wantRum && liveRum) errs.push("quiescent: unexpected live RUM");
        }
        return errs;
      },
    };
  }

  it("holds serialization, fetch-hook order, stale-completion fencing, and quiescent convergence across 40 deterministic seeds", async () => {
    const model = createModel();
    for (let seed = 1; seed <= 40; seed++) {
      const result = await runMbtAsync(model, seed, { steps: 45 });
      expect(result.ok, result.violation ? `seed=${seed} step=${result.violation.stepIndex} action=${JSON.stringify(result.violation.action)}: ${result.violation.invariant}` : undefined).toBe(true);
    }
  });
});
