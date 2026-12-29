// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { getState } from "../../lib/store";
import { createPrng } from "../../test/mbt-engine";
import { ProfileAccess, type ProfileLinkProps } from "./ProfileAccess";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Flight {
  id: number;
  url: string;
  owner: string;
  managerHeader: string;
  aborted: boolean;
  settled: boolean;
  resolve: (r: Response) => void;
  reject: (e: unknown) => void;
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLDivElement;
let root: Root;
let flights: Flight[];
let nextId = 0;

function installFetch(abortRejectsOdd = false) {
  flights = [];
  nextId = 0;
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const hdrs = new Headers(init?.headers);
    const managerHeader = hdrs.get("X-Persona-Manager") ?? "";
    return new Promise<Response>((resolve, reject) => {
      const entry: Flight = {
        id: ++nextId,
        url,
        owner: credentialOwner(),
        managerHeader,
        aborted: false,
        settled: false,
        resolve: (r) => { entry.settled = true; resolve(r); },
        reject: (e) => { entry.settled = true; reject(e); },
      };
      init?.signal?.addEventListener("abort", () => {
        entry.aborted = true;
        if (abortRejectsOdd && entry.id % 2 === 1 && !entry.settled) {
          entry.reject(new DOMException("aborted", "AbortError"));
        }
      }, { once: true });
      flights.push(entry);
    });
  }));
}

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

function StubLink({ to: _to, children, ...rest }: ProfileLinkProps) {
  return <a href="#stub" {...rest}>{children}</a>;
}

beforeAll(() => initI18n("en"));
afterAll(() => initI18n("zh-Hans"));

beforeEach(() => {
  setToken("pa-owner-a");
  setRosterDefault("mgr-a");
  chooseManager("mgr-a");
  Object.assign(getState(), {
    features: ["channels", "connectors", "lark", "mail"],
    readOnlySession: false,
    machines: [],
    sessions: {},
    interactions: [],
    assistant: { manager: "mgr-a", conversations: [] },
  });
  installFetch(false);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
  setToken("");
  vi.unstubAllGlobals();
});

function rowBadge(labelText: string): string {
  const link = [...host.querySelectorAll("a")].find((a) => a.textContent?.includes(labelText));
  return link?.textContent ?? "";
}

describe("ProfileAccess scope and credential-owner fencing", () => {
  it("resets access badges immediately and aborts in-flight reads on credential owner switch", async () => {
    await act(async () => {
      root.render(<ProfileAccess online managerOnline Link={StubLink} />);
    });
    const tokensA = flights.find((f) => f.url.includes("/auth/tokens"))!;
    const callsA = flights.find((f) => f.url.includes("/assistant/urgent-call"))!;
    expect(tokensA).toBeTruthy();
    expect(callsA).toBeTruthy();

    await act(async () => {
      tokensA.resolve(json({ tokens: [{ id: "p1", kind: "phone", name: "iPhone" }], online: ["p1"] }));
      callsA.resolve(json({ settings: { enabled: true } }));
    });
    await flush();
    expect(rowBadge("Phones & tablets")).toContain("1 / 1 online");
    expect(rowBadge("Urgent calls")).toContain("On");

    // Switch credential owner (hub) while manager stays "mgr-a".
    // Badges from Hub A MUST clear immediately and new reads for Hub B must start.
    const countBefore = flights.length;
    await act(async () => { setToken("pa-owner-b"); });
    await flush();
    expect(rowBadge("Phones & tablets")).not.toContain("1 / 1 online");
    expect(rowBadge("Urgent calls")).not.toContain("On");
    expect(flights.length).toBeGreaterThan(countBefore);

    // Resolve Hub B's urgent-call as disabled and mobile as 0 paired.
    const tokensB = flights.slice(countBefore).find((f) => f.url.includes("/auth/tokens"))!;
    const callsB = flights.slice(countBefore).find((f) => f.url.includes("/assistant/urgent-call"))!;
    await act(async () => {
      tokensB.resolve(json({ tokens: [], online: [] }));
      callsB.resolve(json({ settings: { enabled: false } }));
    });
    await flush();
    expect(rowBadge("Urgent calls")).toContain("Off");
    expect(rowBadge("Phones & tablets")).toContain("None paired");
  });

  it("clears previous manager badges immediately and drops late responses from previous manager", async () => {
    await act(async () => {
      root.render(<ProfileAccess online managerOnline Link={StubLink} />);
    });
    const callsA = flights.find((f) => f.url.includes("/assistant/urgent-call"))!;
    await act(async () => {
      callsA.resolve(json({ settings: { enabled: true } }));
    });
    await flush();
    expect(rowBadge("Urgent calls")).toContain("On");

    // Start a fresh refresh by switching to mgr-b; mgr-a's badge must vanish immediately.
    const pendingBefore = flights.filter((f) => !f.settled);
    await act(async () => { chooseManager("mgr-b"); });
    expect(rowBadge("Urgent calls")).not.toContain("On");
    for (const f of pendingBefore) {
      if (f.url.includes("/connectors") || f.url.includes("/lark/status") || f.url.includes("/auth/tokens")) {
        expect(f.aborted).toBe(true);
      }
    }

    // Late resolution on an earlier manager's un-aborted flight (e.g. /channels) must never bleed into mgr-b.
    const staleChannelsA = pendingBefore.find((f) => f.url.includes("/channels"));
    if (staleChannelsA) {
      await act(async () => {
        staleChannelsA.resolve(json({ channels: [{ id: "feishu", enabled: true, state: "connected", installed: true }] }));
      });
      await flush();
      expect(rowBadge("Lark")).not.toContain("Connected");
    }
  });

  it("seeded MBT: fences all access snapshots across manager switches, hub switches, online toggles, and unmount", async () => {
    installFetch(true);
    const managers = ["mgr-a", "mgr-b"] as const;

    const stats = {
      managerSwitches: 0,
      ownerSwitches: 0,
      onlineToggles: 0,
      unmounts: 0,
      currentResolved: 0,
      staleSettled: 0,
      abortedFlights: 0,
    };

    for (const seed of [17, 43, 79, 113]) {
      const rng = createPrng(seed);
      flights = [];
      nextId = 0;
      const ownerEnabled = new Map<string, boolean>();
      let ownerIdx = 0;
      let mounted = true;
      let online = true;
      let mgr: (typeof managers)[number] = "mgr-a";

      const switchOwner = async () => {
        ownerIdx++;
        const enabled = ownerIdx % 2 === 1;
        await act(async () => setToken(`mbt-pa-${seed}-${ownerIdx}`));
        ownerEnabled.set(credentialOwner(), enabled);
      };

      const renderAccess = async () => {
        await act(async () => {
          root.render(mounted ? <ProfileAccess online={online} managerOnline={online} Link={StubLink} /> : null);
        });
      };

      await switchOwner();
      await act(async () => chooseManager(mgr));
      await renderAccess();

      for (let step = 0; step < 65; step++) {
        const curOwner = credentialOwner();
        const expectedCallsOn = ownerEnabled.get(curOwner) === true && mgr === "mgr-a";
        const pending = flights.filter((f) => !f.settled);

        if (mounted && online) {
          const phoneRow = rowBadge("Urgent calls");
          // Invariant: Urgent calls row NEVER shows "On" when active (owner, manager) has urgent calls disabled,
          // and NEVER shows "Off" when active (owner, manager) has urgent calls enabled!
          if (phoneRow.includes("On") || phoneRow.includes("Off")) {
            if (expectedCallsOn) expect(phoneRow).not.toContain("Off");
            else expect(phoneRow).not.toContain("On");
          }
        }

        const roll = rng.int(100);
        if (roll < 16) {
          mgr = mgr === "mgr-a" ? "mgr-b" : "mgr-a";
          stats.managerSwitches++;
          await act(async () => chooseManager(mgr));
        } else if (roll < 30) {
          await switchOwner();
          stats.ownerSwitches++;
        } else if (roll < 40) {
          online = !online;
          stats.onlineToggles++;
          await renderAccess();
        } else if (roll < 48) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await renderAccess();
        } else if (pending.length > 0) {
          const liveCalls = pending.filter((f) => !f.aborted && f.owner === curOwner && f.url.includes("/assistant/urgent-call"));
          const flight = liveCalls.length > 0 && rng.bool(0.5) ? rng.pick(liveCalls) : rng.pick(pending);
          const fEnabled = ownerEnabled.get(flight.owner) === true && (flight.managerHeader === "mgr-a" || flight.managerHeader === "");
          const sameScope = mounted && online && !flight.aborted && flight.owner === curOwner &&
            (!flight.managerHeader || flight.managerHeader === mgr);

          await act(async () => {
            if (flight.url.includes("/assistant/urgent-call")) {
              flight.resolve(json({ settings: { enabled: fEnabled } }));
            } else if (flight.url.includes("/auth/tokens")) {
              flight.resolve(json({ tokens: [], online: [] }));
            } else if (flight.url.includes("/machines")) {
              flight.resolve(json({ machines: [] }));
            } else if (flight.url.includes("/connectors")) {
              flight.resolve(json({ connectors: [] }));
            } else if (flight.url.includes("/lark/status")) {
              flight.resolve(json({ configured: false, connected: false }));
            } else {
              flight.resolve(json({ channels: [], accounts: [] }));
            }
          });
          await flush();
          if (sameScope) stats.currentResolved++;
          else stats.staleSettled++;
        }
      }

      stats.abortedFlights += flights.filter((f) => f.aborted).length;
      for (const f of flights.filter((x) => !x.settled)) {
        await act(async () => f.resolve(json({})));
      }
      await flush();
    }

    expect(stats.managerSwitches).toBeGreaterThan(5);
    expect(stats.ownerSwitches).toBeGreaterThan(5);
    expect(stats.onlineToggles).toBeGreaterThan(3);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.currentResolved).toBeGreaterThan(5);
    expect(stats.staleSettled).toBeGreaterThan(3);
    expect(stats.abortedFlights).toBeGreaterThan(5);
  });
});
