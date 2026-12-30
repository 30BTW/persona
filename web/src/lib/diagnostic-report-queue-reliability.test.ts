// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  DiagnosticReportQueue,
  WEB_REPORT_QUEUE_STORAGE_KEY,
  WEB_REPORT_MAX_PAYLOAD_BYTES,
} from "./diagnostic-report-queue";

class MemoryStorage implements Storage {
  private values = new Map<string, string>();
  get length(): number { return this.values.size; }
  clear(): void { this.values.clear(); }
  getItem(key: string): string | null { return this.values.get(key) ?? null; }
  key(index: number): string | null { return [...this.values.keys()][index] ?? null; }
  removeItem(key: string): void { this.values.delete(key); }
  setItem(key: string, value: string): void { this.values.set(key, value); }
}

const report = (id: string) => ({ reason: "first_screen_stall", phase: "ws_not_open", nav_id: id });

describe("DiagnosticReportQueue reliability review cases", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it.each([400, 413, 415])("drops a permanent %s response instead of blocking the queue", async (status) => {
    const storage = new MemoryStorage();
    const fetchImpl = vi.fn().mockResolvedValue({ ok: false, status });
    const queue = new DiagnosticReportQueue({ storage, fetchImpl });

    queue.enqueue(report("nav-1"), "stall:nav-1");
    await queue.flush();

    expect(queue.size).toBe(0);
    expect(JSON.parse(storage.getItem(WEB_REPORT_QUEUE_STORAGE_KEY)!).entries).toEqual([]);
    queue.dispose();
  });

  it("discards malformed, non-plain and oversized stored payloads", () => {
    const storage = new MemoryStorage();
    const valid = {
      id: "e1", dedupeKey: "k1", queuedAt: 1,
      payload: report("nav-1"),
    };
    storage.setItem(WEB_REPORT_QUEUE_STORAGE_KEY, JSON.stringify({
      version: 1,
      entries: [
        valid,
        { ...valid, id: "e2", dedupeKey: "k2", payload: ["not-an-object"] },
        { ...valid, id: "e3", dedupeKey: "k3", payload: { message: "x".repeat(WEB_REPORT_MAX_PAYLOAD_BYTES + 100) } },
      ],
    }));
    const queue = new DiagnosticReportQueue({ storage, fetchImpl: vi.fn() });
    expect(queue.size).toBe(1);
    queue.dispose();
  });

  it("preserves another tab's entry when removing an acknowledged entry", async () => {
    const storage = new MemoryStorage();
    const firstFetch = vi.fn()
      .mockResolvedValueOnce({ ok: false, status: 503 })
      .mockResolvedValueOnce({ ok: true, status: 204 })
      .mockResolvedValue({ ok: false, status: 503 });
    const secondFetch = vi.fn().mockResolvedValue({ ok: false, status: 503 });
    const first = new DiagnosticReportQueue({ storage, fetchImpl: firstFetch });
    const second = new DiagnosticReportQueue({ storage, fetchImpl: secondFetch });

    first.enqueue(report("nav-1"), "stall:nav-1");
    await first.flush();
    second.enqueue(report("nav-2"), "stall:nav-2");
    await second.flush();
    expect(JSON.parse(storage.getItem(WEB_REPORT_QUEUE_STORAGE_KEY)!).entries).toHaveLength(2);

    await first.flush();
    const entries = JSON.parse(storage.getItem(WEB_REPORT_QUEUE_STORAGE_KEY)!).entries;
    expect(entries.map((entry: { payload: { nav_id: string } }) => entry.payload.nav_id)).toEqual(["nav-2"]);
    expect(first.size).toBe(1);

    first.dispose();
    second.dispose();
  });

  it("dispose stops scheduled retries", async () => {
    const fetchImpl = vi.fn().mockResolvedValue({ ok: false, status: 503 });
    const queue = new DiagnosticReportQueue({ storage: new MemoryStorage(), fetchImpl, retryDelayMs: 1_000 });
    queue.enqueue(report("nav-1"), "stall:nav-1");
    await queue.flush();
    expect(fetchImpl).toHaveBeenCalledTimes(1);

    queue.dispose();
    await vi.advanceTimersByTimeAsync(5_000);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
  });
});
