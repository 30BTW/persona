// The Sentry SDK in the web app (docs/web/web.md "Sentry SDK"): lib/error-reports-start.ts loads this chunk only while
// the hello's `features` has `telemetry_sdk`, after the first screen, and stops it when a hello no longer says it. The
// SDK posts its envelopes through the app's own API client to the Persona server (POST /api/v1/telemetry/envelope,
// docs/protocol/protocol.md "Sentry SDK envelopes"), which forwards them to the operator's Sentry-compatible backend:
// the page has neither its address nor its key, only a placeholder DSN the server drops.
//
// It traces page loads, navigations, the app's own API requests (with `traceparent`, so the server continues the same
// trace), Web Vitals, interactions (INP), long tasks and long animation frames, every resource the page loads, user
// timing marks and element timing, back/forward cache restores, and a streamed response until its body is in, at the
// server's own trace ratio. Each request span and each trace's root span carries the connection as the browser says it,
// and a request its sizes and two response headers (lib/sentry/net.ts). It reports an API request the server answered
// with a 5xx, and the browser's own reports (deprecations, interventions, crashes). It takes the page's errors from
// lib/error-hook.ts's listeners (lib/error-reports.ts hands them over while it runs), so they are reported once, here,
// and not to the server's error reports. It records a masked replay of the whole page (lib/sentry/sentry-replay.ts, its
// own chunk) and, where the hub's Document-Policy allows the JS Self-Profiling API (Chromium), profiles the page from the
// start until it closes, slow or not, inside a trace or not. Everything passes lib/sentry/scrub.ts first: no body, no
// cookie, a header only from REQUEST_HEADERS and RESPONSE_HEADERS, every URL as its template.
// Never throws.
import {
  addBreadcrumb,
  bfcacheMetricsIntegration,
  breadcrumbsIntegration,
  browserProfilingIntegration,
  browserSessionIntegration,
  browserTracingIntegration,
  captureException,
  close,
  createTransport,
  dedupeIntegration,
  elementTimingIntegration,
  eventFiltersIntegration,
  fetchStreamPerformanceIntegration,
  functionToStringIntegration,
  getActiveSpan,
  getClient,
  getCurrentScope,
  getRootSpan,
  httpClientIntegration,
  httpContextIntegration,
  init,
  linkedErrorsIntegration,
  metrics,
  reportingObserverIntegration,
  spanStreamingIntegration,
  spanToJSON,
  startInactiveSpan,
  uiProfiler,
  userTimingIntegration,
  type BrowserOptions,
  type SeverityLevel,
} from "@sentry/react";
import { registeredModules } from "../../core/module-host";
import { api, ApiError } from "../api";
import { BASE, stripBase } from "../base";
import { parse } from "../router";
import { entryBuild, pageType, regionOf, testidOp } from "../rum/names";
import { pageLife } from "../rum/page-life";
import type { SdkTraceContext } from "../rum/rum";
import { newTraceId } from "../rum/trace";
import { awayAttributes, connectionAttributes, loadAttributes, ResourceSizes, responseHeaderAttributes } from "./net";
import { FOREIGN_USER_TIMING, HEALTH_MARK_PREFIX, REQUEST_HEADERS, RESPONSE_HEADERS, safeHealthDetail, safeHealthEnum, scrubBreadcrumb, scrubEvent, scrubMetric, scrubSpan, type Scrubbers } from "./scrub";
import { prepareEnvelope, startScrubWorker, stopScrubWorker } from "./scrub-worker";
export { HEALTH_MARK_PREFIX, safeHealthDetail };

export const SDK_FEATURE = "telemetry_sdk";
/** The forwarding route, under the API (api() adds /api/v1). */
export const TUNNEL_PATH = "/telemetry/envelope";
/** A DSN the SDK needs in order to start; the Persona server drops it from every envelope and uses the backend's. */
export const PLACEHOLDER_DSN = "https://web@persona.invalid/1";
/** The page's own reports are no request of the app's. */
const OWN_REPORTS = /\/api\/v1\/(?:telemetry\/|error-reports)/;
/** The app's own API requests, its reports left out: what is traced, and a 5xx of which is reported. */
const apiRequests = () => new RegExp(`^(?:${escapeRegExp(location.origin)})?${escapeRegExp(BASE)}/api/v1/(?!telemetry/|error-reports)`);
/** A body this big or smaller may go with keepalive as the page is hidden (the browser's limit is 64 KB in all). */
const KEEPALIVE_MOST = 60_000;
/** How often the profiler hands over a chunk and starts the next. The SDK gives each JS profiler room for 3,000 samples
 *  (30 s at its 10 ms interval) but only rotates them every 60 s, so on its own each minute's chunk stops sampling after
 *  about half a minute (measured on the mock data at CPU 4x: 32 to 40 s of every 60). Rotating sooner keeps it whole. */
const PROFILE_CHUNK_MS = 25_000;

/** What the transport sends for an envelope: replay recordings scrubbed, and gzipped when it is big; null: not sent. */
function prepared(body: string | Uint8Array, s: Scrubbers) {
  return prepareEnvelope(body, s);
}

/**
 * The SDK streams spans (`traceLifecycle: "stream"`, its default) and, left as it is, sends a trace's spans 500 ms after
 * each segment ends. A request the page makes outside a page load or a navigation is a segment of its own, so that is
 * an envelope per request, and a busy minute ran into the server's 120 envelopes a minute (#38015). Without
 * `flushOnSegmentEnd` a trace's spans go every 5 s, or at 1,000 spans or 5 MB; the SDK still sends what it holds when the
 * page is hidden (its client flushes on `visibilitychange`, browserTracingIntegration on `pagehide`).
 */
export function spanStreaming() {
  return spanStreamingIntegration({ flushOnSegmentEnd: false });
}

/** Max duration (ms) a background trace bucket groups standalone requests after pageload/navigation ends. */
export const BACKGROUND_TRACE_WINDOW_MS = 60_000;
/** Max standalone spans grouped into a single background trace bucket before rolling to a new trace_id. */
export const BACKGROUND_TRACE_MAX_SPANS = 50;

/**
 * After a pageload or navigation idle span ends, `@sentry/browser` keeps that route's `trace_id` on the current scope's
 * propagation context until the next URL navigation. On a long-lived SPA tab, background polling and refreshes would all
 * pile into that initial `trace_id` for hours. Rotating standalone root spans (those with no `parentSpan`, leaving late
 * Web Vitals attached to their route span) into bounded background trace buckets stops mega-traces while keeping the 5 s
 * `SpanBuffer` batching (#38015) intact. Must be registered before `browserTracingIntegration`.
 */
export interface BackgroundTraceRolloverIntegration {
  name: string;
  setup(client: NonNullable<ReturnType<typeof getClient>>): void;
  /** Returns and aligns the active post-idle background trace bucket when a route trace is sealed; null otherwise. */
  currentTrace(scope: ReturnType<typeof getCurrentScope>, tracesSampleRate: number): { traceId: string; sampled: boolean } | null;
}

export function backgroundTraceRollover(opts?: {
  windowMs?: number;
  maxSpans?: number;
  now?: () => number;
  traceId?: () => string;
  sampleRand?: () => number;
}): BackgroundTraceRolloverIntegration {
  const windowMs = opts?.windowMs ?? BACKGROUND_TRACE_WINDOW_MS;
  const maxSpans = opts?.maxSpans ?? BACKGROUND_TRACE_MAX_SPANS;
  const now = opts?.now ?? (() => Date.now());
  const traceId = opts?.traceId ?? newTraceId;
  const sampleRand = opts?.sampleRand ?? Math.random;
  let activeRouteTraceId: string | null = null;
  let sealedTraceId: string | null = null;
  let bucket: { id: string; startedAt: number; spans: number; sampleRand: number } | null = null;

  const ensureBucket = (scope: ReturnType<typeof getCurrentScope>, increment: boolean): { id: string; sampleRand: number } | null => {
    if (!sealedTraceId) return null;
    const ctx = scope.getPropagationContext();
    // Leave explicit third-party or manual trace contexts alone.
    if (ctx.traceId !== sealedTraceId && ctx.traceId !== bucket?.id) return null;
    const t = now();
    if (!bucket || t - bucket.startedAt >= windowMs || bucket.spans >= maxSpans) {
      bucket = { id: traceId(), startedAt: t, spans: 0, sampleRand: sampleRand() };
    }
    if (increment) bucket.spans += 1;
    scope.setPropagationContext({ traceId: bucket.id, sampleRand: bucket.sampleRand });
    return { id: bucket.id, sampleRand: bucket.sampleRand };
  };

  return {
    name: "PersonaBackgroundTraceRollover",
    setup(client: NonNullable<ReturnType<typeof getClient>>) {
      const clearRoute = () => {
        activeRouteTraceId = null;
        sealedTraceId = null;
        bucket = null;
      };
      client.on("startPageLoadSpan", clearRoute);
      client.on("startNavigationSpan", (_startOpts, navOpts) => {
        if (navOpts?.isRedirect) return;
        clearRoute();
      });
      client.on("spanStart", (span) => {
        const j = spanToJSON(span);
        const op = j.attributes?.["sentry.op"];
        if ((op === "pageload" || op === "navigation") && getRootSpan(span) === span) {
          activeRouteTraceId = j.trace_id || null;
          sealedTraceId = null;
          bucket = null;
        }
      });
      client.on("beforeIdleSpanEnd", (span) => {
        const j = spanToJSON(span);
        const op = j.attributes?.["sentry.op"];
        if (op !== "pageload" && op !== "navigation") return;
        if (!j.trace_id || j.trace_id !== activeRouteTraceId) return;
        sealedTraceId = j.trace_id;
        activeRouteTraceId = null;
        bucket = null;
      });
      client.on("prepareSpanScope", ({ scope, parentSpan }) => {
        if (parentSpan) return;
        ensureBucket(scope, true);
      });
    },
    currentTrace(scope, tracesSampleRate) {
      const b = ensureBucket(scope, false);
      if (!b) return null;
      return { traceId: b.id, sampled: b.sampleRand < tracesSampleRate };
    },
  };
}

/** Monotonic watermark of the highest `PerformanceMark.startTime` already bridged on this page, preventing duplicate
 *  re-emission of buffered historical health marks if `telemetry_sdk` is toggled off and on again within one tab. */
let lastHealthMarkAt = -1;

/** Test hook to reset the module-level health mark watermark between test cases. */
export function resetHealthWatermarkForTest(): void {
  lastHealthMarkAt = -1;
}

/**
 * Observes `performance.mark("persona.health.*")` entries (including buffered ones emitted before this chunk loaded)
 * and bridges them to Sentry as breadcrumbs + low-cardinality counter/distribution metrics. Zero coupling from monitor
 * modules back to Sentry.
 */
export function watchHealthMarks(opts?: {
  Observer?: typeof PerformanceObserver;
  onBreadcrumb?: (crumb: { category: string; message: string; level: SeverityLevel; data: Record<string, string | number> }) => void;
  onMetric?: (name: string, attributes: Record<string, string>) => void;
  onDistribution?: (name: string, value: number, attributes: Record<string, string>) => void;
}): () => void {
  const Obs = opts?.Observer ?? (typeof PerformanceObserver === "function" ? PerformanceObserver : undefined);
  if (!Obs) return () => {};
  const onBreadcrumb = opts?.onBreadcrumb ?? ((crumb) => addBreadcrumb(crumb));
  const onMetric = opts?.onMetric ?? ((name, attributes) => metrics.count(name, 1, { attributes }));
  const onDistribution = opts?.onDistribution ?? ((name, value, attributes) => metrics.distribution(name, value, { unit: "millisecond", attributes }));
  // Entries at or before `floor` were already bridged by a prior SDK run on this page.
  const floor = lastHealthMarkAt;
  let observer: PerformanceObserver | null = null;
  try {
    observer = new Obs((list) => {
      for (const entry of list.getEntries()) {
        if (!entry.name.startsWith(HEALTH_MARK_PREFIX)) continue;
        const at = typeof entry.startTime === "number" && Number.isFinite(entry.startTime) ? entry.startTime : -1;
        if (at >= 0 && at <= floor) continue;
        if (at > lastHealthMarkAt) lastHealthMarkAt = at;
        const data = safeHealthDetail((entry as PerformanceMark).detail);
        const enumAttrs = safeHealthEnum(data);
        try {
          onBreadcrumb({ category: "persona.health", message: entry.name, level: "warning", data });
        } catch {
          // health telemetry must never throw
        }
        try {
          onMetric(entry.name, enumAttrs);
        } catch {
          // health telemetry must never throw
        }
        for (const key of ["duration_ms", "stall_ms"] as const) {
          const val = data[key];
          if (typeof val === "number") {
            try {
              onDistribution(`${entry.name}.${key}`, val, enumAttrs);
            } catch {
              // health telemetry must never throw
            }
          }
        }
      }
    });
    observer.observe({ type: "mark", buffered: true });
  } catch {
    observer?.disconnect();
    observer = null;
  }
  return () => {
    try {
      observer?.disconnect();
    } catch {
      // ignore
    }
    observer = null;
  };
}

/** Prefix of app-owned user timing marks and measures bridged directly by `watchUserMeasures` instead of
 *  `userTimingIntegration`, because `userTimingIntegration` only drains marks/measures at pageload/navigation
 *  `beforeIdleSpanEnd` and drops everything emitted after idle timeout or during in-page tab switches. */
export const POST_IDLE_USER_MEASURE_PREFIX = "persona.";
/** Ignore pattern passed to `userTimingIntegration` so `persona.*` marks/measures are never double-reported. */
export const POST_IDLE_USER_TIMING = /^persona\./;
/** Strict allowlist for app-owned `persona.*` timing names (excluding `persona.health.*` handled by `watchHealthMarks`):
 *  only static lowercase dot-separated segments, never user content, paths, or dynamic IDs. */
export const ALLOWED_USER_TIMING_NAME = /^persona\.(?!health\.)[a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_-]{1,24}){1,4}$/;
const MAX_USER_TIMING_NAME_LEN = 64;

/** Returns true iff `name` is a static, privacy-safe `persona.*` user timing mark or measure (excluding `persona.health.*`). */
export function isAllowedUserTimingName(name: string): boolean {
  if (!name || name.length > MAX_USER_TIMING_NAME_LEN || !ALLOWED_USER_TIMING_NAME.test(name)) return false;
  // Block dynamic numeric IDs embedded in mark/measure names.
  let digits = 0;
  for (let i = 0; i < name.length; i++) {
    const c = name.charCodeAt(i);
    if (c >= 48 && c <= 57 && ++digits >= 3) return false;
  }
  return true;
}

/** Exact object-identity sets of `PerformanceEntry` instances already bridged on this page, so overlapping measures
 *  or entries sharing a clamped timestamp are never dropped or duplicated across buffered replays. */
let seenUserMeasures = new WeakSet<PerformanceEntry>();
let seenUserMarks = new WeakSet<PerformanceEntry>();
/** Monotonic watermarks of the highest bridged completion time (`measure`) and `startTime` (`mark`) on this page,
 *  used as a fallback if a replayed entry does not preserve object identity. */
let lastUserMeasureEndAt = -1;
let lastUserMarkAt = -1;

/** Test hook to reset the module-level user timing watermarks and seen-entry sets between test cases. */
export function resetUserMeasureWatermarkForTest(): void {
  seenUserMeasures = new WeakSet<PerformanceEntry>();
  seenUserMarks = new WeakSet<PerformanceEntry>();
  lastUserMeasureEndAt = -1;
  lastUserMarkAt = -1;
}

/**
 * Observes allowlisted `persona.*` performance measures and marks (including buffered ones, excluding `persona.health.*`)
 * and emits standard Sentry `measure` / `mark` spans (+ millisecond distribution metrics for measures) even after the
 * current route's idle span has ended or during in-page tab switches. Never forwards `entry.detail`.
 */
export function watchUserMeasures(opts?: {
  Observer?: typeof PerformanceObserver;
  timeOriginMs?: () => number;
  onSpan?: (span: { name: string; op?: "measure" | "mark"; startSec: number; endSec: number; attributes: Record<string, string> }) => void;
  onDistribution?: (name: string, value: number, attributes: Record<string, string>) => void;
}): () => void {
  const Obs = opts?.Observer ?? (typeof PerformanceObserver === "function" ? PerformanceObserver : undefined);
  if (!Obs) return () => {};
  const timeOriginMs =
    opts?.timeOriginMs ??
    (() =>
      typeof performance !== "undefined" && typeof performance.timeOrigin === "number" && Number.isFinite(performance.timeOrigin)
        ? performance.timeOrigin
        : Date.now() - (typeof performance !== "undefined" ? performance.now() : 0));
  const onSpan =
    opts?.onSpan ??
    (({ name, op, startSec, endSec, attributes }) => {
      const span = startInactiveSpan({ name, op: op ?? "measure", startTime: startSec, attributes });
      span.end(endSec);
    });
  const onDistribution =
    opts?.onDistribution ?? ((name, value, attributes) => metrics.distribution(name, value, { unit: "millisecond", attributes }));
  const measureFloor = lastUserMeasureEndAt;
  const markFloor = lastUserMarkAt;
  const observers: PerformanceObserver[] = [];

  const observeType = (type: "measure" | "mark") => {
    let observer: PerformanceObserver | null = null;
    try {
      observer = new Obs((list) => {
        for (const entry of list.getEntries()) {
          if (!isAllowedUserTimingName(entry.name)) continue;
          const at = typeof entry.startTime === "number" && Number.isFinite(entry.startTime) ? entry.startTime : -1;
          const originMs = timeOriginMs();
          const baseMs = Math.max(0, at);
          if (type === "measure") {
            if (seenUserMeasures.has(entry)) continue;
            const durationMs = typeof entry.duration === "number" && Number.isFinite(entry.duration) && entry.duration >= 0 ? entry.duration : 0;
            const endAt = at >= 0 ? at + durationMs : -1;
            if (endAt >= 0 && endAt <= measureFloor) continue;
            seenUserMeasures.add(entry);
            if (endAt > lastUserMeasureEndAt) lastUserMeasureEndAt = endAt;
            const startSec = (originMs + baseMs) / 1_000;
            const endSec = (originMs + baseMs + durationMs) / 1_000;
            const attributes = { "sentry.origin": "auto.browser.user_timing.measure" };
            try {
              onSpan({ name: entry.name, op: "measure", startSec, endSec, attributes });
            } catch {
              // user timing telemetry must never throw
            }
            try {
              onDistribution(entry.name, Math.round(durationMs), attributes);
            } catch {
              // user timing telemetry must never throw
            }
          } else {
            if (seenUserMarks.has(entry)) continue;
            if (at >= 0 && at <= markFloor) continue;
            seenUserMarks.add(entry);
            if (at > lastUserMarkAt) lastUserMarkAt = at;
            const startSec = (originMs + baseMs) / 1_000;
            const attributes = { "sentry.origin": "auto.browser.user_timing.mark" };
            try {
              onSpan({ name: entry.name, op: "mark", startSec, endSec: startSec, attributes });
            } catch {
              // user timing telemetry must never throw
            }
          }
        }
      });
      observer.observe({ type, buffered: true });
      observers.push(observer);
    } catch {
      try {
        observer?.disconnect();
      } catch {
        // ignore
      }
    }
  };

  observeType("measure");
  observeType("mark");
  return () => {
    for (const o of observers) {
      try {
        o.disconnect();
      } catch {
        // ignore
      }
    }
    observers.length = 0;
  };
}

/** What the page hands the SDK: the error reporter's scrubbing (passed in so this chunk shares none of its code). */
export interface SentryDeps {
  pathPattern(path: string): string;
  scrubText(text: string): string;
}

/** The running SDK: where the page's errors and its operations' breadcrumbs go, how RUM links traces, and how to stop it. */
export interface SentryHandle {
  active(): boolean;
  trace(forKind: "op" | "view"): SdkTraceContext | null;
  captureFetch<T>(run: () => T): { result: T; trace: SdkTraceContext | null };
  capture(error: unknown, how: { mechanism?: string; level?: SeverityLevel; componentStack?: string | null }): void;
  crumb(category: string, message: string, level: SeverityLevel): void;
  stop(): void;
}

function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** A page's type from a URL or a path, as lib/rum/ names it. */
function pageOf(url: string): string {
  try {
    const u = new URL(url, location.href);
    const search = u.search.replace(/^\?/, "");
    return pageType(parse(stripBase(u.pathname), search, u.hash), search, registeredModules().map((m) => m.id));
  } catch {
    return "other";
  }
}

/** The SDK's transport: each envelope through api(), which carries the device's credentials; the server's 429 and its
 *  Retry-After back off the SDK, and `{"enabled": false}` stops it. */
function apiTransport(off: () => void, s: Scrubbers): NonNullable<BrowserOptions["transport"]> {
  return (options) =>
    createTransport(options, async ({ body }) => {
      const out = await prepared(body, s).catch(() => null);
      if (!out) return { statusCode: 200 }; // dropped on purpose: the SDK must not try it again
      try {
        const r = await api<{ enabled?: boolean }>(TUNNEL_PATH, {
          method: "POST",
          body: out.body,
          headers: out.gzip ? { "Content-Type": "text/plain;charset=UTF-8", "Content-Encoding": "gzip" } : { "Content-Type": "text/plain;charset=UTF-8" },
          keepalive: out.size <= KEEPALIVE_MOST,
        });
        if (r?.enabled === false) off();
        return { statusCode: 200 };
      } catch (e) {
        if (!(e instanceof ApiError)) throw e; // no answer: the SDK counts it as a network error
        // the Persona server could not reach its backend: no answer either, which a replay sends again (after 5, 10 and
        // 30 s), where for a status it ends for good (extmgr/sdk_envelope.go: 502 is for an SDK to try again)
        if (e.status === 502) throw e;
        return { statusCode: e.status, headers: { "retry-after": e.retryAfter === undefined ? null : String(e.retryAfter), "x-sentry-rate-limits": null } };
      }
    });
}

/** The share of traces the Persona server keeps of those it starts (its answer's trace_ratio); 0 while it sends none. */
async function traceRatio(): Promise<number> {
  try {
    const r = await api<{ enabled?: boolean; trace_ratio?: number }>("/telemetry/web", { method: "POST", json: { spans: [] } });
    const ratio = r?.trace_ratio;
    return r?.enabled !== false && typeof ratio === "number" && ratio >= 0 && ratio <= 1 ? ratio : 0;
  } catch {
    return 0;
  }
}

/** Starts the SDK; null when it cannot start. */
export async function startSentry(deps: SentryDeps): Promise<SentryHandle | null> {
  try {
    const ratio = await traceRatio();
    const scrubbers: Scrubbers = {
      pathPattern: deps.pathPattern,
      scrubText: deps.scrubText,
      page: pageOf,
      control: (el) => testidOp(el) ?? regionOf(el),
      origin: location.origin,
      base: BASE,
    };
    const build = entryBuild(Array.from(document.querySelectorAll<HTMLScriptElement>('script[type="module"][src]'), (s) => s.src), location.href);
    let stopped = false;
    let stopReplay: (() => void) | null = null;
    let stopHealth: (() => void) | null = null;
    let stopMeasures: (() => void) | null = null;
    let rotate: ReturnType<typeof setInterval> | undefined;
    let lastRouteSpan: { traceId: string; spanId: string; sampled: boolean } | null = null;
    const captureStack: Array<SdkTraceContext | null> = [];
    const rollover = backgroundTraceRollover();
    const recordRouteSpan = (span: ReturnType<typeof getActiveSpan>) => {
      if (!span) return;
      const root = getRootSpan(span);
      const j = spanToJSON(root);
      const op = j.attributes?.["sentry.op"];
      if ((op === "pageload" || op === "navigation") && j.trace_id && j.span_id) {
        lastRouteSpan = { traceId: j.trace_id, spanId: j.span_id, sampled: root.isRecording() };
      }
    };
    const sizes = new ResourceSizes();
    // when each request started on the page's clock, for its awayAttributes
    const requestStarts = new WeakMap<object, number>();
    startScrubWorker();
    const stop = () => {
      if (stopped) return;
      stopped = true;
      lastRouteSpan = null;
      captureStack.length = 0;
      sizes.stop();
      // the profiler and the recorder outlive close(), and the recorder sends past it: both are stopped first
      clearInterval(rotate);
      uiProfiler.stopProfiler();
      stopHealth?.();
      stopMeasures?.();
      stopReplay?.();
      stopScrubWorker();
      void close(2_000).catch(() => {});
    };
    init({
      dsn: PLACEHOLDER_DSN,
      tunnel: `${BASE}/api/v1${TUNNEL_PATH}`,
      transport: apiTransport(stop, scrubbers),
      release: build ? `persona-web@${build}` : undefined,
      environment: "production",
      // nothing about the user, their cookies, bodies or queries; only the headers listed (scrub.ts)
      dataCollection: {
        userInfo: false,
        cookies: false,
        httpHeaders: { request: { allow: REQUEST_HEADERS }, response: { allow: RESPONSE_HEADERS } },
        httpBodies: [],
        urlQueryParams: false,
        graphQL: { document: false, variables: false },
        genAI: { inputs: false, outputs: false },
      },
      defaultIntegrations: false,
      integrations: [
        eventFiltersIntegration(),
        functionToStringIntegration(),
        linkedErrorsIntegration(),
        dedupeIntegration(),
        breadcrumbsIntegration({ dom: true, fetch: true, xhr: true, history: true, sentry: false }),
        browserSessionIntegration(),
        // the JS Self-Profiling API, where the hub's Document-Policy allows it (Chromium); off by itself elsewhere
        browserProfilingIntegration(),
        // keep background polling/refresh spans off the initial pageload trace_id while preserving 5 s batching
        rollover,
        browserTracingIntegration({
          beforeStartSpan: (options) => ({ ...options, name: pageOf(location.href) }),
          shouldCreateSpanForRequest: (url) => !OWN_REPORTS.test(url),
          onRequestSpanStart: (span) => {
            span.setAttributes(connectionAttributes());
            requestStarts.set(span, pageLife()?.mark() ?? performance.now()); // a sleep before it is not the request's
            if (captureStack.length > 0) {
              const j = spanToJSON(span);
              if (j.trace_id) {
                const sampled = span.isRecording();
                captureStack[captureStack.length - 1] = {
                  traceId: j.trace_id,
                  parentSpanId: sampled && j.parent_span_id ? j.parent_span_id : undefined,
                  sampled,
                };
              }
            }
          },
          // and how much of the request the page was hidden or frozen and the computer asleep (net.ts, #38414)
          onRequestSpanEnd: (span, info) =>
            span.setAttributes({ ...responseHeaderAttributes(info.headers), ...awayAttributes(requestStarts.get(span), performance.now()) }),
          enableInp: true,
          enableLongTask: true,
          enableLongAnimationFrame: true,
          // every resource: images and media too, each by its URL's template (scrub.ts)
          ignoreResourceSpans: [],
          instrumentBfcacheRestore: true,
          linkPreviousTrace: "in-memory",
        }),
        // an API request the server answered with a 5xx, as an event with its route, status and listed headers
        httpClientIntegration({ failedRequestStatusCodes: [[500, 599]], failedRequestTargets: [apiRequests()] }),
        // the browser's own reports: deprecations, interventions, crashes
        reportingObserverIntegration(),
        // the page's URL (as its template) and the browser's user agent on events
        httpContextIntegration(),
        fetchStreamPerformanceIntegration(),
        bfcacheMetricsIntegration(),
        // a trace's spans every 5 s (#38015), not one envelope per request
        spanStreaming(),
        // the app's own marks and measures are bridged by watchUserMeasures; ignore both foreign and persona.* here
        userTimingIntegration({ ignore: [FOREIGN_USER_TIMING, POST_IDLE_USER_TIMING] }),
        elementTimingIntegration(),
      ],
      // every error; traces at the server's own ratio
      sampleRate: 1,
      tracesSampleRate: ratio,
      // the whole session replayed (lib/sentry/sentry-replay.ts); the on-error rate is for a session left out, and none is
      replaysSessionSampleRate: 1,
      replaysOnErrorSampleRate: 1,
      // the whole page profiled, started below and never stopped while the SDK runs, sent as a chunk every
      // PROFILE_CHUNK_MS
      profileSessionSampleRate: 1,
      profileLifecycle: "manual",
      tracePropagationTargets: [apiRequests()],
      propagateTraceparent: true,
      maxBreadcrumbs: 50,
      beforeBreadcrumb: (crumb, hint) => scrubBreadcrumb(crumb, hint, scrubbers),
      beforeSend: (event) => scrubEvent(event, scrubbers),
      beforeSendMetric: (metric) => scrubMetric(metric, scrubbers),
      beforeSendSpan: (span) => {
        sizes.fill(span.attributes as Record<string, unknown>, span.start_timestamp, location.origin);
        // whether the page loaded visible, and when it was first shown (net.ts loadAttributes)
        if ((span.attributes as Record<string, unknown>)["sentry.op"] === "pageload") Object.assign(span.attributes as object, loadAttributes());
        return scrubSpan(span, scrubbers);
      },
    });
    // the page's hidden, frozen and asleep stretches from now on, for the requests' awayAttributes
    pageLife();
    // bridge local anomaly marks (freeze-watch, html-runtime, voice avatar, screen-share) to breadcrumbs + metrics
    stopHealth = watchHealthMarks();
    // bridge all allowlisted persona.* user timing measures and marks (including post-idle and in-page tab switches)
    stopMeasures = watchUserMeasures();
    // a trace's root span (a page load, a navigation, an interaction) carries the connection as it started
    const client = getClient();
    client?.on("startPageLoadSpan", () => {
      lastRouteSpan = null;
    });
    client?.on("startNavigationSpan", (_startOpts, navOpts) => {
      if (!navOpts?.isRedirect) lastRouteSpan = null;
    });
    client?.on("spanStart", (span) => {
      if (getRootSpan(span) === span) span.setAttributes(connectionAttributes());
      recordRouteSpan(span);
    });
    // the page load's began with init, before that hook was there
    const loading = getActiveSpan();
    if (loading) {
      getRootSpan(loading).setAttributes(connectionAttributes());
      recordRouteSpan(loading);
    }
    uiProfiler.startProfiler();
    if (typeof (globalThis as { Profiler?: unknown }).Profiler === "function") {
      // stopping sends the chunk so far; starting at once begins the next under the same profiler id
      rotate = setInterval(() => {
        uiProfiler.stopProfiler();
        uiProfiler.startProfiler();
      }, PROFILE_CHUNK_MS);
    }
    // the replay's own chunk, once the SDK runs
    void import("./sentry-replay")
      .then((m) => {
        if (!stopped) stopReplay = m.addReplay(scrubbers);
      })
      .catch(() => {});
    return {
      active() {
        return !stopped;
      },
      trace(forKind) {
        if (stopped) return null;
        const active = getActiveSpan();
        if (active) {
          const root = getRootSpan(active);
          const j = spanToJSON(root);
          if (j.trace_id) {
            const sampled = root.isRecording();
            return { traceId: j.trace_id, parentSpanId: sampled && j.span_id ? j.span_id : undefined, sampled };
          }
        }
        if (forKind === "view") {
          if (!lastRouteSpan) return null;
          return {
            traceId: lastRouteSpan.traceId,
            parentSpanId: lastRouteSpan.sampled ? lastRouteSpan.spanId : undefined,
            sampled: lastRouteSpan.sampled,
          };
        }
        const scope = getCurrentScope();
        const rolled = rollover.currentTrace(scope, ratio);
        if (rolled) return { traceId: rolled.traceId, sampled: rolled.sampled };
        const ctx = scope.getPropagationContext();
        if (ctx.traceId) {
          const sampled = typeof ctx.sampleRand === "number" ? ctx.sampleRand < ratio : ratio >= 1;
          return { traceId: ctx.traceId, sampled };
        }
        return null;
      },
      captureFetch<T>(run: () => T): { result: T; trace: SdkTraceContext | null } {
        if (stopped) return { result: run(), trace: null };
        captureStack.push(null);
        try {
          const result = run();
          return { result, trace: captureStack.pop() ?? null };
        } catch (e) {
          captureStack.pop();
          throw e;
        }
      },
      capture(error, how) {
        if (stopped) return;
        try {
          captureException(error, {
            mechanism: { type: how.mechanism ?? "generic", handled: false },
            captureContext: { level: how.level ?? "error", contexts: how.componentStack ? { react: { componentStack: how.componentStack } } : undefined },
          });
        } catch {
          // an error report is never worth an error
        }
      },
      crumb(category, message, level) {
        if (!stopped) addBreadcrumb({ category, message, level });
      },
      stop,
    };
  } catch {
    return null;
  }
}
