// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";

const hub = vi.hoisted(() => ({
  respond: null as ((path: string, init?: { signal?: AbortSignal }) => Promise<unknown> | undefined) | null,
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: vi.fn((path: string, init?: { signal?: AbortSignal }) => {
      const custom = hub.respond?.(path, init);
      if (custom) return custom;
      const base = path.split("?")[0];
      if (base === "/usage/windows") return Promise.resolve({ accounts: [] });
      if (base === "/push/stats/daily") return Promise.resolve({ since: "2026-12-01", days: [] });
      if (base === "/hub/errors/summary") return Promise.resolve({ errors: 2, errors_hours: 24, buckets: [] });
      return Promise.reject(new Error(`MorningSystem fencing test: unmocked api path ${path}`));
    }),
  };
});

const storeFake = vi.hoisted(() => ({
  features: ["usage_day", "kb_stats"] as string[],
  todoBoard: null as unknown,
}));

vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: typeof storeFake) => T): T => select(storeFake),
  };
});

vi.mock("./charts/PushGradingChart", () => ({ PushGradingChart: () => null }));
vi.mock("./charts/TodoStatusChart", () => ({ TodoStatusChart: () => null }));
vi.mock("./charts/TokenWeekChart", () => ({ TokenWeekChart: () => null }));
vi.mock("./HubErrorSummaryDialog", () => ({
  HubErrorSummaryDialog: ({ open, errors }: { open: boolean; errors: number }) =>
    open ? <div data-testid="hub-error-summary-dialog">{`errors:${errors}`}</div> : null,
}));

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  g.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
  g.matchMedia ??= (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} });
  Object.defineProperty(HTMLElement.prototype, "clientWidth", { configurable: true, get: () => 360 });
});

import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { chooseManager, resetManagerChoice, shownManager } from "../../lib/manager-choice";
import { formatTokens } from "../../lib/tokens";
import { localDayKey } from "./charts/token-week";
import { Knowledge, PersonaRunning, Tokens } from "./MorningSystem";

interface Deferred<T = unknown> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T = unknown>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const DAY_MS = 86_400_000;

function daysAnswer(yesterday: string, today: string, yesterdayTokens: number) {
  return {
    usage: {
      zone: "UTC",
      days: [
        { date: yesterday, cache_read: yesterdayTokens },
        { date: today, cache_read: 1_000 },
      ],
    },
  };
}

function dayAnswer(yesterday: string, machineName: string, totalTokens: number) {
  const tokens = { cache_read: totalTokens };
  return {
    usage: {
      date: yesterday,
      total: tokens,
      machines: [{ key: machineName, name: machineName, tokens }],
      models: [],
    },
  };
}

function kbStatsAnswer(total: number, ready = true) {
  return {
    entries: { total },
    counts_ready: ready,
  };
}

const flush = async (ticks = 5) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

describe("MorningSystem credential-owner and manager scope fencing", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("en");
    hub.respond = null;
    storeFake.features = ["usage_day", "kb_stats"];
    resetManagerChoice();
    setToken("tok-hub-a", "id-a");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    hub.respond = null;
    resetManagerChoice();
    vi.useRealTimers();
    await initI18n("zh-Hans");
  });

  it("refetches Tokens and YesterdayParts on credentialOwner switch for the same manager and discards stale Hub A settlements", async () => {
    const yesterday = localDayKey(new Date(Date.now() - DAY_MS));
    const today = localDayKey(new Date());
    const pending: Array<{ owner: string; path: string; gate: Deferred; signal?: AbortSignal }> = [];

    hub.respond = (path, init) => {
      if (path.startsWith("/usage/days") || path === "/usage/day") {
        const gate = deferred();
        pending.push({ owner: credentialOwner(), path, gate, signal: init?.signal });
        return gate.promise;
      }
      return undefined;
    };

    await act(async () => root.render(<Tokens />));
    await flush();
    expect(pending.filter((p) => p.path.startsWith("/usage/days"))).toHaveLength(1);
    const hubADays = pending[0];

    await act(async () => {
      hubADays.gate.resolve(daysAnswer(yesterday, today, 510_000));
    });
    await flush();
    const hubADay = pending.find((p) => p.path === "/usage/day")!;
    expect(hubADay).toBeDefined();

    // Switch credential owner while Hub A /usage/day is still pending and Hub A /usage/days was displayed.
    await act(async () => {
      setToken("tok-hub-b", "id-b");
    });
    await flush();

    // Hub A usage must clear immediately, Hub A /usage/day must be aborted, and Hub B /usage/days must start.
    expect(host.textContent).not.toContain(formatTokens(510_000));
    expect(hubADay.signal?.aborted).toBe(true);
    const hubBDays = pending.find((p) => p.owner !== hubADays.owner && p.path.startsWith("/usage/days"))!;
    expect(hubBDays).toBeDefined();

    // Resolve Hub B days and day.
    await act(async () => {
      hubBDays.gate.resolve(daysAnswer(yesterday, today, 220_000));
    });
    await flush();
    const hubBDay = pending.find((p) => p.owner === hubBDays.owner && p.path === "/usage/day")!;
    await act(async () => {
      hubBDay.gate.resolve(dayAnswer(yesterday, "HubB-Box", 220_000));
    });
    await flush();
    expect(host.textContent).toContain(formatTokens(220_000));
    expect(host.textContent).toContain("HubB-Box");

    // Late resolution of Hub A /usage/day MUST NOT overwrite Hub B.
    await act(async () => {
      hubADay.gate.resolve(dayAnswer(yesterday, "HubA-Secret-Box", 510_000));
    });
    await flush();
    expect(host.textContent).toContain("HubB-Box");
    expect(host.textContent).not.toContain("HubA-Secret-Box");
  });

  it("refetches Knowledge on manager and credentialOwner switches, aborts stale reads, and cancels pending kb_stats retry timers", async () => {
    vi.useFakeTimers();
    const nowIso = new Date().toISOString();
    const pendingStats: Array<{ owner: string; mgr: string; gate: Deferred; signal?: AbortSignal }> = [];
    const pendingLists: Array<{ owner: string; mgr: string; path: string; gate: Deferred; signal?: AbortSignal }> = [];

    hub.respond = (path, init) => {
      if (path === "/kb/stats") {
        const gate = deferred();
        pendingStats.push({ owner: credentialOwner(), mgr: shownManager(), gate, signal: init?.signal });
        return gate.promise;
      }
      if (path.startsWith("/kb/")) {
        const gate = deferred();
        pendingLists.push({ owner: credentialOwner(), mgr: shownManager(), path, gate, signal: init?.signal });
        return gate.promise;
      }
      return undefined;
    };

    await act(async () => root.render(<Knowledge />));
    await flush();
    expect(pendingStats).toHaveLength(1);
    const listBatch1 = [...pendingLists];
    expect(listBatch1.length).toBeGreaterThan(0);

    // Resolve initial list and a counts_ready=false stats response (which schedules a retry timer).
    await act(async () => {
      pendingStats[0].gate.resolve(kbStatsAnswer(12, false));
      listBatch1[0].gate.resolve({ items: [{ id: "e1", kind: "docs", name: "HubA-Mgr1-Doc", updated: nowIso }] });
      for (const p of listBatch1.slice(1)) p.gate.resolve({ items: [] });
    });
    await flush();
    expect(host.textContent).toContain("HubA-Mgr1-Doc");

    // Switch manager -> stale KB doc clears immediately, fresh requests fire, and Hub A retry timer must be cancelled.
    await act(async () => {
      chooseManager("m-2");
    });
    await flush();
    expect(host.textContent).not.toContain("HubA-Mgr1-Doc");
    expect(pendingStats).toHaveLength(2);
    expect(pendingStats[1].mgr).toBe("m-2");
    const listBatch2 = pendingLists.slice(listBatch1.length);
    expect(listBatch2.length).toBeGreaterThan(0);

    // Switch credential owner while m-2 requests are still pending -> aborts m-2 requests and fetches for Hub B!
    await act(async () => {
      setToken("tok-hub-b", "id-b");
    });
    await flush();
    expect(pendingStats[1].signal?.aborted).toBe(true);
    expect(listBatch2[0].signal?.aborted).toBe(true);
    expect(pendingStats).toHaveLength(3);
    const listBatch3 = pendingLists.slice(listBatch1.length + listBatch2.length);
    expect(listBatch3.length).toBeGreaterThan(0);

    // Advancing timers MUST NOT fire the cancelled Hub A pending-counts retry!
    const statsBeforeTimer = pendingStats.length;
    await act(async () => {
      vi.advanceTimersByTime(60_000);
    });
    expect(pendingStats).toHaveLength(statsBeforeTimer);

    // Resolve Hub B, then settle abandoned m-2 requests late -> Hub B content stays intact.
    await act(async () => {
      pendingStats[2].gate.resolve(kbStatsAnswer(7, true));
      listBatch3[0].gate.resolve({ items: [{ id: "b1", kind: "docs", name: "HubB-Doc", updated: nowIso }] });
      for (const p of listBatch3.slice(1)) p.gate.resolve({ items: [] });
    });
    await flush();
    expect(host.textContent).toContain("HubB-Doc");

    await act(async () => {
      pendingStats[1].gate.resolve(kbStatsAnswer(999, true));
      listBatch2[0].gate.resolve({ items: [{ id: "stale", kind: "docs", name: "Stale-M2-Doc", updated: nowIso }] });
      for (const p of listBatch2.slice(1)) p.gate.resolve({ items: [] });
    });
    await flush();
    expect(host.textContent).toContain("HubB-Doc");
    expect(host.textContent).not.toContain("Stale-M2-Doc");
  });

  it("refetches PersonaRunning extensions/hubUpdate on owner and manager switches and closes HubErrorSummary on hub switch", async () => {
    const extFlights: Array<{ owner: string; mgr: string; gate: Deferred }> = [];
    const updFlights: Array<{ owner: string; gate: Deferred; signal?: AbortSignal }> = [];

    hub.respond = (path, init) => {
      if (path === "/extensions" || path === "/plugins") {
        const gate = deferred();
        extFlights.push({ owner: credentialOwner(), mgr: shownManager(), gate });
        return gate.promise;
      }
      if (path === "/hub/update") {
        const gate = deferred();
        updFlights.push({ owner: credentialOwner(), gate, signal: init?.signal });
        return gate.promise;
      }
      return undefined;
    };

    await act(async () => root.render(<PersonaRunning routines={[]} now={new Date()} />));
    await flush();
    expect(extFlights).toHaveLength(1);
    expect(updFlights).toHaveLength(1);

    await act(async () => {
      extFlights[0].gate.resolve({
        extensions: [{ id: "ext-a", name: "HubA-Broken-Ext", kind: "plugin", status: "error", enabled: true }],
      });
      updFlights[0].gate.resolve({
        process: { started_at: "2026-12-01T09:00:00Z", errors: 4, errors_hours: 24 },
      });
    });
    await flush();

    expect(host.textContent).toContain("HubA-Broken-Ext");
    // Open HubErrorSummary dialog on Hub A.
    const errBtn = host.querySelector<HTMLButtonElement>("button[aria-haspopup='dialog']")!;
    expect(errBtn).not.toBeNull();
    await act(async () => {
      errBtn.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="hub-error-summary-dialog"]')).not.toBeNull();

    // Switch manager on same hub -> re-fetches extensions, clears stale manager extension immediately.
    await act(async () => {
      chooseManager("m-2");
    });
    await flush();
    expect(host.textContent).not.toContain("HubA-Broken-Ext");
    expect(extFlights).toHaveLength(2);
    expect(extFlights[1].mgr).toBe("m-2");

    // Switch credential owner while m-2 extension fetch is pending -> closes HubErrorSummary, clears update, re-fetches both!
    await act(async () => {
      setToken("tok-hub-b", "id-b");
    });
    await flush();
    expect(host.querySelector('[data-testid="hub-error-summary-dialog"]')).toBeNull();
    expect(host.querySelector("button[aria-haspopup='dialog']")).toBeNull();
    expect(extFlights).toHaveLength(3);
    expect(updFlights).toHaveLength(2);

    // Resolve Hub B cleanly, then settle stale Hub A / m-2 extension flight late -> Hub B stays untouched.
    await act(async () => {
      extFlights[2].gate.resolve({
        extensions: [{ id: "ext-b", name: "HubB-Broken-Ext", kind: "plugin", status: "error", enabled: true }],
      });
      updFlights[1].gate.resolve({
        process: { started_at: "2026-12-01T10:00:00Z", errors: 0, errors_hours: 24 },
      });
    });
    await flush();
    expect(host.textContent).toContain("HubB-Broken-Ext");

    await act(async () => {
      extFlights[1].gate.resolve({
        extensions: [{ id: "ext-stale", name: "Stale-M2-Ext", kind: "plugin", status: "error", enabled: true }],
      });
    });
    await flush();
    expect(host.textContent).toContain("HubB-Broken-Ext");
    expect(host.textContent).not.toContain("Stale-M2-Ext");
    expect(host.querySelector('[data-testid="hub-error-summary-dialog"]')).toBeNull();
  });

  it("isolates all MorningSystem sections across seeded random owner and manager interleavings", async () => {
    const SEEDS = 16;
    const STEPS = 65;

    let currentUsageSettled = 0;
    let staleUsageSettled = 0;
    let currentKbSettled = 0;
    let staleKbSettled = 0;
    let currentRunningSettled = 0;
    let staleRunningSettled = 0;
    let ownerSwitches = 0;
    let managerSwitches = 0;

    const yesterday = localDayKey(new Date(Date.now() - DAY_MS));
    const today = localDayKey(new Date());
    const nowIso = new Date().toISOString();

    for (let seed = 1; seed <= SEEDS; seed++) {
      const prng = createPrng(seed * 8297);
      resetManagerChoice();
      let hubTag: "H1" | "H2" = "H1";
      let mgrTag: "assistant" | "m-1" | "m-2" = "assistant";
      setToken(`tok-${seed}-H1`, `id-${seed}-0`);

      interface Flight {
        id: number;
        kind: "usage-days" | "usage-day" | "kb-stats" | "kb-list" | "ext" | "upd";
        owner: string;
        hubTag: string;
        mgrTag: string;
        epoch: number;
        aborted: boolean;
        gate: Deferred;
        settled: boolean;
      }

      let modelEpoch = 0;
      let nextId = 0;
      const flights: Flight[] = [];

      hub.respond = (path, init) => {
        const base = path.split("?")[0];
        let kind: Flight["kind"] | null = null;
        if (base === "/usage/days") kind = "usage-days";
        else if (base === "/usage/day") kind = "usage-day";
        else if (base === "/kb/stats") kind = "kb-stats";
        else if (base.startsWith("/kb/")) kind = "kb-list";
        else if (base === "/extensions" || base === "/plugins") kind = "ext";
        else if (base === "/hub/update") kind = "upd";
        if (!kind) return undefined;

        const gate = deferred();
        const f: Flight = {
          id: ++nextId,
          kind,
          owner: credentialOwner(),
          hubTag,
          mgrTag,
          epoch: modelEpoch,
          aborted: false,
          gate,
          settled: false,
        };
        // Reject odd-ID flights on abort; leave even-ID flights pending to verify post-await fencing.
        init?.signal?.addEventListener("abort", () => {
          f.aborted = true;
          if (f.id % 2 === 1 && !f.settled) {
            f.settled = true;
            f.gate.reject(Object.assign(new Error("aborted"), { name: "AbortError" }));
          }
        });
        flights.push(f);
        return gate.promise;
      };

      await act(async () => {
        root.render(
          <>
            <Tokens />
            <Knowledge />
            <PersonaRunning routines={[]} now={new Date()} />
          </>,
        );
      });
      await flush(3);

      for (let step = 0; step < STEPS; step++) {
        const curOwner = credentialOwner();
        const isCurrent = (f: Flight) => {
          if (f.aborted || f.owner !== curOwner) return false;
          if (f.kind === "upd") return true;
          return f.mgrTag === mgrTag && f.epoch === modelEpoch;
        };

        const pending = flights.filter((f) => !f.settled);
        const roll = prng.next();

        if (pending.length > 0 && roll < 0.68) {
          const stale = pending.filter((f) => !isCurrent(f));
          const live = pending.filter((f) => isCurrent(f));
          const f = stale.length > 0 && (live.length === 0 || prng.next() < 0.45) ? prng.pick(stale) : prng.pick(live);
          const wasCurrent = isCurrent(f);
          f.settled = true;

          // For kb-list, settle the entire batch from the same epoch together so Promise.all resolves.
          if (f.kind === "kb-list") {
            const peers = flights.filter(
              (p) => !p.settled && p.kind === "kb-list" && p.owner === f.owner && p.mgrTag === f.mgrTag && p.epoch === f.epoch,
            );
            const tag = `KB_${f.owner}_${f.mgrTag}#`;
            await act(async () => {
              f.gate.resolve({ items: [{ id: `doc-${f.id}`, kind: "docs", name: tag, updated: nowIso }] });
              for (const peer of peers) {
                peer.settled = true;
                peer.gate.resolve({ items: [] });
              }
            });
          } else {
            await act(async () => {
              if (f.kind === "usage-days") {
                f.gate.resolve(daysAnswer(yesterday, today, 100_000 + f.id * 1_000));
              } else if (f.kind === "usage-day") {
                f.gate.resolve(dayAnswer(yesterday, `BOX_${f.owner}_${f.mgrTag}#`, 100_000 + f.id * 1_000));
              } else if (f.kind === "kb-stats") {
                f.gate.resolve(kbStatsAnswer(10 + f.id, true));
              } else if (f.kind === "ext") {
                f.gate.resolve({
                  extensions: [{ id: `e-${f.id}`, name: `EXT_${f.owner}_${f.mgrTag}#`, kind: "plugin", status: "error", enabled: true }],
                });
              } else if (f.kind === "upd") {
                f.gate.resolve({
                  process: { started_at: "2026-12-01T09:00:00Z", errors: f.hubTag === "H1" ? 2 : 0, errors_hours: 24 },
                });
              }
            });
          }
          await flush(3);

          if (f.kind === "usage-days" || f.kind === "usage-day") {
            if (wasCurrent) currentUsageSettled += 1;
            else staleUsageSettled += 1;
          } else if (f.kind === "kb-stats" || f.kind === "kb-list") {
            if (wasCurrent) currentKbSettled += 1;
            else staleKbSettled += 1;
          } else {
            if (wasCurrent) currentRunningSettled += 1;
            else staleRunningSettled += 1;
          }
        } else if (roll < 0.78) {
          const errBtn = host.querySelector<HTMLButtonElement>("button[aria-haspopup='dialog']");
          if (errBtn && errBtn.getAttribute("aria-expanded") === "false") {
            await act(async () => errBtn.click());
            await flush(2);
          } else {
            // Switch owner if error button not present.
            hubTag = hubTag === "H1" ? "H2" : "H1";
            ownerSwitches += 1;
            modelEpoch += 1;
            await act(async () => {
              setToken(`tok-${seed}-${hubTag}-${step}`, `id-${seed}-${step}`);
            });
            await flush(2);
            expect(host.querySelector('[data-testid="hub-error-summary-dialog"]')).toBeNull();
          }
        } else if (roll < 0.89) {
          hubTag = hubTag === "H1" ? "H2" : "H1";
          ownerSwitches += 1;
          modelEpoch += 1;
          await act(async () => {
            setToken(`tok-${seed}-${hubTag}-${step}`, `id-${seed}-${step}`);
          });
          await flush(2);
          // Hub switch must immediately close any open HubErrorSummary dialog.
          expect(host.querySelector('[data-testid="hub-error-summary-dialog"]')).toBeNull();
        } else {
          const choices: Array<"assistant" | "m-1" | "m-2"> = ["assistant", "m-1", "m-2"].filter((m) => m !== mgrTag) as Array<"assistant" | "m-1" | "m-2">;
          mgrTag = prng.pick(choices);
          managerSwitches += 1;
          modelEpoch += 1;
          await act(async () => {
            if (mgrTag === "assistant") resetManagerChoice();
            else chooseManager(mgrTag);
          });
          await flush(2);
        }

        // Invariant: any rendered scoped marker (BOX_, KB_, EXT_) MUST match the CURRENT (owner, mgrTag)!
        const text = host.textContent ?? "";
        const activeOwner = credentialOwner();
        for (const match of text.matchAll(/(?:BOX|KB|EXT)_(credential-\d+)_(assistant|m-\d+)#/g)) {
          expect(match[1]).toBe(activeOwner);
          expect(match[2]).toBe(mgrTag);
        }
      }

      act(() => root.unmount());
      for (const f of flights) {
        if (!f.settled) {
          f.settled = true;
          f.gate.reject(new Error("unmounted"));
        }
      }
      await flush(2);
      root = createRoot(host);
    }

    expect(currentUsageSettled).toBeGreaterThanOrEqual(20);
    expect(staleUsageSettled).toBeGreaterThanOrEqual(15);
    expect(currentKbSettled).toBeGreaterThanOrEqual(20);
    expect(staleKbSettled).toBeGreaterThanOrEqual(15);
    expect(currentRunningSettled).toBeGreaterThanOrEqual(20);
    expect(staleRunningSettled).toBeGreaterThanOrEqual(15);
    expect(ownerSwitches).toBeGreaterThanOrEqual(15);
    expect(managerSwitches).toBeGreaterThanOrEqual(15);
  });
});
