// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resetManagerChoice, setRosterDefault, settleRosterDefault } from "../lib/manager-choice";
import type { HealthReport } from "../lib/health-reports";
import { Toasts } from "../ui/atoms";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const mockHub = vi.hoisted(() => ({
  listeners: new Map<string, Set<() => void>>(),
  apiHandler: null as ((path: string, init?: { method?: string; signal?: AbortSignal }) => Promise<unknown>) | null,
  blobHandler: null as ((path: string, init?: { signal?: AbortSignal; onResponse?: (h: Headers, status: number) => void }) => Promise<Blob>) | null,
}));

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../lib/api", async (orig) => {
  const real = await orig<typeof import("../lib/api")>();
  return {
    ...real,
    api: async (path: string, init: { method?: string; signal?: AbortSignal } = {}) => {
      if (mockHub.apiHandler) return mockHub.apiHandler(path, init);
      return {};
    },
    apiBlob: async (path: string, init: { signal?: AbortSignal; onResponse?: (h: Headers, status: number) => void } = {}) => {
      if (mockHub.blobHandler) return mockHub.blobHandler(path, init);
      init.onResponse?.(new Headers({ "Content-Disposition": 'attachment; filename="health-intake-history.ndjson"' }), 200);
      return new Blob(['{"seq":1}\n'], { type: "application/x-ndjson" });
    },
  };
});

vi.mock("../lib/store", async (orig) => {
  const real = await orig<typeof import("../lib/store")>();
  return {
    ...real,
    onHubEvent: (type: string, l: () => void) => {
      const set = mockHub.listeners.get(type) ?? new Set<() => void>();
      set.add(l);
      mockHub.listeners.set(type, set);
      return () => void set.delete(l);
    },
  };
});

import { HealthReadOnlyPanel } from "./HealthReadOnlyPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const emitHello = async () => {
  await act(async () => {
    mockHub.listeners.get("hello")?.forEach((l) => l());
  });
  await flush();
};

const activeToasts = () => [...document.body.querySelectorAll<HTMLElement>("[aria-live] > div")];

beforeEach(() => {
  resetManagerChoice();
  mockHub.listeners.clear();
  mockHub.apiHandler = null;
  mockHub.blobHandler = null;
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  resetManagerChoice();
  vi.restoreAllMocks();
});

describe("HealthReadOnlyPanel async fencing and cancellation", () => {
  it("guards loadMore against synchronous double-click, aborts it on hello reconnect, and does not leave the button stuck busy", async () => {
    const loadMoreSignals: (AbortSignal | undefined)[] = [];
    const loadMoreGate = deferred<unknown>();
    let loadMoreCalls = 0;

    mockHub.apiHandler = async (path, init) => {
      if (path.startsWith("/assistant/health/history/intake")) {
        if (path.includes("after=2")) {
          loadMoreCalls++;
          loadMoreSignals.push(init?.signal);
          return loadMoreGate.promise;
        }
        return {
          changes: [
            { id: "i1", kind: "water", amount: 300, at: "2026-12-20T08:00:00Z", note: "Morning", seq: 1, created_at: "2026-12-20T08:00:00Z" },
            { id: "i2", kind: "water", amount: 250, at: "2026-12-20T09:00:00Z", note: "Midday", seq: 2, created_at: "2026-12-20T09:00:00Z" },
          ],
          next: "2",
          has_more: true,
        };
      }
      return {};
    };

    act(() => root.render(<><HealthReadOnlyPanel mid="mac-a" /><Toasts /></>));
    await flush();

    const btn = host.querySelector<HTMLButtonElement>('[data-testid="health-history-load-more"]')!;
    expect(btn).not.toBeNull();

    // Rapid synchronous double-click must only dispatch one pagination request.
    await act(async () => {
      btn.click();
      btn.click();
    });
    expect(loadMoreCalls).toBe(1);
    expect(loadMoreSignals[0]).toBeDefined();
    expect(loadMoreSignals[0]?.aborted).toBe(false);

    // Hub reconnect reloads page 1 without reset; it must abort the superseded loadMore
    // and clear loadingMore so the Load more button is interactive again.
    await emitHello();
    expect(loadMoreSignals[0]?.aborted).toBe(true);

    const btnAfterHello = host.querySelector<HTMLButtonElement>('[data-testid="health-history-load-more"]')!;
    expect(btnAfterHello.disabled).toBe(false);

    // Resolving the superseded loadMore must be ignored.
    loadMoreGate.resolve({
      changes: [{ id: "stale", kind: "protein", amount: 99, at: "2026-12-20T10:00:00Z", note: "Stale row", seq: 3, created_at: "2026-12-20T10:00:00Z" }],
      next: "3",
      has_more: false,
    });
    await flush();
    expect(host.textContent).not.toContain("Stale row");
    expect(host.querySelector<HTMLButtonElement>('[data-testid="health-history-load-more"]')?.disabled).toBe(false);
  });

  it("guards export against double-click, aborts in-flight export on tab switch and unmount, and suppresses post-unmount toast", async () => {
    const exportCalls: { path: string; signal: AbortSignal | undefined; gate: Deferred<Blob> }[] = [];

    mockHub.apiHandler = async (path) => {
      if (path.startsWith("/assistant/health/history/")) {
        return { changes: [], next: "0", has_more: false };
      }
      return {};
    };

    mockHub.blobHandler = async (path, init) => {
      const gate = deferred<Blob>();
      exportCalls.push({ path, signal: init?.signal, gate });
      init?.onResponse?.(new Headers({ "Content-Disposition": 'attachment; filename="export.ndjson"' }), 200);
      return gate.promise;
    };

    const prevCreate = URL.createObjectURL;
    const prevRevoke = URL.revokeObjectURL;
    URL.createObjectURL = vi.fn(() => "blob:test-export");
    URL.revokeObjectURL = vi.fn();
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});

    try {
      act(() => root.render(<><HealthReadOnlyPanel mid="mac-a" /><Toasts /></>));
      await flush();

      const exportBtn = host.querySelector<HTMLButtonElement>('[data-testid="health-history-export"]')!;
      await act(async () => {
        exportBtn.click();
        exportBtn.click();
      });
      expect(exportCalls).toHaveLength(1);
      expect(exportCalls[0].signal).toBeDefined();
      expect(exportCalls[0].signal?.aborted).toBe(false);

      // Switching tabs must abort the in-flight intake export.
      await act(async () => {
        host.querySelector<HTMLButtonElement>('[data-testid="health-history-tab-strength"]')!.click();
      });
      await flush();
      expect(exportCalls[0].signal?.aborted).toBe(true);

      // Start an export on strength, then unmount while it is still pending.
      const strengthExportBtn = host.querySelector<HTMLButtonElement>('[data-testid="health-history-export"]')!;
      await act(async () => {
        strengthExportBtn.click();
      });
      expect(exportCalls).toHaveLength(2);
      expect(exportCalls[1].signal?.aborted).toBe(false);

      const toastsBefore = activeToasts().length;
      act(() => root.render(<Toasts />));
      await flush();
      expect(exportCalls[1].signal?.aborted).toBe(true);

      // Even if a late promise resolves after unmount, no toast should appear.
      exportCalls[1].gate.resolve(new Blob(['{"seq":1}\n'], { type: "application/x-ndjson" }));
      await flush();
      expect(activeToasts().length).toBe(toastsBefore);
    } finally {
      URL.createObjectURL = prevCreate;
      URL.revokeObjectURL = prevRevoke;
    }
  });

  it("blocks duplicate report deletes on synchronous double-click", async () => {
    const deleteGate = deferred<unknown>();
    const deletes: string[] = [];

    mockHub.apiHandler = async (path, init) => {
      if (init?.method === "DELETE") {
        deletes.push(path);
        return deleteGate.promise;
      }
      if (path.endsWith("/health/reports")) {
        return {
          reports: deletes.length
            ? []
            : [{ name: "m1.pdf", title: "M1 Report", size: 512, modified_at: "2026-12-01T00:00:00Z" }],
        };
      }
      return {};
    };

    act(() => root.render(<><HealthReadOnlyPanel mid="mac-a" allowDelete /><Toasts /></>));
    await flush();

    const reportRow = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("M1 Report"))!;
    await act(async () => reportRow.click());
    await flush();
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-report-delete"]')!.click());
    await flush();

    const confirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="health-report-delete-confirm"]')!;
    await act(async () => {
      confirmBtn.click();
      confirmBtn.click();
    });
    deleteGate.resolve({});
    await flush();
    expect(deletes).toEqual(["/machines/mac-a/health/reports/m1.pdf"]);
  });

  it("suppresses stale error toasts when an in-flight report or memory delete rejects after a settled default-manager switch", async () => {
    setRosterDefault("m1");
    settleRosterDefault();

    let manager = "m1";
    const reportDeleteGate = deferred<unknown>();
    const memDeleteGate = deferred<unknown>();
    const deletes: string[] = [];

    mockHub.apiHandler = async (path, init) => {
      if (init?.method === "DELETE") {
        deletes.push(path);
        if (path.includes("/health/reports/")) return reportDeleteGate.promise;
        return memDeleteGate.promise;
      }
      if (path.endsWith("/health/reports")) {
        const reports: HealthReport[] = manager === "m1"
          ? [{ name: "m1.pdf", title: "M1 Report", size: 512, modified_at: "2026-12-01T00:00:00Z" }]
          : [{ name: "m2.pdf", title: "M2 Report", size: 512, modified_at: "2026-12-01T00:00:00Z" }];
        return { reports };
      }
      if (path.startsWith("/assistant/memory?space=health")) {
        return manager === "m1"
          ? { files: [{ name: "m1-note.md", content: "# M1 Note\nBody", updated_at: "2026-12-01T00:00:00Z" }] }
          : { files: [{ name: "m2-note.md", content: "# M2 Note\nBody", updated_at: "2026-12-01T00:00:00Z" }] };
      }
      return {};
    };

    act(() => root.render(<><HealthReadOnlyPanel mid="mac-a" allowDelete /><Toasts /></>));
    await flush();

    // Start M1 report delete.
    const reportRow = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("M1 Report"))!;
    await act(async () => reportRow.click());
    await flush();
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-report-delete"]')!.click());
    await flush();
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-report-delete-confirm"]')!.click());
    await flush();

    // Start M1 memory delete as well.
    const memRow = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("m1 note"))!;
    await act(async () => memRow.click());
    await flush();
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-memory-delete"]')!.click());
    await flush();
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-memory-delete-confirm"]')!.click());
    await flush();

    const toastsBefore = activeToasts().length;

    // Switch default manager to M2 while both M1 DELETEs are still in flight.
    manager = "m2";
    act(() => setRosterDefault("m2"));
    await flush();
    expect(host.textContent).toContain("M2 Report");
    expect(host.textContent).toContain("m2 note");

    // Reject both stale M1 DELETEs: neither may toast on M2's screen.
    reportDeleteGate.reject(new Error("m1 report delete failed"));
    memDeleteGate.reject(new Error("m1 memory delete failed"));
    await flush();
    expect(deletes).toEqual([
      "/machines/mac-a/health/reports/m1.pdf",
      "/assistant/memory/m1-note.md?space=health",
    ]);
    expect(activeToasts().length).toBe(toastsBefore);
  });

  it("blocks duplicate memory deletes on synchronous double-click", async () => {
    const deleteGate = deferred<unknown>();
    const deletes: string[] = [];

    mockHub.apiHandler = async (path, init) => {
      if (init?.method === "DELETE") {
        deletes.push(path);
        return deleteGate.promise;
      }
      if (path.startsWith("/assistant/memory?space=health")) {
        return {
          files: deletes.length
            ? []
            : [{ name: "m1-note.md", content: "# M1 Note\nBody", updated_at: "2026-12-01T00:00:00Z" }],
        };
      }
      return {};
    };

    act(() => root.render(<><HealthReadOnlyPanel mid="mac-a" allowDelete /><Toasts /></>));
    await flush();

    const memRow = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("m1 note"))!;
    await act(async () => memRow.click());
    await flush();
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-memory-delete"]')!.click());
    await flush();

    const confirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="health-memory-delete-confirm"]')!;
    await act(async () => {
      confirmBtn.click();
      confirmBtn.click();
    });
    deleteGate.resolve({});
    await flush();
    expect(deletes).toEqual(["/assistant/memory/m1-note.md?space=health"]);
  });
});
