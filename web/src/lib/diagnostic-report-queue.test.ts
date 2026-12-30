// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  DiagnosticReportQueue,
  WEB_REPORT_QUEUE_STORAGE_KEY,
  type DiagnosticPayload,
} from "./diagnostic-report-queue";

class MemoryStorage implements Storage {
  private values = new Map<string, string>();

  get length(): number {
    return this.values.size;
  }

  clear(): void {
    this.values.clear();
  }

  getItem(key: string): string | null {
    return this.values.get(key) ?? null;
  }

  key(index: number): string | null {
    return [...this.values.keys()][index] ?? null;
  }

  removeItem(key: string): void {
    this.values.delete(key);
  }

  setItem(key: string, value: string): void {
    this.values.set(key, value);
  }
}

const report: DiagnosticPayload = {
  reason: "first_screen_stall",
  phase: "ws_not_open",
  nav_id: "nav-1",
};

describe("DiagnosticReportQueue", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("uses keepalive and removes an entry only after a successful acknowledgement", async () => {
    const storage = new MemoryStorage();
    const fetchImpl = vi.fn().mockResolvedValue({ ok: true, status: 204 });
    const queue = new DiagnosticReportQueue({ storage, fetchImpl });

    expect(queue.enqueue(report, "stall:nav-1")).toBe(true);
    await queue.flush();

    expect(fetchImpl).toHaveBeenCalledTimes(1);
    const [url, init] = fetchImpl.mock.calls[0]!;
    expect(url).toBe("/api/v1/web-boot-errors");
    expect(init).toMatchObject({ method: "POST", keepalive: true, credentials: "same-origin" });
    expect(JSON.parse(init.body)).toEqual(report);
    expect(queue.size).toBe(0);
    expect(JSON.parse(storage.getItem(WEB_REPORT_QUEUE_STORAGE_KEY)!).entries).toEqual([]);
    queue.dispose();
  });

  it("retains the pending entry after a non-2xx response and clears it on a later success", async () => {
    const storage = new MemoryStorage();
    const fetchImpl = vi.fn()
      .mockResolvedValueOnce({ ok: false, status: 503 })
      .mockResolvedValueOnce({ ok: true, status: 204 });
    const queue = new DiagnosticReportQueue({ storage, fetchImpl, retryDelayMs: 1_000 });

    queue.enqueue(report, "stall:nav-1");
    await queue.flush();
    expect(queue.size).toBe(1);
    expect(storage.getItem(WEB_REPORT_QUEUE_STORAGE_KEY)).toContain("first_screen_stall");

    await vi.advanceTimersByTimeAsync(1_000);
    await queue.flush();
    expect(fetchImpl).toHaveBeenCalledTimes(2);
    expect(queue.size).toBe(0);
    queue.dispose();
  });

  it("retains entries after a network failure and reloads them into a later queue", async () => {
    const storage = new MemoryStorage();
    const failingFetch = vi.fn().mockRejectedValue(new Error("offline"));
    const first = new DiagnosticReportQueue({ storage, fetchImpl: failingFetch });
    first.enqueue(report, "stall:nav-1");
    await first.flush();
    expect(first.size).toBe(1);
    first.dispose();

    const succeedingFetch = vi.fn().mockResolvedValue({ ok: true, status: 204 });
    const restored = new DiagnosticReportQueue({ storage, fetchImpl: succeedingFetch });
    expect(restored.size).toBe(1);
    await restored.flush();
    expect(succeedingFetch).toHaveBeenCalledTimes(1);
    expect(restored.size).toBe(0);
    restored.dispose();
  });

  it("deduplicates the same navigation and bounds stored entries", async () => {
    const storage = new MemoryStorage();
    const fetchImpl = vi.fn().mockResolvedValue({ ok: false, status: 429 });
    const queue = new DiagnosticReportQueue({ storage, fetchImpl, maxEntries: 2 });

    expect(queue.enqueue(report, "stall:nav-1")).toBe(true);
    expect(queue.enqueue({ ...report, phase: "lazy_route" }, "stall:nav-1")).toBe(false);
    expect(queue.size).toBe(1);

    queue.enqueue({ ...report, nav_id: "nav-2" }, "stall:nav-2");
    queue.enqueue({ ...report, nav_id: "nav-3" }, "stall:nav-3");
    expect(queue.size).toBe(2);
    const stored = JSON.parse(storage.getItem(WEB_REPORT_QUEUE_STORAGE_KEY)!) as {
      entries: Array<{ payload: DiagnosticPayload }>;
    };
    expect(stored.entries.map((entry) => entry.payload.nav_id)).toEqual(["nav-2", "nav-3"]);
    await queue.flush();
    queue.dispose();
  });

  it("ignores corrupted storage and oversized payloads", () => {
    const storage = new MemoryStorage();
    storage.setItem(WEB_REPORT_QUEUE_STORAGE_KEY, "{not-json");
    const queue = new DiagnosticReportQueue({ storage, fetchImpl: vi.fn() });
    expect(queue.size).toBe(0);
    expect(queue.enqueue({ message: "x".repeat(8 * 1024) })).toBe(false);
    expect(queue.size).toBe(0);
    queue.dispose();
  });
});
