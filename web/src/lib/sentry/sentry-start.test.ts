// @vitest-environment jsdom
import { close, createTransport, getClient, getCurrentScope, init, spanStreamingIntegration, startInactiveSpan, userTimingIntegration } from "@sentry/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FOREIGN_USER_TIMING, scrubMetric, scrubSpan, type Scrubbers } from "./scrub";
import {
  backgroundTraceRollover,
  POST_IDLE_USER_TIMING,
  resetHealthWatermarkForTest,
  resetUserMeasureWatermarkForTest,
  safeHealthDetail,
  spanStreaming,
  watchHealthMarks,
  watchUserMeasures,
} from "./sentry-start";

/** The span envelopes the SDK sends for three requests made outside a page load, each its own segment of one trace. */
async function spanEnvelopes(integration: ReturnType<typeof spanStreamingIntegration>, hide = false): Promise<string[]> {
  const sent: string[] = [];
  init({
    dsn: "https://persona@persona.invalid/1",
    defaultIntegrations: false,
    integrations: [integration],
    tracesSampleRate: 1,
    transport: (options) =>
      createTransport(options, async (request) => {
        sent.push(typeof request.body === "string" ? request.body : new TextDecoder().decode(request.body));
        return { statusCode: 200 };
      }),
  });
  for (const name of ["GET /api/v1/sessions", "GET /api/v1/inbox", "GET /api/v1/todos"]) {
    startInactiveSpan({ name, op: "http.client" }).end();
    await vi.advanceTimersByTimeAsync(1000);
  }
  if (hide) {
    Object.defineProperty(document, "visibilityState", { value: "hidden", configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.advanceTimersByTimeAsync(100);
  } else {
    await vi.advanceTimersByTimeAsync(6000);
  }
  return sent.filter((body) => body.includes('"type":"span"'));
}

const spansIn = (body: string) => (body.match(/"span_id"/g) ?? []).length;

describe("span streaming (#38015)", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(async () => {
    vi.useRealTimers();
    await close(0);
    Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
  });

  it("as the SDK has it, sends an envelope per request made outside a page load", async () => {
    const envelopes = await spanEnvelopes(spanStreamingIntegration());
    expect(envelopes).toHaveLength(3);
  });

  it("sends a trace's spans together, every 5 s", async () => {
    const envelopes = await spanEnvelopes(spanStreaming());
    expect(envelopes).toHaveLength(1);
    expect(spansIn(envelopes[0])).toBe(3);
  });

  it("still sends what it holds as soon as the page is hidden", async () => {
    const envelopes = await spanEnvelopes(spanStreaming(), true);
    expect(envelopes).toHaveLength(1);
    expect(spansIn(envelopes[0])).toBe(3);
  });
});


describe("backgroundTraceRollover", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(async () => {
    vi.useRealTimers();
    await close(0);
  });

  it("moves standalone spans off a finished pageload trace and rolls over by maxSpans and windowMs", async () => {
    let clock = 1_000;
    let seq = 0;
    const nextId = () => (++seq).toString(16).padStart(32, "0");
    const sent: string[] = [];
    init({
      dsn: "https://persona@persona.invalid/1",
      defaultIntegrations: false,
      integrations: [
        backgroundTraceRollover({ windowMs: 60_000, maxSpans: 2, now: () => clock, traceId: nextId, sampleRand: () => 0.1 }),
        spanStreaming(),
      ],
      tracesSampleRate: 1,
      transport: (options) =>
        createTransport(options, async (request) => {
          sent.push(typeof request.body === "string" ? request.body : new TextDecoder().decode(request.body));
          return { statusCode: 200 };
        }),
    });
    const client = getClient()!;
    const pageloadTrace = "a".repeat(32);
    getCurrentScope().setPropagationContext({ traceId: pageloadTrace, sampleRand: 0.1 });
    client.emit("startPageLoadSpan", { name: "home" });
    const pageload = startInactiveSpan({ name: "home", op: "pageload" });
    const duringLoad = startInactiveSpan({ name: "GET /api/v1/bootstrap", op: "http.client", parentSpan: pageload });
    duringLoad.end();
    expect(duringLoad.spanContext().traceId).toBe(pageloadTrace);

    // Simulate idle pageload end: browserTracingIntegration keeps pageloadTrace on scope
    client.emit("beforeIdleSpanEnd", pageload);
    pageload.end();
    getCurrentScope().setPropagationContext({ traceId: pageloadTrace, sampleRand: 0.1 });

    // Late Web Vital explicitly parented to pageload stays on pageloadTrace
    const lateVital = startInactiveSpan({ name: "lcp", op: "ui.webvital.lcp", parentSpan: pageload });
    lateVital.end();
    expect(lateVital.spanContext().traceId).toBe(pageloadTrace);

    // First two standalone background requests share bucket 1 (off pageloadTrace, batched together)
    const bg1 = startInactiveSpan({ name: "GET /api/v1/sessions", op: "http.client" });
    bg1.end();
    const bg2 = startInactiveSpan({ name: "GET /api/v1/inbox", op: "http.client" });
    bg2.end();
    expect(bg1.spanContext().traceId).toBe("0".repeat(31) + "1");
    expect(bg2.spanContext().traceId).toBe(bg1.spanContext().traceId);

    // 3rd request hits maxSpans=2 -> rolls to bucket 2
    const bg3 = startInactiveSpan({ name: "GET /api/v1/todos", op: "http.client" });
    bg3.end();
    expect(bg3.spanContext().traceId).toBe("0".repeat(31) + "2");

    // Advancing past windowMs=60s rolls to bucket 3
    clock += 60_000;
    const bg4 = startInactiveSpan({ name: "GET /api/v1/tasks/revision", op: "http.client" });
    bg4.end();
    expect(bg4.spanContext().traceId).toBe("0".repeat(31) + "3");

    // Non-route idle span ending does not overwrite sealed trace
    const otherIdle = startInactiveSpan({ name: "custom", op: "ui.action" });
    client.emit("beforeIdleSpanEnd", otherIdle);
    otherIdle.end();

    // Navigation interrupts active route: cancelling an older route span via beforeIdleSpanEnd must not seal the new nav
    const navTrace = "b".repeat(32);
    client.emit("startNavigationSpan", { name: "tasks" });
    client.emit("beforeIdleSpanEnd", pageload);
    getCurrentScope().setPropagationContext({ traceId: navTrace, sampleRand: 0.1 });
    const nav = startInactiveSpan({ name: "tasks", op: "navigation" });
    const duringNav = startInactiveSpan({ name: "GET /api/v1/tasks", op: "http.client" });
    duringNav.end();
    expect(duringNav.spanContext().traceId).toBe(navTrace);

    // Redirect navigation does not clear activeRouteTraceId
    client.emit("startNavigationSpan", { name: "tasks-redirect" }, { isRedirect: true });
    client.emit("beforeIdleSpanEnd", nav);
    nav.end();
    getCurrentScope().setPropagationContext({ traceId: navTrace, sampleRand: 0.1 });

    // Standalone request after nav ends rotates to a new background bucket
    const afterNav = startInactiveSpan({ name: "GET /api/v1/tasks/revision", op: "http.client" });
    afterNav.end();
    expect(afterNav.spanContext().traceId).toBe("0".repeat(31) + "4");

    await vi.advanceTimersByTimeAsync(6000);
    expect(sent.some((body) => body.includes('"type":"span"'))).toBe(true);
  });
});

describe("health mark bridge", () => {
  beforeEach(() => resetHealthWatermarkForTest());
  afterEach(() => resetHealthWatermarkForTest());

  it("allows only safe structured health detail fields and rejects paths or PII", () => {
    expect(safeHealthDetail({
      mechanism: "long-animation-frame",
      reason: "decoder_failed",
      duration_ms: 5234.6,
      stall_ms: 1500,
      path: "/Users/alice/secret",
      email: "a@b.com",
      extra: "ignored",
    })).toEqual({
      mechanism: "long-animation-frame",
      reason: "decoder_failed",
      duration_ms: 5235,
      stall_ms: 1500,
    });
    expect(safeHealthDetail({ reason: "/etc/passwd", duration_ms: Number.NaN })).toEqual({});
    expect(safeHealthDetail(null)).toEqual({});
  });

  it("bridges persona.health.* marks with low-cardinality counter tags, distribution metrics, and monotonic watermark", () => {
    let cb: ((list: PerformanceObserverEntryList) => void) | null = null;
    let disconnected = 0;
    class FakeObserver {
      constructor(fn: (list: PerformanceObserverEntryList) => void) {
        cb = fn;
      }
      observe() {}
      disconnect() {
        disconnected += 1;
      }
    }
    const crumbs: Array<{ category: string; message: string; level: string; data: Record<string, string | number> }> = [];
    const counts: Array<{ name: string; attributes: Record<string, string> }> = [];
    const dists: Array<{ name: string; value: number; attributes: Record<string, string> }> = [];
    const stop1 = watchHealthMarks({
      Observer: FakeObserver as unknown as typeof PerformanceObserver,
      onBreadcrumb: (c) => crumbs.push(c),
      onMetric: (name, attributes) => counts.push({ name, attributes }),
      onDistribution: (name, value, attributes) => dists.push({ name, value, attributes }),
    });
    const historicalEntries = [
      { name: "persona.inbox.ready", entryType: "mark", startTime: 10, duration: 0, detail: null },
      { name: "persona.health.anr", entryType: "mark", startTime: 20, duration: 0, detail: { mechanism: "longtask", duration_ms: 6120, secret: "drop" } },
      { name: "persona.health.vnc_fallback", entryType: "mark", startTime: 30, duration: 0, detail: { reason: "lost" } },
    ];
    cb!({ getEntries: () => historicalEntries } as unknown as PerformanceObserverEntryList);
    expect(crumbs).toEqual([
      { category: "persona.health", message: "persona.health.anr", level: "warning", data: { mechanism: "longtask", duration_ms: 6120 } },
      { category: "persona.health", message: "persona.health.vnc_fallback", level: "warning", data: { reason: "lost" } },
    ]);
    // Counters carry only low-cardinality enum dimensions; numeric durations go to distribution metrics
    expect(counts).toEqual([
      { name: "persona.health.anr", attributes: { mechanism: "longtask" } },
      { name: "persona.health.vnc_fallback", attributes: { reason: "lost" } },
    ]);
    expect(dists).toEqual([
      { name: "persona.health.anr.duration_ms", value: 6120, attributes: { mechanism: "longtask" } },
    ]);
    stop1();
    expect(disconnected).toBe(1);

    // Restarting telemetry_sdk replays buffered entries; monotonic watermark skips <= 30 and emits only > 30
    const stop2 = watchHealthMarks({
      Observer: FakeObserver as unknown as typeof PerformanceObserver,
      onBreadcrumb: (c) => crumbs.push(c),
      onMetric: (name, attributes) => counts.push({ name, attributes }),
      onDistribution: (name, value, attributes) => dists.push({ name, value, attributes }),
    });
    cb!({
      getEntries: () => [
        ...historicalEntries,
        { name: "persona.health.avatar_stall", entryType: "mark", startTime: 45, duration: 0, detail: { stall_ms: 1500 } },
      ],
    } as unknown as PerformanceObserverEntryList);
    expect(crumbs).toHaveLength(3);
    expect(counts).toEqual([
      { name: "persona.health.anr", attributes: { mechanism: "longtask" } },
      { name: "persona.health.vnc_fallback", attributes: { reason: "lost" } },
      { name: "persona.health.avatar_stall", attributes: {} },
    ]);
    expect(dists).toEqual([
      { name: "persona.health.anr.duration_ms", value: 6120, attributes: { mechanism: "longtask" } },
      { name: "persona.health.avatar_stall.stall_ms", value: 1500, attributes: {} },
    ]);
    stop2();
    expect(disconnected).toBe(2);
  });
});

describe("watchUserMeasures", () => {
  beforeEach(() => {
    resetUserMeasureWatermarkForTest();
  });

  afterEach(async () => {
    vi.useRealTimers();
    await close(0);
    vi.restoreAllMocks();
  });

  it("bridges persona.palette.* measures to spans and distribution metrics with monotonic watermark", () => {
    let cb: ((list: PerformanceObserverEntryList) => void) | null = null;
    let observedOpts: PerformanceObserverInit | null = null;
    let disconnected = 0;
    class FakeObserver {
      constructor(fn: (list: PerformanceObserverEntryList) => void) {
        cb = fn;
      }
      observe(opts: PerformanceObserverInit) {
        observedOpts = opts;
      }
      disconnect() {
        disconnected += 1;
      }
    }
    const spans: Array<{ name: string; startSec: number; endSec: number; attributes: Record<string, string> }> = [];
    const dists: Array<{ name: string; value: number; attributes: Record<string, string> }> = [];
    const stop1 = watchUserMeasures({
      Observer: FakeObserver as unknown as typeof PerformanceObserver,
      timeOriginMs: () => 1_700_000_000_000,
      onSpan: (s) => spans.push(s),
      onDistribution: (name, value, attributes) => dists.push({ name, value, attributes }),
    });
    expect(observedOpts).toEqual({ type: "measure", buffered: true });

    const historical = [
      { name: "react.render", entryType: "measure", startTime: 50, duration: 10 },
      { name: "persona.inbox.ready", entryType: "measure", startTime: 80, duration: 25 },
      { name: "persona.palette.open", entryType: "measure", startTime: 100, duration: 18.4 },
      { name: "persona.palette.ai_search", entryType: "measure", startTime: 250, duration: 342.6 },
    ];
    cb!({ getEntries: () => historical } as unknown as PerformanceObserverEntryList);

    expect(spans).toEqual([
      {
        name: "persona.palette.open",
        startSec: expect.closeTo(1_700_000_000.1, 6),
        endSec: expect.closeTo(1_700_000_000.1184, 6),
        attributes: { "sentry.origin": "auto.browser.user_timing.measure" },
      },
      {
        name: "persona.palette.ai_search",
        startSec: expect.closeTo(1_700_000_000.25, 6),
        endSec: expect.closeTo(1_700_000_000.5926, 6),
        attributes: { "sentry.origin": "auto.browser.user_timing.measure" },
      },
    ]);
    expect(dists).toEqual([
      { name: "persona.palette.open", value: 18, attributes: { "sentry.origin": "auto.browser.user_timing.measure" } },
      { name: "persona.palette.ai_search", value: 343, attributes: { "sentry.origin": "auto.browser.user_timing.measure" } },
    ]);
    stop1();
    expect(disconnected).toBe(1);

    // Restarting telemetry_sdk replays buffered measures; WeakSet + completion-time watermark skips <= 592.6 and emits only > 592.6.
    const stop2 = watchUserMeasures({
      Observer: FakeObserver as unknown as typeof PerformanceObserver,
      timeOriginMs: () => 1_700_000_000_000,
      onSpan: (s) => spans.push(s),
      onDistribution: (name, value, attributes) => dists.push({ name, value, attributes }),
    });
    cb!({
      getEntries: () => [
        ...historical,
        { name: "persona.palette.open", entryType: "measure", startTime: 650, duration: 12 },
      ],
    } as unknown as PerformanceObserverEntryList);
    expect(spans).toHaveLength(3);
    expect(dists).toHaveLength(3);
    expect(dists[2]).toEqual({
      name: "persona.palette.open",
      value: 12,
      attributes: { "sentry.origin": "auto.browser.user_timing.measure" },
    });
    stop2();
    expect(disconnected).toBe(2);
  });

  it("does not drop an overlapping ai_search measure that started before palette.open and finished after restart", () => {
    let cb: ((list: PerformanceObserverEntryList) => void) | null = null;
    class FakeObserver {
      constructor(fn: (list: PerformanceObserverEntryList) => void) {
        cb = fn;
      }
      observe() {}
      disconnect() {}
    }
    const spans: Array<{ name: string; startSec: number; endSec: number }> = [];
    const dists: Array<{ name: string; value: number }> = [];
    const paletteOpen = { name: "persona.palette.open", entryType: "measure", startTime: 200, duration: 16 };
    const overlappingAiSearch = { name: "persona.palette.ai_search", entryType: "measure", startTime: 100, duration: 1_100 };

    // Run 1: palette.open (200..216) finishes while ai_search (started at 100) is still in flight.
    const stop1 = watchUserMeasures({
      Observer: FakeObserver as unknown as typeof PerformanceObserver,
      timeOriginMs: () => 1_700_000_000_000,
      onSpan: ({ name, startSec, endSec }) => spans.push({ name, startSec, endSec }),
      onDistribution: (name, value) => dists.push({ name, value }),
    });
    cb!({ getEntries: () => [paletteOpen] } as unknown as PerformanceObserverEntryList);
    expect(spans.map((s) => s.name)).toEqual(["persona.palette.open"]);
    stop1();

    // Run 2: telemetry_sdk restarts; buffered replay includes paletteOpen and newly completed ai_search (100..1200).
    const stop2 = watchUserMeasures({
      Observer: FakeObserver as unknown as typeof PerformanceObserver,
      timeOriginMs: () => 1_700_000_000_000,
      onSpan: ({ name, startSec, endSec }) => spans.push({ name, startSec, endSec }),
      onDistribution: (name, value) => dists.push({ name, value }),
    });
    cb!({ getEntries: () => [paletteOpen, overlappingAiSearch] } as unknown as PerformanceObserverEntryList);
    expect(spans.map((s) => s.name)).toEqual(["persona.palette.open", "persona.palette.ai_search"]);
    expect(dists).toEqual([
      { name: "persona.palette.open", value: 16 },
      { name: "persona.palette.ai_search", value: 1_100 },
    ]);
    stop2();
  });

  it("emits post-idle palette spans and metrics to Sentry without dropping after route idle or duplicating on navigation", async () => {
    vi.useFakeTimers();
    let cb: ((list: PerformanceObserverEntryList) => void) | null = null;
    class FakeObserver {
      constructor(fn: (list: PerformanceObserverEntryList) => void) {
        cb = fn;
      }
      observe() {}
      disconnect() {}
    }

    const scrubbers: Scrubbers = {
      pathPattern: (p) => p,
      scrubText: (t) => t,
      page: () => "home",
      control: () => "",
      origin: "https://persona.test",
      base: "",
    };
    const sent: string[] = [];
    let seq = 0;
    init({
      dsn: "https://persona@persona.invalid/1",
      defaultIntegrations: false,
      integrations: [
        backgroundTraceRollover({
          windowMs: 60_000,
          maxSpans: 20,
          now: () => 5_000,
          traceId: () => (++seq).toString(16).padStart(32, "0"),
          sampleRand: () => 0.1,
        }),
        spanStreaming(),
        userTimingIntegration({ ignore: [FOREIGN_USER_TIMING, POST_IDLE_USER_TIMING] }),
      ],
      tracesSampleRate: 1,
      beforeSendSpan: (span) => scrubSpan(span, scrubbers),
      beforeSendMetric: (metric) => scrubMetric(metric, scrubbers),
      transport: (options) =>
        createTransport(options, async (request) => {
          sent.push(typeof request.body === "string" ? request.body : new TextDecoder().decode(request.body));
          return { statusCode: 200 };
        }),
    });

    const client = getClient()!;
    const pageloadTrace = "a".repeat(32);
    getCurrentScope().setPropagationContext({ traceId: pageloadTrace, sampleRand: 0.1 });
    client.emit("startPageLoadSpan", { name: "home" });
    const pageload = startInactiveSpan({ name: "home", op: "pageload" });
    client.emit("beforeIdleSpanEnd", pageload);
    pageload.end();
    getCurrentScope().setPropagationContext({ traceId: pageloadTrace, sampleRand: 0.1 });

    const stopMeasures = watchUserMeasures({
      Observer: FakeObserver as unknown as typeof PerformanceObserver,
      timeOriginMs: () => 1_700_000_000_000,
    });

    // Post-idle: pageload has already finished; user opens CommandPalette and runs AI search.
    const postIdleEntries = [
      { name: "persona.palette.open", entryType: "measure", startTime: 10_000, duration: 24 },
      { name: "persona.palette.ai_search", entryType: "measure", startTime: 11_000, duration: 480 },
    ];
    cb!({ getEntries: () => postIdleEntries } as unknown as PerformanceObserverEntryList);

    // Even if a subsequent navigation drains performance.getEntries() via userTimingIntegration,
    // POST_IDLE_USER_TIMING ignores persona.palette.* so nothing is double-reported.
    vi.spyOn(performance, "getEntries").mockReturnValue(postIdleEntries as unknown as PerformanceEntryList);
    const navSpan = startInactiveSpan({ name: "inbox", op: "navigation", startTime: 1_700_000_000 });
    client.emit("beforeIdleSpanEnd", navSpan);
    navSpan.end();

    await vi.advanceTimersByTimeAsync(6_000);
    vi.useRealTimers();
    await close(2_000);
    stopMeasures();

    const parsedSpans: Array<{ name: string; trace_id: string; attributes?: Record<string, unknown> }> = [];
    const parsedMetrics: Array<{ name: string; type?: string; unit?: string; value?: number }> = [];
    for (const env of sent) {
      const lines = env.split("\n");
      for (let i = 1; i < lines.length; i += 2) {
        const hdr = JSON.parse(lines[i]!) as { type?: string };
        const body = lines[i + 1] ? (JSON.parse(lines[i + 1]!) as { items?: unknown[] }) : null;
        if (hdr.type === "span" && body?.items) {
          for (const item of body.items) {
            parsedSpans.push(item as { name: string; trace_id: string; attributes?: Record<string, unknown> });
          }
        }
        if (hdr.type === "trace_metric" && body?.items) {
          for (const item of body.items) {
            parsedMetrics.push(item as { name: string; type?: string; unit?: string; value?: number });
          }
        }
      }
    }

    const openSpans = parsedSpans.filter((s) => s.name === "persona.palette.open");
    const aiSpans = parsedSpans.filter((s) => s.name === "persona.palette.ai_search");
    expect(openSpans).toHaveLength(1);
    expect(aiSpans).toHaveLength(1);
    expect(openSpans[0]!.trace_id).not.toBe(pageloadTrace);
    expect(aiSpans[0]!.trace_id).toBe(openSpans[0]!.trace_id);
    expect(openSpans[0]!.attributes?.["sentry.op"]).toEqual({ type: "string", value: "measure" });
    expect(aiSpans[0]!.attributes?.["sentry.op"]).toEqual({ type: "string", value: "measure" });
    expect(openSpans[0]!.attributes?.["sentry.origin"]).toEqual({ type: "string", value: "auto.browser.user_timing.measure" });
    expect(aiSpans[0]!.attributes?.["sentry.origin"]).toEqual({ type: "string", value: "auto.browser.user_timing.measure" });

    const paletteMetricNames = parsedMetrics.map((m) => m.name);
    expect(paletteMetricNames).toContain("persona.palette.open");
    expect(paletteMetricNames).toContain("persona.palette.ai_search");
  });
});
