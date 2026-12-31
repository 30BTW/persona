// @vitest-environment jsdom
import {
  browserTracingIntegration,
  close,
  createTransport,
  getActiveSpan,
  getClient,
  getCurrentScope,
  getRootSpan,
  init,
  spanStreamingIntegration,
  spanToJSON,
  startInactiveSpan,
  userTimingIntegration,
} from "@sentry/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { pathPattern } from "../error-reports";
import { parse, type Route } from "../router";
import type { LongFrameEntry } from "../rum/frames";
import { PROBE_MS, startRum, TYPING_PAUSE_MS, type SdkTraceContext } from "../rum/rum";
import { FLUSH_MS, type WebSpan } from "../rum/sender";
import { FOREIGN_USER_TIMING, scrubMetric, scrubSpan, type Scrubbers } from "./scrub";
import {
  backgroundTraceRollover,
  isAllowedUserTimingName,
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

  it("validates persona.* timing names with a strict privacy allowlist", () => {
    for (const valid of [
      "persona.palette.open",
      "persona.palette.ai_search",
      "persona.palette.ai_search.start",
      "persona.office.start",
      "persona.office.ready",
      "persona.kb.mounted",
      "persona.kb.ready",
      "persona.tasks.mounted",
      "persona.tasks.ready",
      "persona.overview.mounted",
      "persona.overview.ready",
      "persona.chat.switch.start",
      "persona.chat.switch.ready",
      "persona.inbox.fill-request",
      "persona.inbox.complete",
    ]) {
      expect(isAllowedUserTimingName(valid), valid).toBe(true);
    }
    for (const invalid of [
      "",
      "react.render",
      "persona.single",
      "persona.health.anr",
      "persona.health.avatar_stall",
      "persona.chat.session_12345",
      "persona.kb.doc_999",
      "persona.kb./Users/alice/secret",
      "persona.chat.user@example.com",
      "persona.Chat.Switch",
      "persona.a.b.c.d.e.f",
      `persona.chat.${"a".repeat(60)}`,
    ]) {
      expect(isAllowedUserTimingName(invalid), invalid).toBe(false);
    }
  });

  it("bridges all allowlisted persona.* measures and marks with monotonic watermarks while excluding health and foreign entries", () => {
    const callbacks = new Map<string, (list: PerformanceObserverEntryList) => void>();
    const observedOpts: PerformanceObserverInit[] = [];
    let disconnected = 0;
    class FakeObserver {
      private fn: (list: PerformanceObserverEntryList) => void;
      constructor(fn: (list: PerformanceObserverEntryList) => void) {
        this.fn = fn;
      }
      observe(opts: PerformanceObserverInit) {
        observedOpts.push(opts);
        if (opts.type) callbacks.set(opts.type, this.fn);
      }
      disconnect() {
        disconnected += 1;
      }
    }
    const spans: Array<{ name: string; op?: string; startSec: number; endSec: number; attributes: Record<string, string> }> = [];
    const dists: Array<{ name: string; value: number; attributes: Record<string, string> }> = [];
    const stop1 = watchUserMeasures({
      Observer: FakeObserver as unknown as typeof PerformanceObserver,
      timeOriginMs: () => 1_700_000_000_000,
      onSpan: (s) => spans.push(s),
      onDistribution: (name, value, attributes) => dists.push({ name, value, attributes }),
    });
    expect(observedOpts).toEqual([
      { type: "measure", buffered: true },
      { type: "mark", buffered: true },
    ]);

    const historicalMeasures = [
      { name: "react.render", entryType: "measure", startTime: 50, duration: 10 },
      { name: "persona.health.anr", entryType: "measure", startTime: 60, duration: 50 },
      { name: "persona.chat.session_12345", entryType: "measure", startTime: 70, duration: 20 },
      { name: "persona.inbox.ready", entryType: "measure", startTime: 80, duration: 25 },
      { name: "persona.palette.open", entryType: "measure", startTime: 100, duration: 18.4 },
      { name: "persona.palette.ai_search", entryType: "measure", startTime: 250, duration: 342.6 },
    ];
    callbacks.get("measure")!({ getEntries: () => historicalMeasures } as unknown as PerformanceObserverEntryList);

    const historicalMarks = [
      { name: "react-shell", entryType: "mark", startTime: 10, duration: 0 },
      { name: "persona.health.vnc_fallback", entryType: "mark", startTime: 15, duration: 0 },
      { name: "persona.office.start", entryType: "mark", startTime: 110, duration: 0 },
      { name: "persona.office.ready", entryType: "mark", startTime: 150, duration: 0 },
      { name: "persona.kb.mounted", entryType: "mark", startTime: 200, duration: 0 },
      { name: "persona.kb.ready", entryType: "mark", startTime: 240, duration: 0 },
      { name: "persona.tasks.mounted", entryType: "mark", startTime: 300, duration: 0 },
      { name: "persona.tasks.ready", entryType: "mark", startTime: 340, duration: 0 },
      { name: "persona.overview.mounted", entryType: "mark", startTime: 400, duration: 0 },
      { name: "persona.overview.ready", entryType: "mark", startTime: 440, duration: 0 },
      { name: "persona.chat.switch.start", entryType: "mark", startTime: 500, duration: 0 },
      { name: "persona.chat.switch.ready", entryType: "mark", startTime: 560, duration: 0 },
      { name: "persona.inbox.fill-request", entryType: "mark", startTime: 600, duration: 0 },
    ];
    callbacks.get("mark")!({ getEntries: () => historicalMarks } as unknown as PerformanceObserverEntryList);

    expect(spans.filter((s) => s.op === "measure")).toEqual([
      {
        name: "persona.inbox.ready",
        op: "measure",
        startSec: expect.closeTo(1_700_000_000.08, 6),
        endSec: expect.closeTo(1_700_000_000.105, 6),
        attributes: { "sentry.origin": "auto.browser.user_timing.measure" },
      },
      {
        name: "persona.palette.open",
        op: "measure",
        startSec: expect.closeTo(1_700_000_000.1, 6),
        endSec: expect.closeTo(1_700_000_000.1184, 6),
        attributes: { "sentry.origin": "auto.browser.user_timing.measure" },
      },
      {
        name: "persona.palette.ai_search",
        op: "measure",
        startSec: expect.closeTo(1_700_000_000.25, 6),
        endSec: expect.closeTo(1_700_000_000.5926, 6),
        attributes: { "sentry.origin": "auto.browser.user_timing.measure" },
      },
    ]);
    expect(spans.filter((s) => s.op === "mark").map((s) => s.name)).toEqual([
      "persona.office.start",
      "persona.office.ready",
      "persona.kb.mounted",
      "persona.kb.ready",
      "persona.tasks.mounted",
      "persona.tasks.ready",
      "persona.overview.mounted",
      "persona.overview.ready",
      "persona.chat.switch.start",
      "persona.chat.switch.ready",
      "persona.inbox.fill-request",
    ]);
    for (const m of spans.filter((s) => s.op === "mark")) {
      expect(m.startSec).toBe(m.endSec);
      expect(m.attributes).toEqual({ "sentry.origin": "auto.browser.user_timing.mark" });
    }
    // Distribution metrics are emitted for measures only, never point-in-time marks.
    expect(dists).toEqual([
      { name: "persona.inbox.ready", value: 25, attributes: { "sentry.origin": "auto.browser.user_timing.measure" } },
      { name: "persona.palette.open", value: 18, attributes: { "sentry.origin": "auto.browser.user_timing.measure" } },
      { name: "persona.palette.ai_search", value: 343, attributes: { "sentry.origin": "auto.browser.user_timing.measure" } },
    ]);
    stop1();
    expect(disconnected).toBe(2);

    // Restarting telemetry_sdk replays buffered entries; WeakSet + watermarks skip already bridged entries.
    const stop2 = watchUserMeasures({
      Observer: FakeObserver as unknown as typeof PerformanceObserver,
      timeOriginMs: () => 1_700_000_000_000,
      onSpan: (s) => spans.push(s),
      onDistribution: (name, value, attributes) => dists.push({ name, value, attributes }),
    });
    callbacks.get("measure")!({
      getEntries: () => [
        ...historicalMeasures,
        { name: "persona.palette.open", entryType: "measure", startTime: 650, duration: 12 },
      ],
    } as unknown as PerformanceObserverEntryList);
    callbacks.get("mark")!({
      getEntries: () => [
        ...historicalMarks,
        { name: "persona.office.ready", entryType: "mark", startTime: 700, duration: 0 },
      ],
    } as unknown as PerformanceObserverEntryList);
    expect(spans.filter((s) => s.op === "measure")).toHaveLength(4);
    expect(spans.filter((s) => s.op === "mark")).toHaveLength(12);
    expect(dists).toHaveLength(4);
    expect(dists[3]).toEqual({
      name: "persona.palette.open",
      value: 12,
      attributes: { "sentry.origin": "auto.browser.user_timing.measure" },
    });
    stop2();
    expect(disconnected).toBe(4);
  });

  it("does not drop an overlapping ai_search measure that started before palette.open and finished after restart", () => {
    const callbacks = new Map<string, (list: PerformanceObserverEntryList) => void>();
    class FakeObserver {
      private fn: (list: PerformanceObserverEntryList) => void;
      constructor(fn: (list: PerformanceObserverEntryList) => void) {
        this.fn = fn;
      }
      observe(opts: PerformanceObserverInit) {
        if (opts.type) callbacks.set(opts.type, this.fn);
      }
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
    callbacks.get("measure")!({ getEntries: () => [paletteOpen] } as unknown as PerformanceObserverEntryList);
    expect(spans.map((s) => s.name)).toEqual(["persona.palette.open"]);
    stop1();

    // Run 2: telemetry_sdk restarts; buffered replay includes paletteOpen and newly completed ai_search (100..1200).
    const stop2 = watchUserMeasures({
      Observer: FakeObserver as unknown as typeof PerformanceObserver,
      timeOriginMs: () => 1_700_000_000_000,
      onSpan: ({ name, startSec, endSec }) => spans.push({ name, startSec, endSec }),
      onDistribution: (name, value) => dists.push({ name, value }),
    });
    callbacks.get("measure")!({ getEntries: () => [paletteOpen, overlappingAiSearch] } as unknown as PerformanceObserverEntryList);
    expect(spans.map((s) => s.name)).toEqual(["persona.palette.open", "persona.palette.ai_search"]);
    expect(dists).toEqual([
      { name: "persona.palette.open", value: 16 },
      { name: "persona.palette.ai_search", value: 1_100 },
    ]);
    stop2();
  });

  it("emits post-idle persona.* measure and mark spans to Sentry without dropping after route idle or duplicating on navigation", async () => {
    vi.useFakeTimers();
    const callbacks = new Map<string, (list: PerformanceObserverEntryList) => void>();
    class FakeObserver {
      private fn: (list: PerformanceObserverEntryList) => void;
      constructor(fn: (list: PerformanceObserverEntryList) => void) {
        this.fn = fn;
      }
      observe(opts: PerformanceObserverInit) {
        if (opts.type) callbacks.set(opts.type, this.fn);
      }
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

    // Post-idle: pageload has already finished; user opens CommandPalette and switches views/tabs.
    const postIdleMeasures = [
      { name: "persona.palette.open", entryType: "measure", startTime: 10_000, duration: 24 },
      { name: "persona.palette.ai_search", entryType: "measure", startTime: 11_000, duration: 480 },
    ];
    const postIdleMarks = [
      { name: "persona.office.ready", entryType: "mark", startTime: 12_000, duration: 0 },
      { name: "persona.kb.ready", entryType: "mark", startTime: 12_500, duration: 0 },
      { name: "persona.tasks.ready", entryType: "mark", startTime: 13_000, duration: 0 },
      { name: "persona.overview.ready", entryType: "mark", startTime: 13_500, duration: 0 },
      { name: "persona.chat.switch.ready", entryType: "mark", startTime: 14_000, duration: 0 },
    ];
    callbacks.get("measure")!({ getEntries: () => postIdleMeasures } as unknown as PerformanceObserverEntryList);
    callbacks.get("mark")!({ getEntries: () => postIdleMarks } as unknown as PerformanceObserverEntryList);

    // Even if a subsequent navigation drains performance.getEntries() via userTimingIntegration,
    // POST_IDLE_USER_TIMING ignores all persona.* entries so nothing is double-reported.
    vi.spyOn(performance, "getEntries").mockReturnValue([...postIdleMeasures, ...postIdleMarks] as unknown as PerformanceEntryList);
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

    for (const markName of ["persona.office.ready", "persona.kb.ready", "persona.tasks.ready", "persona.overview.ready", "persona.chat.switch.ready"]) {
      const matched = parsedSpans.filter((s) => s.name === markName);
      expect(matched, markName).toHaveLength(1);
      expect(matched[0]!.trace_id).toBe(openSpans[0]!.trace_id);
      expect(matched[0]!.attributes?.["sentry.op"]).toEqual({ type: "string", value: "mark" });
      expect(matched[0]!.attributes?.["sentry.origin"]).toEqual({ type: "string", value: "auto.browser.user_timing.mark" });
    }

    const paletteMetricNames = parsedMetrics.map((m) => m.name);
    expect(paletteMetricNames).toContain("persona.palette.open");
    expect(paletteMetricNames).toContain("persona.palette.ai_search");
  });
});

describe("dual-stack Sentry + RUM end-to-end trace correlation", () => {
  afterEach(async () => {
    await close(0);
    vi.restoreAllMocks();
    document.body.innerHTML = "";
  });

  it("correlates chat.send, composer.input, long_frame, probe, and outgoing fetch traceparent under real Sentry spans without orphan view.span", async () => {
    const outgoing: Array<{ url: string; traceparent: string | null }> = [];
    const origFetch = globalThis.fetch;
    const baseFetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const headers = new Headers(init?.headers ?? (input instanceof Request ? input.headers : undefined));
      outgoing.push({ url: String(input instanceof Request ? input.url : input), traceparent: headers.get("traceparent") });
      return new Response("{}", { status: 202 });
    });
    globalThis.fetch = baseFetch as unknown as typeof fetch;

    try {
      const sentrySent: string[] = [];
      let seq = 0;
      const rollover = backgroundTraceRollover({
        windowMs: 60_000,
        maxSpans: 50,
        now: () => 5_000,
        traceId: () => (++seq).toString(16).padStart(32, "a"),
        sampleRand: () => 0.1,
      });
      let lastRouteSpan: { traceId: string; spanId: string; sampled: boolean } | null = null;
      const captureStack: Array<SdkTraceContext | null> = [];
      const recordRouteSpan = (span: ReturnType<typeof getActiveSpan>) => {
        if (!span) return;
        const root = getRootSpan(span);
        const j = spanToJSON(root);
        const op = j.attributes?.["sentry.op"];
        if ((op === "pageload" || op === "navigation") && j.trace_id && j.span_id) {
          lastRouteSpan = { traceId: j.trace_id, spanId: j.span_id, sampled: root.isRecording() };
        }
      };

      init({
        dsn: "https://persona@persona.invalid/1",
        defaultIntegrations: false,
        integrations: [
          rollover,
          browserTracingIntegration({
            shouldCreateSpanForRequest: (url) => !url.includes("/telemetry/"),
            onRequestSpanStart: (span) => {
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
          }),
          spanStreaming(),
        ],
        tracesSampleRate: 1,
        tracePropagationTargets: [/\/api\/v1\//],
        propagateTraceparent: true,
        transport: (options) =>
          createTransport(options, async (request) => {
            sentrySent.push(typeof request.body === "string" ? request.body : new TextDecoder().decode(request.body));
            return { statusCode: 200 };
          }),
      });
      const client = getClient()!;
      client.on("spanStart", recordRouteSpan);
      const initialActive = getActiveSpan();
      if (initialActive) recordRouteSpan(initialActive);

      // End pageload idle span so subsequent user operations run post-idle via backgroundTraceRollover.
      const pageload = getActiveSpan()!;
      const pageloadJson = spanToJSON(getRootSpan(pageload));
      expect(lastRouteSpan).toEqual({ traceId: pageloadJson.trace_id, spanId: pageloadJson.span_id, sampled: true });
      client.emit("beforeIdleSpanEnd", pageload);
      pageload.end();

      // Now attach RUM AFTER Sentry (same deterministic ordering as watchTelemetryStacks).
      document.body.innerHTML = `<main><textarea data-composer-input id="c"></textarea><button data-testid="composer-send" id="send">Send</button></main>`;
      const rumSpans: WebSpan[] = [];
      let t = 2_000;
      let ids = 0;
      const timers: Array<{ at: number; id: number; fn: () => void }> = [];
      let rafs: Array<(at: number) => void> = [];
      let onLongFrames: ((entries: LongFrameEntry[]) => void) | null = null;
      const emitLongFrame = (entry: LongFrameEntry) => onLongFrames?.([entry]);
      const hubListeners = new Map<string, Set<(m: Record<string, unknown>) => void>>();
      const setTimer = (fn: () => void, ms: number) => {
        const id = ++ids;
        timers.push({ at: t + Math.max(0, ms), id, fn });
        return id;
      };
      const clearTimer = (id: unknown) => {
        const idx = timers.findIndex((x) => x.id === id);
        if (idx >= 0) timers.splice(idx, 1);
      };
      const advance = async (ms: number) => {
        const until = t + ms;
        for (let i = 0; i < 5; i++) await Promise.resolve();
        for (;;) {
          const timerAt = timers.reduce((m, x) => Math.min(m, x.at), Infinity);
          const rafAt = rafs.length ? Math.floor(t / 16) * 16 + 16 : Infinity;
          const next = Math.min(timerAt, rafAt);
          if (next > until) break;
          t = Math.max(t, next);
          if (rafAt <= timerAt) {
            const batch = rafs;
            rafs = [];
            batch.forEach((fn) => fn(t));
          } else {
            timers.sort((a, b) => a.at - b.at || a.id - b.id);
            timers.shift()!.fn();
          }
          for (let i = 0; i < 5; i++) await Promise.resolve();
        }
        t = until;
      };

      const stopRum = startRum({
        send: async (spans) => {
          rumSpans.push(...spans);
          return { enabled: true, trace_ratio: 1 };
        },
        enabled: () => true,
        route: () => ({ route: parse("/s/mac-1/sess-1", "view=chat") as Route, search: "view=chat" }),
        subscribeRoute: () => () => {},
        onHubEvent: (type, fn) => {
          if (!hubListeners.has(type)) hubListeners.set(type, new Set());
          hubListeners.get(type)!.add(fn);
          return () => hubListeners.get(type)!.delete(fn);
        },
        modules: () => [],
        pathPattern,
        sdk: () => true,
        sdkTrace: {
          trace: (kind) => {
            const active = getActiveSpan();
            if (active) {
              const root = getRootSpan(active);
              const j = spanToJSON(root);
              return j.trace_id ? { traceId: j.trace_id, parentSpanId: root.isRecording() ? j.span_id : undefined, sampled: root.isRecording() } : null;
            }
            if (kind === "view") return lastRouteSpan ? { traceId: lastRouteSpan.traceId, parentSpanId: lastRouteSpan.spanId, sampled: lastRouteSpan.sampled } : null;
            const rolled = rollover.currentTrace(getCurrentScope(), 1);
            return rolled ? { traceId: rolled.traceId, sampled: rolled.sampled } : null;
          },
          captureFetch: (run) => {
            captureStack.push(null);
            try {
              const result = run();
              return { result, trace: captureStack.pop() ?? null };
            } catch (e) {
              captureStack.pop();
              throw e;
            }
          },
        },
        doc: document,
        scope: globalThis,
        origin: location.origin,
        href: () => location.href,
        now: () => t,
        timeOrigin: 1_700_000_000_000,
        wall: () => 1_700_000_000_000 + t,
        random: () => 0.1,
        frame: (fn) => rafs.push(fn),
        setTimer,
        clearTimer,
        idle: (fn) => setTimer(fn, 0),
        observe: (type, fn) => {
          if (type !== "long-animation-frame") return null;
          onLongFrames = fn;
          return () => (onLongFrames = null);
        },
      });

      await advance(0);
      // 1. User sends a chat message post-idle -> triggers fetch instrumented by Sentry + RUM op.
      const sendBtn = document.getElementById("send")!;
      sendBtn.dispatchEvent(new Event("pointerdown", { bubbles: true }));
      await advance(10);
      sendBtn.dispatchEvent(new Event("click", { bubbles: true }));
      await globalThis.fetch(`${location.origin}/api/v1/sessions/mac-1/sess-1/messages`, { method: "POST" });
      emitLongFrame({ startTime: t - 5, duration: 85, blockingDuration: 35, scripts: [] });
      hubListeners.get("message_send_state")?.forEach((fn) => fn({ machine_id: "mac-1", session_id: "sess-1", state: "processing" }));
      await advance(150);
      hubListeners.get("delta")?.forEach((fn) => fn({ machine_id: "mac-1", session_id: "sess-1" }));
      await advance(150);

      // 2. Composer typing shares the same post-idle rollover trace bucket.
      const composer = document.getElementById("c")!;
      composer.dispatchEvent(new KeyboardEvent("keydown", { key: "x", bubbles: true }));
      await advance(TYPING_PAUSE_MS + 200);

      // 3. Idle long_frame and 60s layout probe attach to Sentry's reported pageload span (zero orphan view.span).
      emitLongFrame({ startTime: t, duration: 95, blockingDuration: 45, scripts: [] });
      await advance(PROBE_MS + FLUSH_MS);
      stopRum();
      await close(2_000);

      expect(outgoing).toHaveLength(1);
      const tp = outgoing[0]!.traceparent;
      expect(tp).toMatch(/^00-[0-9a-f]{32}-[0-9a-f]{16}-01$/);
      const httpTraceId = tp!.split("-")[1]!;
      expect(httpTraceId).not.toBe(pageloadJson.trace_id);

      const sendOp = rumSpans.find((s) => s.name === "chat.send")!;
      const replyOp = rumSpans.find((s) => s.name === "chat.reply")!;
      const typingOp = rumSpans.find((s) => s.name === "composer.input")!;
      const opLongFrame = rumSpans.find((s) => s.kind === "long_frame" && s.attrs?.op === "chat.send")!;
      const idleLongFrame = rumSpans.find((s) => s.kind === "long_frame" && !s.attrs?.op)!;
      const probeSpan = rumSpans.find((s) => s.kind === "probe")!;

      expect(sendOp.trace_id).toBe(httpTraceId);
      expect(replyOp.trace_id).toBe(httpTraceId);
      expect(replyOp.parent_id).toBe(sendOp.span_id);
      expect(opLongFrame.trace_id).toBe(httpTraceId);
      expect(opLongFrame.parent_id).toBe(sendOp.span_id);
      expect(typingOp.trace_id).toBe(httpTraceId);

      // Idle long_frame and layout probe attach to Sentry's real reported pageload span!
      expect(idleLongFrame.trace_id).toBe(pageloadJson.trace_id);
      expect(idleLongFrame.parent_id).toBe(pageloadJson.span_id);
      expect(probeSpan.trace_id).toBe(pageloadJson.trace_id);
      expect(probeSpan.parent_id).toBe(pageloadJson.span_id);
      // Every emitted long_frame/probe obeys server/internal/telemetry/web.go's non-empty 16-hex parent_id contract.
      for (const s of rumSpans.filter((span) => span.kind === "long_frame" || span.kind === "probe")) {
        expect(s.trace_id).toMatch(/^[0-9a-f]{32}$/);
        expect(s.trace_id).not.toBe("0".repeat(32));
        expect(s.parent_id).toMatch(/^[0-9a-f]{16}$/);
        expect(s.parent_id).not.toBe("0".repeat(16));
      }
      expect(rumSpans.filter((s) => s.kind === "page" || s.kind === "http")).toEqual([]);
      expect(sentrySent.some((env) => env.includes(pageloadJson.span_id))).toBe(true);
    } finally {
      globalThis.fetch = origFetch;
    }
  });

  it("emits a reported fallback page span so hub accepts long_frame and probe when Sentry has no reported route span", async () => {
    document.body.innerHTML = `<main><div><textarea data-composer-input id="c"></textarea></div></main>`;
    const rumSpans: WebSpan[] = [];
    let t = 2_000;
    let ids = 0;
    const timers: Array<{ at: number; id: number; fn: () => void }> = [];
    let onLongFrames: ((entries: LongFrameEntry[]) => void) | null = null;
    const emitLongFrame = (entry: LongFrameEntry) => onLongFrames?.([entry]);
    const routeSubs = new Set<() => void>();
    let currentPath = "/s/mac-1/sess-1";
    const setTimer = (fn: () => void, ms: number) => {
      const id = ++ids;
      timers.push({ at: t + Math.max(0, ms), id, fn });
      return id;
    };
    const clearTimer = (id: unknown) => {
      const idx = timers.findIndex((x) => x.id === id);
      if (idx >= 0) timers.splice(idx, 1);
    };
    const advance = async (ms: number) => {
      const until = t + ms;
      for (let i = 0; i < 5; i++) await Promise.resolve();
      for (;;) {
        const next = timers.reduce((m, x) => Math.min(m, x.at), Infinity);
        if (next > until) break;
        t = Math.max(t, next);
        timers.sort((a, b) => a.at - b.at || a.id - b.id);
        timers.shift()!.fn();
        for (let i = 0; i < 5; i++) await Promise.resolve();
      }
      t = until;
    };

    const rollover = backgroundTraceRollover({
      windowMs: 60_000,
      maxSpans: 50,
      now: () => 5_000,
      traceId: () => "c".repeat(32),
      sampleRand: () => 0.1,
    });
    init({
      dsn: "https://persona@persona.invalid/1",
      defaultIntegrations: false,
      integrations: [rollover, spanStreaming()],
      tracesSampleRate: 1,
      transport: (options) => createTransport(options, async () => ({ statusCode: 200 })),
    });

    const stopRum = startRum({
      send: async (spans) => {
        rumSpans.push(...spans);
        return { enabled: true, trace_ratio: 1 };
      },
      enabled: () => true,
      route: () => ({ route: parse(currentPath, "view=chat") as Route, search: "view=chat" }),
      subscribeRoute: (fn) => {
        routeSubs.add(fn);
        return () => routeSubs.delete(fn);
      },
      onHubEvent: () => () => {},
      modules: () => [],
      pathPattern,
      sdk: () => true,
      sdkTrace: {
        // Simulates Sentry active without a reported pageload/navigation route span.
        trace: (kind) => (kind === "view" ? null : { traceId: "c".repeat(32), sampled: true }),
      },
      doc: document,
      scope: globalThis,
      origin: location.origin,
      href: () => location.href,
      now: () => t,
      timeOrigin: 1_700_000_000_000,
      wall: () => 1_700_000_000_000 + t,
      random: () => 0.1,
      setTimer,
      clearTimer,
      idle: (fn) => setTimer(fn, 0),
      observe: (type, fn) => {
        if (type !== "long-animation-frame") return null;
        onLongFrames = fn;
        return () => (onLongFrames = null);
      },
    });

    await advance(0);
    emitLongFrame({ startTime: t, duration: 92, blockingDuration: 42, scripts: [] });
    await advance(PROBE_MS + FLUSH_MS);
    currentPath = "/s/mac-1/sess-2";
    routeSubs.forEach((fn) => fn());
    await advance(FLUSH_MS);
    stopRum();

    const fallbackPage = rumSpans.find((s) => s.kind === "page")!;
    const lf = rumSpans.find((s) => s.kind === "long_frame")!;
    const probe = rumSpans.find((s) => s.kind === "probe")!;
    expect(fallbackPage).toBeDefined();
    expect(lf).toMatchObject({ trace_id: fallbackPage.trace_id, parent_id: fallbackPage.span_id });
    expect(probe).toMatchObject({ trace_id: fallbackPage.trace_id, parent_id: fallbackPage.span_id });
    expect(lf.parent_id).toMatch(/^[0-9a-f]{16}$/);
    expect(probe.parent_id).toMatch(/^[0-9a-f]{16}$/);
  });
});
