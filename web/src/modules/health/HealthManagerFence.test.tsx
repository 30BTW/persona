// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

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
  features: ["health_intake", "health_items"] as string[],
  listeners: new Map<string, Set<() => void>>(),
  handler: null as ((path: string, init: { method?: string; json?: Record<string, unknown> }) => Promise<unknown>) | null,
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: async (path: string, init: { method?: string; json?: Record<string, unknown> } = {}) => {
      if (mockHub.handler) return mockHub.handler(path, init);
      return {};
    },
  };
});

vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T): T =>
      select({ ...real.getState(), features: mockHub.features } as ReturnType<typeof real.getState>),
    onHubEvent: (type: string, l: () => void) => {
      mockHub.listeners.set(type, (mockHub.listeners.get(type) ?? new Set()).add(l));
      return () => void mockHub.listeners.get(type)?.delete(l);
    },
  };
});

vi.mock("../../views/chat/ChatView", () => ({ ChatView: () => null }));

import { resetManagerChoice, setRosterDefault, settleRosterDefault } from "../../lib/manager-choice";
import { Health } from "./Health";
import { HealthReports } from "./HealthReports";
import { useHealthIntake, type HealthIntake } from "./useHealthIntake";
import { useHealthItems, type HealthItems } from "./useHealthItems";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
});

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  resetManagerChoice();
  mockHub.features = ["health_intake", "health_items"];
  mockHub.listeners.clear();
  mockHub.handler = null;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
});

describe("Health hooks default-manager and request fencing", () => {
  it("useHealthIntake reloads on settled default-manager switch and drops late writes from the previous manager", async () => {
    setRosterDefault("m1");
    settleRosterDefault();

    let manager = "m1";
    const oldWrite = deferred<{ entry: { id: string; kind: "water"; amount: number; at: string; note: string; seq: number; created_at: string }; today: { water: number; protein: number } }>();
    let intakeGets = 0;

    mockHub.handler = async (path, init) => {
      if (path.startsWith("/assistant/health/intake")) {
        if ((init.method ?? "GET") === "POST") return oldWrite.promise;
        intakeGets++;
        return manager === "m1"
          ? { water: { today: 500, goal: 2000 }, protein: { today: 20, goal: 80 } }
          : { water: { today: 1200, goal: 2500 }, protein: { today: 55, goal: 100 } };
      }
      return {};
    };

    let latest!: HealthIntake;
    function Probe() {
      latest = useHealthIntake();
      return null;
    }

    act(() => root.render(<Probe />));
    await flush();
    expect(latest.rings?.water.today).toBe(500);
    expect(intakeGets).toBe(1);

    // Start a write against m1 that stays in flight across the default-manager switch.
    let writePromise!: Promise<unknown>;
    act(() => {
      writePromise = latest.log({ id: "w1", kind: "water", amount: 250, at: "2026-12-09T00:00:00Z" });
    });
    await flush();
    expect(latest.rings?.water.today).toBe(750);

    // Move the settled default manager to m2: intake must reload m2 immediately without waiting on m1's write.
    manager = "m2";
    act(() => setRosterDefault("m2"));
    await flush();
    expect(intakeGets).toBe(2);
    expect(latest.rings?.water.today).toBe(1200);
    expect(latest.rings?.water.goal).toBe(2500);

    // Resolving m1's late write must not overwrite m2's totals.
    oldWrite.resolve({
      entry: { id: "w1", kind: "water", amount: 250, at: "2026-12-09T00:00:00Z", note: "", seq: 1, created_at: "2026-12-09T00:00:00Z" },
      today: { water: 750, protein: 20 },
    });
    await act(async () => { await writePromise; });
    await flush();
    expect(latest.rings?.water.today).toBe(1200);
    expect(latest.rings?.protein.today).toBe(55);
  });

  it("useHealthItems fences in-flight reads when disabled and clears errors on settled default-manager switch", async () => {
    setRosterDefault("m1");
    settleRosterDefault();

    const readGate = deferred<{ catalog: { id: string; source: string }[]; items: string[]; revision: number; saved: boolean }>();
    let mode: "gate" | "fail" | "ok" = "gate";

    mockHub.handler = async (path) => {
      if (path.startsWith("/assistant/health/items")) {
        if (mode === "gate") return readGate.promise;
        if (mode === "fail") throw new Error("m1 offline");
        return { catalog: [{ id: "water", source: "persona" }], items: ["water"], revision: 2, saved: true };
      }
      return {};
    };

    let latest!: HealthItems;
    function Probe({ tick }: { tick: number }) {
      void tick;
      latest = useHealthItems();
      return null;
    }

    act(() => root.render(<Probe tick={0} />));
    await flush();
    expect(latest.state).toBeNull();

    // Disable health_items while the first read is still pending; its late response must be discarded.
    mockHub.features = [];
    act(() => root.render(<Probe tick={1} />));
    await flush();

    readGate.resolve({ catalog: [{ id: "water", source: "persona" }], items: ["water"], revision: 1, saved: true });
    await flush();
    expect(latest.state).toBeNull();

    // Re-enable with a failure on m1, then move default manager to m2 with a pending read: old error must clear immediately.
    const m2Gate = deferred<{ catalog: { id: string; source: string }[]; items: string[]; revision: number; saved: boolean }>();
    mode = "fail";
    mockHub.features = ["health_intake", "health_items"];
    act(() => root.render(<Probe tick={2} />));
    await flush();
    expect(latest.error).toContain("m1 offline");

    mockHub.handler = async (path) => {
      if (path.startsWith("/assistant/health/items")) return m2Gate.promise;
      return {};
    };
    act(() => setRosterDefault("m2"));
    await flush();
    expect(latest.error).toBe("");
    m2Gate.resolve({ catalog: [{ id: "water", source: "persona" }], items: ["water"], revision: 2, saved: true });
    await flush();
    expect(latest.state?.revision).toBe(2);
  });

  it("HealthReports resets on mid change and ignores slower responses from a previous machine", async () => {
    const gateA = deferred<{ reports: { name: string; title: string; size: number; modified_at: string }[] }>();
    mockHub.handler = async (path) => {
      if (path.includes("/machines/mac-a/")) return gateA.promise;
      if (path.includes("/machines/mac-b/")) {
        return { reports: [{ name: "b.pdf", title: "Mac B Checkup", size: 256, modified_at: "2026-12-01T00:00:00Z" }] };
      }
      return { reports: [] };
    };

    act(() => root.render(<HealthReports mid="mac-a" version={0} />));
    await flush();

    // Switch to mac-b before mac-a answers.
    act(() => root.render(<HealthReports mid="mac-b" version={0} />));
    await flush();
    expect(host.textContent).toContain("Mac B Checkup");

    // mac-a's late response must not overwrite mac-b's reports.
    gateA.resolve({ reports: [{ name: "a.pdf", title: "Mac A Stale", size: 64, modified_at: "2026-11-01T00:00:00Z" }] });
    await flush();
    expect(host.textContent).toContain("Mac B Checkup");
    expect(host.textContent).not.toContain("Mac A Stale");

    // Clearing mid must drop mac-b's reports immediately.
    act(() => root.render(<HealthReports mid={undefined} unavailable="manager unavailable" version={0} />));
    await flush();
    expect(host.textContent).not.toContain("Mac B Checkup");
    expect(host.textContent).toContain("manager unavailable");
  });

  it("Health reloads conversations and machine reports when the settled default manager moves", async () => {
    setRosterDefault("m1");
    settleRosterDefault();

    let manager = "m1";
    const reportMachines: string[] = [];
    mockHub.handler = async (path) => {
      if (path.startsWith("/assistant?space=health")) {
        return manager === "m1"
          ? {
              machine_id: "mac-a",
              conversations: [{ session_id: "c1", title: "Manager 1 Sleep", space: "health", updated_at: "2026-12-09T01:00:00Z" }],
            }
          : {
              machine_id: "mac-b",
              conversations: [{ session_id: "c2", title: "Manager 2 Steps", space: "health", updated_at: "2026-12-09T02:00:00Z" }],
            };
      }
      if (path.includes("/health/reports")) {
        const m = path.includes("mac-b") ? "mac-b" : "mac-a";
        reportMachines.push(m);
        return {
          reports: [{ name: `${m}.pdf`, title: m === "mac-b" ? "Report B" : "Report A", size: 128, modified_at: "2026-12-01T00:00:00Z" }],
        };
      }
      if (path.startsWith("/assistant/memory")) {
        return manager === "m1"
          ? { files: [{ name: "m1-allergy.md", content: "# M1 Allergy\nPeanuts", updated_at: "2026-12-09T01:00:00Z" }] }
          : { files: [{ name: "m2-goal.md", content: "# M2 Goal\nRun 5k", updated_at: "2026-12-09T02:00:00Z" }] };
      }
      if (path.startsWith("/assistant/health/items")) return { catalog: [{ id: "water", source: "persona" }], items: ["water"], revision: 1, saved: true };
      if (path.startsWith("/assistant/health/intake")) return { water: { today: 500, goal: 2000 }, protein: { today: 20, goal: 80 } };
      return {};
    };

    act(() => root.render(<Health fresh onToggleSidebar={() => {}} />));
    await flush();
    expect(host.textContent).toContain("Manager 1 Sleep");
    expect(host.textContent).toContain("Report A");
    expect(host.textContent).toContain("m1 allergy");

    manager = "m2";
    act(() => setRosterDefault("m2"));
    await flush();
    expect(host.textContent).toContain("Manager 2 Steps");
    expect(host.textContent).not.toContain("Manager 1 Sleep");
    expect(host.textContent).toContain("Report B");
    expect(host.textContent).toContain("m2 goal");
    expect(host.textContent).not.toContain("m1 allergy");
    expect(reportMachines).toContain("mac-b");
  });
});
