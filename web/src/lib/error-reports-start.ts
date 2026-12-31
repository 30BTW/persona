// Wires the page's error reporter (lib/error-reports.ts) to the hub: reports go to POST /api/v1/error-reports, and the
// hello's `features` say whether to send them at all. A frozen page (lib/freeze-watch.ts) uses the same gate, and the
// page's own timings (lib/web-telemetry.ts) the hello's `telemetry`, and its operations (lib/rum/rum.ts) `telemetry_rum`.
// While the hello has `telemetry_sdk`, the Sentry SDK (lib/sentry/sentry-start.ts) takes the page's errors instead of the
// error reports, and its page loads and requests instead of lib/rum/'s page views and request spans.
import { api, ApiError } from "./api";
import { ERROR_REPORTS_FEATURE, opCrumb, pathPattern, reportFreeze, scrubText, setErrorContext, setFreezeDropListener, setSdkReporter, startErrorReports, type SdkReporter, type SendResult } from "./error-reports";
import { startFreezeWatch } from "./freeze-watch";
import { devModeSince, watchSockets } from "./dev-probe";
import type { ErrorReport } from "./extension-wire";
import { uuid } from "./format";
import type { SdkTraceBridge } from "./rum/rum";
import type { SentryHandle } from "./sentry/sentry-start";
import { getState, subscribe } from "./store";
import type { Measure } from "./web-telemetry";

/** Browser keepalive requests share a 64 KiB cap; leave headroom for headers and framing. */
export const TELEMETRY_KEEPALIVE_MAX_BYTES = 60_000;

export async function sendErrorReports(reports: ErrorReport[]): Promise<SendResult> {
  try {
    const r = await api<{ enabled?: boolean }>("/error-reports", { method: "POST", json: { reports } });
    return { ok: true, enabled: r.enabled !== false };
  } catch (e) {
    return { ok: false, status: e instanceof ApiError ? e.status : 0 };
  }
}

export async function sendWebMeasures(measures: Measure[], keepalive = false): Promise<boolean> {
  const bytes = new TextEncoder().encode(JSON.stringify({ measures })).byteLength;
  const r = await api<{ enabled?: boolean }>("/telemetry/web", {
    method: "POST",
    json: { measures },
    keepalive: keepalive && bytes <= TELEMETRY_KEEPALIVE_MAX_BYTES,
  });
  return r.enabled !== false;
}

export interface TelemetryStackBridge {
  sdk: () => boolean;
  sdkTrace: SdkTraceBridge;
}

export interface TelemetryStackDeps {
  features: () => readonly string[];
  subscribe: (fn: () => void) => () => void;
  loadSdk: () => Promise<SentryHandle | null>;
  loadRum: (bridge: TelemetryStackBridge) => Promise<(() => void) | null>;
  onSdkChange: (sdk: SdkReporter | null) => void;
}

/**
 * Coordinates the Sentry SDK (`telemetry_sdk`) and page RUM (`telemetry_rum`) lifecycles deterministically:
 * - When both are enabled, Sentry initializes first (so its fetch instrumentation wraps inner and `sdk()` is true
 *   before RUM attaches its outer fetch hook and trace bridge), avoiding duplicate fetch hooks or conflicting `traceparent`.
 * - If RUM was already running and `telemetry_sdk` turns on later, RUM stops first so Sentry hooks fetch before RUM restarts.
 * - Rapid feature toggles are serialized through a single reconciler loop; stale async completions are stopped immediately.
 */
export function watchTelemetryStacks(deps: TelemetryStackDeps): () => void {
  let sdkHandle: SentryHandle | null = null;
  let rumStop: (() => void) | null = null;
  let sdkFailed = false;
  let rumFailed = false;
  let reconciling = false;
  let pending = false;
  let disposed = false;

  const bridge: TelemetryStackBridge = {
    sdk: () => Boolean(sdkHandle?.active()),
    sdkTrace: {
      trace: (kind) => (sdkHandle?.active() ? sdkHandle.trace(kind) : null),
      captureFetch: (run) => (sdkHandle?.active() ? sdkHandle.captureFetch(run) : { result: run(), trace: null }),
    },
  };

  const stopRumNow = () => {
    if (!rumStop) return;
    const stop = rumStop;
    rumStop = null;
    try {
      stop();
    } catch {
      // stopping goes on
    }
  };

  const stopSdkNow = () => {
    if (!sdkHandle) return;
    const h = sdkHandle;
    sdkHandle = null;
    deps.onSdkChange(null);
    try {
      h.stop();
    } catch {
      // stopping goes on
    }
  };

  const reconcile = async () => {
    if (reconciling) {
      pending = true;
      return;
    }
    reconciling = true;
    try {
      while (!disposed) {
        pending = false;
        const feats = deps.features();
        const wantSdk = feats.includes("telemetry_sdk");
        const wantRum = feats.includes("telemetry_rum");
        if (!wantSdk) sdkFailed = false;
        if (!wantRum) rumFailed = false;

        // Unhook RUM before starting Sentry so Sentry always wraps fetch inner and RUM wraps fetch outer.
        if (rumStop && (!wantRum || (wantSdk && !sdkHandle && !sdkFailed))) {
          stopRumNow();
        }

        if (!wantSdk && sdkHandle) {
          stopSdkNow();
        }

        if (wantSdk && !sdkHandle && !sdkFailed) {
          const h = await deps.loadSdk().catch(() => null);
          if (disposed || !deps.features().includes("telemetry_sdk")) {
            h?.stop();
            pending = true;
            continue;
          }
          if (h) {
            sdkHandle = h;
            deps.onSdkChange(h);
          } else {
            sdkFailed = true;
          }
          if (pending) continue;
        }

        if (wantRum && !rumStop && !rumFailed) {
          const stopRum = await deps.loadRum(bridge).catch(() => null);
          const nowFeats = deps.features();
          const stillWantRum = !disposed && nowFeats.includes("telemetry_rum");
          const needSdkFirst = !disposed && nowFeats.includes("telemetry_sdk") && !sdkHandle && !sdkFailed;
          if (!stillWantRum || needSdkFirst) {
            stopRum?.();
            pending = true;
            continue;
          }
          if (stopRum) rumStop = stopRum;
          else rumFailed = true;
        }

        if (!pending) break;
      }
    } finally {
      reconciling = false;
    }
  };

  const trigger = () => {
    if (disposed) return;
    const feats = deps.features();
    if (!feats.includes("telemetry_sdk")) sdkFailed = false;
    if (!feats.includes("telemetry_rum")) rumFailed = false;
    void reconcile();
  };
  const unsub = deps.subscribe(trigger);
  trigger();
  return () => {
    disposed = true;
    unsub();
    stopRumNow();
    stopSdkNow();
  };
}

export function startDiagnostics() {
  startErrorReports({
    send: sendErrorReports,
    subscribe,
    features: () => {
      const s = getState();
      return { online: s.conn === "online", features: s.features };
    },
    uuid,
  });

  // After the reporter, so a hello applies the feature before the watch starts and a buffered freeze can be queued.
  // A warning still in the queue when the feature turns off did not count: watch again if it comes back.
  const watchFreezes = startFreezeWatch({
    subscribe,
    enabled: () => getState().features.includes(ERROR_REPORTS_FEATURE),
    report: reportFreeze,
  });
  setFreezeDropListener(() => watchFreezes.rearm());

  // The page's own timings, only while the hello says `telemetry` (lib/web-telemetry.ts, loaded then and not before).
  let telemetry = false;
  const startTelemetry = () => {
    if (telemetry || !getState().features.includes("telemetry")) return;
    telemetry = true;
    void import("./web-telemetry")
      .then((m) =>
        m.startWebTelemetry({
          send: (measures, keepalive) => sendWebMeasures(measures, Boolean(keepalive)),
          enabled: () => getState().features.includes(m.TELEMETRY_FEATURE),
        }),
      )
      .catch(() => {});
  };
  startTelemetry();
  subscribe(startTelemetry);

  // Coordinate Sentry SDK (`telemetry_sdk`) and page RUM (`telemetry_rum`) so Sentry initializes before RUM hooks
  // fetch and both stacks share a single trace bridge without duplicate fetch wrappers or conflicting traceparent.
  watchTelemetryStacks({
    features: () => getState().features,
    subscribe,
    loadSdk: () => import("./sentry/sentry-start").then((m) => m.startSentry({ pathPattern, scrubText })),
    loadRum: (bridge) => import("./rum/rum-start").then((m) => m.startPageRum({ pathPattern, crumb: opCrumb, errorContext: setErrorContext, ...bridge })),
    onSdkChange: setSdkReporter,
  });

  // Developing Persona (docs/operations/developing-persona.md): wrap the socket before the app opens it and load the recorder.
  if (devModeSince()) {
    watchSockets();
    void import("./dev-mode").then((m) => m.startDevMode());
  }
}
