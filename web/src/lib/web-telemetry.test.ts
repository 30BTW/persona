import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { BATCH, FLUSH_MS, LONG_FRAME_MS, MAX_QUEUED, startWebTelemetry, type Measure } from "./web-telemetry";

type Entry = PerformanceEntry & { interactionId?: number; value?: number; hadRecentInput?: boolean };

function harness(opts: { nav?: Partial<PerformanceNavigationTiming>; types?: string[]; enabled?: boolean } = {}) {
  const handlers = new Map<string, (entries: Entry[]) => void>();
  const sent: Measure[][] = [];
  const keepalives: (boolean | undefined)[] = [];
  let hide: () => void = () => {};
  let on = opts.enabled ?? true;
  let serverOn = true;
  const stop = startWebTelemetry({
    send: async (m, keepalive) => {
      sent.push(m);
      keepalives.push(keepalive);
      return serverOn;
    },
    enabled: () => on,
    observe: (type, fn) => {
      if (opts.types && !opts.types.includes(type)) return null;
      handlers.set(type, fn);
      return () => handlers.delete(type);
    },
    navigation: () => opts.nav as PerformanceNavigationTiming | undefined,
    onHidden: (fn) => {
      hide = fn;
      return () => (hide = () => {});
    },
  });
  const entry = (e: Partial<Entry>) => ({ name: "", entryType: "", startTime: 0, duration: 0, toJSON: () => ({}), ...e }) as Entry;
  return {
    sent,
    keepalives,
    stop,
    emit: (type: string, ...es: Partial<Entry>[]) => handlers.get(type)?.(es.map(entry)),
    observed: () => [...handlers.keys()],
    hide: () => hide(),
    setEnabled: (v: boolean) => (on = v),
    setServerOn: (v: boolean) => (serverOn = v),
  };
}

const flushTimers = async () => {
  await vi.advanceTimersByTimeAsync(FLUSH_MS);
};

describe("web telemetry", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("sends the page load once and long frames as they come, numbers only", async () => {
    const h = harness({ nav: { responseStart: 120.4, domContentLoadedEventEnd: 640, loadEventEnd: 0 } });
    h.emit("long-animation-frame", { duration: LONG_FRAME_MS - 1 }, { duration: 180.6 });
    await flushTimers();
    expect(h.sent).toEqual([
      [
        { name: "ttfb", value: 120 },
        { name: "dom_ready", value: 640 },
        { name: "long_frame", value: 181 },
      ],
    ]);
    expect(JSON.stringify(h.sent)).not.toMatch(/https?:|\//);
  });

  it("sends a page view's vitals when the page is hidden, then starts them again", async () => {
    const h = harness();
    h.emit("largest-contentful-paint", { startTime: 900 }, { startTime: 1840 });
    h.emit("event", { duration: 300 }, { duration: 96, interactionId: 7 }, { duration: 210, interactionId: 8 });
    h.emit("layout-shift", { value: 0.02 }, { value: 0.5, hadRecentInput: true }, { value: 0.015 });
    h.hide();
    await vi.runOnlyPendingTimersAsync();
    expect(h.sent.flat()).toEqual([
      { name: "lcp", value: 1840 },
      { name: "inp", value: 210 },
      { name: "cls", value: 35 },
    ]);
    h.hide();
    await flushTimers();
    expect(h.sent).toHaveLength(1); // nothing new measured: nothing sent
  });

  it("falls back to long tasks where the browser has no long animation frames", () => {
    const h = harness({ types: ["longtask", "event"] });
    expect(h.observed().sort()).toEqual(["event", "longtask"]);
  });

  it("sends nothing while the feature is off, at most a batch at a time, and keeps at most MAX_QUEUED", async () => {
    const h = harness({ enabled: false });
    for (let i = 0; i < MAX_QUEUED + 20; i++) h.emit("long-animation-frame", { duration: 60 });
    await flushTimers();
    expect(h.sent).toHaveLength(0);
    h.setEnabled(true);
    await flushTimers();
    await flushTimers();
    await flushTimers();
    expect(h.sent.map((b) => b.length)).toEqual([BATCH, MAX_QUEUED - BATCH]);
  });

  it("stops when the server says telemetry is off", async () => {
    const h = harness();
    h.setServerOn(false);
    h.emit("long-animation-frame", { duration: 70 });
    await flushTimers();
    expect(h.sent).toHaveLength(1);
    expect(h.observed()).toEqual([]);
    h.emit("long-animation-frame", { duration: 70 });
    await flushTimers();
    expect(h.sent).toHaveLength(1);
  });

  it("passes keepalive=true on hide and flushes vitals even while a periodic send is still in flight", async () => {
    const handlers = new Map<string, (entries: Entry[]) => void>();
    const calls: Array<{ measures: Measure[]; keepalive?: boolean }> = [];
    let releasePeriodic!: () => void;
    let hide!: () => void;
    const stop = startWebTelemetry({
      send: (measures, keepalive) => {
        calls.push({ measures, keepalive });
        if (!keepalive) {
          return new Promise<boolean>((resolve) => {
            releasePeriodic = () => resolve(true);
          });
        }
        return Promise.resolve(true);
      },
      enabled: () => true,
      observe: (type, fn) => {
        handlers.set(type, fn);
        return () => handlers.delete(type);
      },
      navigation: () => undefined,
      onHidden: (fn) => {
        hide = fn;
        return () => {};
      },
    });
    const entry = (e: Partial<Entry>) => ({ name: "", entryType: "", startTime: 0, duration: 0, toJSON: () => ({}), ...e }) as Entry;
    handlers.get("long-animation-frame")?.([entry({ duration: 80 })]);
    await flushTimers();
    expect(calls).toHaveLength(1);
    expect(calls[0]!.keepalive).toBe(false);

    // While the periodic send is still pending, page hides with LCP/INP/CLS recorded.
    handlers.get("largest-contentful-paint")?.([entry({ startTime: 1400 })]);
    handlers.get("event")?.([entry({ duration: 150, interactionId: 3 })]);
    handlers.get("layout-shift")?.([entry({ value: 0.04 })]);
    hide();
    expect(calls).toHaveLength(2);
    expect(calls[1]).toEqual({
      keepalive: true,
      measures: [
        { name: "lcp", value: 1400 },
        { name: "inp", value: 150 },
        { name: "cls", value: 40 },
      ],
    });
    releasePeriodic();
    await Promise.resolve();
    stop();
  });
});
