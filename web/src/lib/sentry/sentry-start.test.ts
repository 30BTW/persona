// @vitest-environment jsdom
import { close, createTransport, getClient, getCurrentScope, init, spanStreamingIntegration, startInactiveSpan } from "@sentry/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { backgroundTraceRollover, resetHealthWatermarkForTest, safeHealthDetail, spanStreaming, watchHealthMarks } from "./sentry-start";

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
