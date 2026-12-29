// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { Toasts } from "../ui/atoms";
import type { Overview } from "./types";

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

const mockAdmin = vi.hoisted(() => ({
  handler: null as ((path: string, method?: string, json?: unknown, assistantId?: string, signal?: AbortSignal) => Promise<unknown>) | null,
}));

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
});

vi.mock("./api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./api")>()),
  adminApi: (path: string, method = "GET", json?: unknown, assistantId?: string, signal?: AbortSignal) => {
    if (mockAdmin.handler) return mockAdmin.handler(path, method, json, assistantId, signal);
    return new Promise(() => {});
  },
  getMesh: () => new Promise(() => {}),
}));

vi.mock("./pages/Overview", () => ({ OverviewPage: () => null }));

const { Shell } = await import("./Shell");
const { share, useShared } = await import("./store");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flushMicrotasks = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const overview = (startedAt: string, name = "Hub A", restartRequired = false): Overview => ({
  hub: { name, version: "1.0.0", started_at: startedAt, can_restart: true, hub_id: "hub-1" },
  tls: null,
  restart: { required: restartRequired, reasons: restartRequired ? ["Config updated"] : [] },
  counts: { machines: 0, online: 0, devices: 0, sessions: 0 },
  mesh: null,
} as unknown as Overview);

const readShared = () => {
  let snap!: ReturnType<typeof useShared>;
  function Probe() {
    snap = useShared();
    return null;
  }
  const el = document.createElement("div");
  const r = createRoot(el);
  act(() => r.render(<Probe />));
  act(() => r.unmount());
  return snap;
};

beforeEach(() => {
  vi.useFakeTimers();
  mockAdmin.handler = null;
  share({
    restart: { required: false, reasons: [] },
    canRestart: false,
    tls: undefined,
    hubName: "",
    startedAt: "",
    hubId: "",
    mesh: undefined,
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("Admin Shell restart, logout, and initial overview lifecycle", () => {
  it("stops RestartBanner overview polling on unmount and suppresses stale store writes and toasts", async () => {
    let overviewCallsAfterRestart = 0;
    let restarted = false;

    mockAdmin.handler = async (path, method) => {
      if (path === "/restart" && method === "POST") {
        restarted = true;
        return {};
      }
      if (path === "/overview") {
        if (!restarted) return overview("t1", "Hub A", true);
        overviewCallsAfterRestart++;
        return overview("t2", "Hub After Restart", false);
      }
      return {};
    };

    act(() => root.render(<><Shell hubName="Hub A" onLogout={() => {}} /><Toasts /></>));
    await flushMicrotasks();

    const restartBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("admin-shell.restart_hub")))!;
    expect(restartBtn).toBeDefined();
    await act(async () => restartBtn.click());
    await flushMicrotasks();

    const confirmBtn = [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("admin-shell.restart"))!;
    expect(confirmBtn).toBeDefined();
    await act(async () => confirmBtn.click());
    await flushMicrotasks();

    // Unmount Shell (e.g. user signs out) while the restart poll timer is pending.
    const toastsBefore = document.body.querySelectorAll("[aria-live] > div").length;
    act(() => root.render(<Toasts />));
    await flushMicrotasks();

    // Advance well past multiple 1.5s polling intervals.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_000);
    });
    await flushMicrotasks();

    expect(overviewCallsAfterRestart).toBe(0);
    expect(readShared().startedAt).toBe("t1");
    expect(document.body.querySelectorAll("[aria-live] > div").length).toBe(toastsBefore);
  });

  it("blocks duplicate POST /restart calls on synchronous double-click", async () => {
    const restartGate = deferred<unknown>();
    let restartCalls = 0;

    mockAdmin.handler = async (path, method) => {
      if (path === "/overview") return overview("t1", "Hub A", true);
      if (path === "/restart" && method === "POST") {
        restartCalls++;
        return restartGate.promise;
      }
      return {};
    };

    act(() => root.render(<><Shell hubName="Hub A" onLogout={() => {}} /><Toasts /></>));
    await flushMicrotasks();

    const restartBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("admin-shell.restart_hub")))!;
    await act(async () => restartBtn.click());
    await flushMicrotasks();

    const confirmBtn = [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("admin-shell.restart"))!;
    await act(async () => {
      confirmBtn.click();
      confirmBtn.click();
    });
    expect(restartCalls).toBe(1);

    // Reject cleanly after unmount so no timer leaks.
    act(() => root.unmount());
    restartGate.reject(new Error("aborted"));
    await flushMicrotasks();
  });

  it("deduplicates Sign out clicks and ignores initial /overview completion after Shell unmount", async () => {
    const overviewGate = deferred<Overview>();
    const logoutGate = deferred<unknown>();
    let logoutCalls = 0;
    const onLogout = vi.fn();

    mockAdmin.handler = async (path, method) => {
      if (path === "/overview") return overviewGate.promise;
      if (path === "/logout" && method === "POST") {
        logoutCalls++;
        return logoutGate.promise;
      }
      return {};
    };

    act(() => root.render(<Shell hubName="Initial Hub" onLogout={onLogout} />));
    await flushMicrotasks();

    const signOutBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("admin-shell.sign_out")))!;
    expect(signOutBtn).toBeDefined();

    await act(async () => {
      signOutBtn.click();
      signOutBtn.click();
    });
    expect(logoutCalls).toBe(1);

    logoutGate.resolve({});
    await flushMicrotasks();
    expect(onLogout).toHaveBeenCalledTimes(1);

    // Unmount Shell, then resolve stale initial /overview response.
    act(() => root.unmount());
    overviewGate.resolve(overview("t-stale", "Stale Hub", true));
    await flushMicrotasks();

    expect(readShared().hubName).toBe("");
    expect(readShared().restart.required).toBe(false);
  });
});
