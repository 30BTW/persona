// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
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
import { t } from "../i18n";
import { setToken } from "../lib/api";
import { readAgentsSnapshot, resetAgentsSnapshot } from "../lib/agents-snapshot";
import { AGENT_SESSION_VISIBILITY_FEATURE, resetShowHiddenAgents } from "../lib/hidden-sessions";
import { writeSidebarDerivedNav } from "../lib/labs";
import { SESSIONS_LIST_FEATURE } from "../lib/session-list";
import { connect, refresh, reset } from "../lib/store";
import type { Machine, Session } from "../lib/types";
import { DEFAULT_SIDEBAR_AGENTS, NAV_SIDEBAR_AGENTS_HIDDEN, SIDEBAR_AGENTS_REGION } from "./sidebar-placements";
import { LocalAgentsTab } from "./agents/LocalAgentsTab";
import { Sidebar } from "./shell/navigation/Sidebar";

const placementsState = vi.hoisted(() => ({ showHidden: true }));
vi.mock("../lib/ui-placements-client", async (orig) => {
  const real = await orig<typeof import("../lib/ui-placements-client")>();
  const makePlacements = () => (placementsState.showHidden
    ? {
        layout: {
          version: 1,
          overrides: [
            {
              scope: "web:regular",
              region_id: SIDEBAR_AGENTS_REGION,
              entries: [{ id: NAV_SIDEBAR_AGENTS_HIDDEN, visibility: "pinned", binding: { hosts: ["web"] } }],
            },
            {
              scope: "web:compact",
              region_id: SIDEBAR_AGENTS_REGION,
              entries: [{ id: NAV_SIDEBAR_AGENTS_HIDDEN, visibility: "pinned", binding: { hosts: ["web"] } }],
            },
          ],
        },
        recommendation: { version: 1, buckets: [] },
        effective: [
          {
            scope: "web:regular",
            region_id: SIDEBAR_AGENTS_REGION,
            entries: [{ id: NAV_SIDEBAR_AGENTS_HIDDEN, visibility: "pinned", binding: { hosts: ["web"] } }],
          },
          {
            scope: "web:compact",
            region_id: SIDEBAR_AGENTS_REGION,
            entries: [{ id: NAV_SIDEBAR_AGENTS_HIDDEN, visibility: "pinned", binding: { hosts: ["web"] } }],
          },
        ],
      }
    : undefined);
  return {
    ...real,
    usePublicUIPlacements: () => makePlacements(),
    usePublicUIPlacementsReadOnly: () => makePlacements(),
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket;
  readyState = 1;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  constructor() { FakeSocket.last = this; }
  send() {}
  close() { this.readyState = 3; }
}

const machine: Machine = { id: "box", name: "Workbox", online: true };
const visibleAgent: Session = {
  machine_id: "box",
  session_id: "vis-1",
  title: "Visible Agent",
  cwd: "/work/app",
  status: "working",
  state: "working",
  updated_at: "2026-12-30T10:00:00Z",
};
const hiddenAgent: Session = {
  machine_id: "box",
  session_id: "hid-1",
  title: "Hidden Session",
  cwd: "/work/app",
  status: "working",
  state: "working",
  session_hidden: true,
  updated_at: "2026-12-30T09:59:00Z",
};

let host: HTMLDivElement;
let root: Root;
let requests: URL[];

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 10; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

function makeCounts(rows: Session[]) {
  const state: Record<string, number> = {};
  const machineCounts: Record<string, number> = {};
  const project: Record<string, number> = {};
  const group: Record<string, number> = {};
  for (const s of rows) {
    const st = s.state ?? "idle";
    state[st] = (state[st] ?? 0) + 1;
    machineCounts[s.machine_id] = (machineCounts[s.machine_id] ?? 0) + 1;
    if (s.cwd) project[s.cwd] = (project[s.cwd] ?? 0) + 1;
    if (s.space_id) group[s.space_id] = (group[s.space_id] ?? 0) + 1;
  }
  return { total: rows.length, machine: machineCounts, project, group, state, revision: "rev-1" };
}

beforeEach(() => {
  placementsState.showHidden = true;
  localStorage.clear();
  localStorage.setItem("sidebar.agents.always_show", "1");
  writeSidebarDerivedNav(false);
  reset();
  resetAgentsSnapshot();
  resetShowHiddenAgents();
  setToken("show-hidden-fixture");
  requests = [];
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.stubGlobal(
    "fetch",
    vi.fn((input: string) => {
      const url = new URL(input, "http://hub.example.com");
      requests.push(url);
      const includeHidden = url.searchParams.get("include_hidden") === "1";
      const rows = includeHidden ? [visibleAgent, hiddenAgent] : [visibleAgent];
      if (url.pathname.endsWith("/machines")) {
        return Promise.resolve(new Response(JSON.stringify({ machines: [machine] }), { headers: { "Content-Type": "application/json" } }));
      }
      if (url.pathname.endsWith("/pins")) {
        return Promise.resolve(new Response(JSON.stringify({ sessions: [], spaces: [] }), { headers: { "Content-Type": "application/json" } }));
      }
      if (url.pathname.endsWith("/todos")) {
        return Promise.resolve(new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } }));
      }
      if (url.pathname.endsWith("/sessions")) {
        if (url.searchParams.get("counts") === "1") {
          return Promise.resolve(new Response(JSON.stringify(makeCounts(rows)), { headers: { "Content-Type": "application/json" } }));
        }
        const body = url.searchParams.has("limit")
          ? {
              sessions: rows,
              remove: [],
              added: [],
              has_more: false,
              revision: "rev-1",
              total: rows.length,
              ...(url.searchParams.get("with_counts") === "1" ? { counts: makeCounts(rows) } : {}),
            }
          : { sessions: rows };
        return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
      }
      return Promise.resolve(new Response(JSON.stringify({}), { headers: { "Content-Type": "application/json" } }));
    }),
  );
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetAgentsSnapshot();
  resetShowHiddenAgents();
  setToken("");
  vi.unstubAllGlobals();
});

const sendHello = (features: string[]) => {
  act(() => {
    connect();
    FakeSocket.last.onopen?.();
    FakeSocket.last.onmessage?.({ data: JSON.stringify({ type: "hello", features }) });
  });
};

const openAgentsMenu = async () => {
  const btn = host.querySelector<HTMLButtonElement>('[data-testid="agents-list-menu"]')!;
  expect(btn).not.toBeNull();
  act(() => btn.click());
  await flush();
};

const menuItem = (label: string) =>
  [...document.body.querySelectorAll<HTMLButtonElement>('[role="menu"] [role^="menuitem"]')].find((el) =>
    el.textContent?.includes(label),
  );

describe("sidebar inline show-hidden-sessions toggle", () => {
  it("stays hidden by default when core/navigation.sidebar-agents-hidden is not opted in", async () => {
    placementsState.showHidden = false;
    localStorage.setItem("persona.agentGrouping", "machine");
    sendHello([SESSIONS_LIST_FEATURE, "sessions_lookup", "sessions_agents_only", "sessions_page_counts", AGENT_SESSION_VISIBILITY_FEATURE]);
    await act(async () => { await refresh(); });
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await vi.waitFor(async () => {
      await flush();
      expect(host.textContent).toContain("Visible Agent");
    });

    await openAgentsMenu();
    expect(menuItem(t("sidebar.show_hidden_sessions"))).toBeUndefined();
    expect(requests.some((u) => u.searchParams.get("include_hidden") === "1")).toBe(false);
  });

  it("reveals hidden sessions inline in paged Agents sidebar on opt-in, tags them, keeps snapshot zero-leak, and hides on dismiss", async () => {
    localStorage.setItem("persona.agentGrouping", "machine");
    sendHello([SESSIONS_LIST_FEATURE, "sessions_lookup", "sessions_agents_only", "sessions_page_counts", AGENT_SESSION_VISIBILITY_FEATURE]);
    await act(async () => { await refresh(); });
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await vi.waitFor(async () => {
      await flush();
      expect(host.textContent).toContain("Visible Agent");
    });

    // Default state: never requests include_hidden=1 and hides hiddenAgent.
    expect(host.querySelector("[data-paged-sessions]")).not.toBeNull();
    expect(requests.some((u) => u.searchParams.get("include_hidden") === "1")).toBe(false);
    expect(host.textContent).not.toContain("Hidden Session");
    expect(host.querySelector('[data-testid="show-hidden-sessions-notice"]')).toBeNull();

    // Toggle "Show hidden sessions" ON via the Agents ⋯ menu.
    await openAgentsMenu();
    const toggle = menuItem(t("sidebar.show_hidden_sessions"));
    expect(toggle).toBeDefined();
    act(() => toggle!.click());
    await vi.waitFor(async () => {
      await flush();
      expect(host.textContent).toContain("Hidden Session");
    });

    expect(requests.some((u) => u.searchParams.get("include_hidden") === "1")).toBe(true);
    expect(host.textContent).toContain("Visible Agent");
    const hiddenRow = [...host.querySelectorAll<HTMLAnchorElement>("a")].find((a) => a.textContent?.includes("Hidden Session"));
    expect(hiddenRow).toBeDefined();
    expect(hiddenRow!.querySelector("[data-hidden-session-tag]")).not.toBeNull();
    expect(host.querySelector('[data-testid="show-hidden-sessions-notice"]')).not.toBeNull();
    // Snapshot never leaks hidden rows into localStorage.
    window.dispatchEvent(new Event("pagehide"));
    const snap = readAgentsSnapshot();
    expect(snap?.sessions.some((s) => s.session_id === "hid-1")).not.toBe(true);

    // One-click "Hide" button in the notice immediately re-hides hidden sessions.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="hide-hidden-sessions-btn"]')!.click());
    await vi.waitFor(async () => {
      await flush();
      expect(host.textContent).not.toContain("Hidden Session");
    });
    expect(host.querySelector('[data-testid="show-hidden-sessions-notice"]')).toBeNull();
  });

  it("reveals hidden sessions inline in LegacyAgentsBlock (By status) via isolated full-list slot and hides cleanly", async () => {
    localStorage.setItem("persona.agentGrouping", "state");
    sendHello([SESSIONS_LIST_FEATURE, "sessions_lookup", "sessions_agents_only", AGENT_SESSION_VISIBILITY_FEATURE]);
    await act(async () => { await refresh(); });
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await vi.waitFor(async () => {
      await flush();
      expect(host.textContent).toContain("Visible Agent");
    });

    expect(host.querySelector("[data-paged-sessions]")).toBeNull();
    expect(requests.some((u) => u.searchParams.get("include_hidden") === "1")).toBe(false);
    expect(host.textContent).not.toContain("Hidden Session");

    await openAgentsMenu();
    const toggle = menuItem(t("sidebar.show_hidden_sessions"));
    expect(toggle).toBeDefined();
    act(() => toggle!.click());
    await vi.waitFor(async () => {
      await flush();
      expect(host.textContent).toContain("Hidden Session");
    });

    expect(requests.some((u) => u.searchParams.get("include_hidden") === "1")).toBe(true);
    expect(host.querySelector("[data-hidden-session-tag]")).not.toBeNull();
    expect(host.querySelector('[data-testid="show-hidden-sessions-notice"]')).not.toBeNull();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="hide-hidden-sessions-btn"]')!.click());
    await vi.waitFor(async () => {
      await flush();
      expect(host.textContent).not.toContain("Hidden Session");
    });
    expect(host.querySelector('[data-testid="show-hidden-sessions-notice"]')).toBeNull();
  });

  it("reveals hidden sessions inline in LocalAgentsTab (derived sidebar) and hides on dismiss", async () => {
    localStorage.setItem("persona.agentGrouping", "machine");
    sendHello([SESSIONS_LIST_FEATURE, "sessions_lookup", "sessions_agents_only", "sessions_page_counts", AGENT_SESSION_VISIBILITY_FEATURE]);
    await act(async () => { await refresh(); });
    act(() => root.render(
      <LocalAgentsTab
        reg={() => () => {}}
        hover={() => {}}
        activeKey=""
        go={() => () => {}}
        onNewAgent={() => {}}
        hubUnreachable={false}
        agentsPlacement={{ ...DEFAULT_SIDEBAR_AGENTS, showHiddenSessions: true }}
        localOnly={{ includeDispatched: true, onToggleIncludeDispatched: () => {}, dispatchedKeys: new Set() }}
      />,
    ));
    await vi.waitFor(async () => {
      await flush();
      expect(host.textContent).toContain("Visible Agent");
    });

    expect(requests.some((u) => u.searchParams.get("include_hidden") === "1")).toBe(false);
    expect(host.textContent).not.toContain("Hidden Session");

    await openAgentsMenu();
    const toggle = menuItem(t("sidebar.show_hidden_sessions"));
    expect(toggle).toBeDefined();
    act(() => toggle!.click());
    await vi.waitFor(async () => {
      await flush();
      expect(host.textContent).toContain("Hidden Session");
    });

    expect(host.querySelector("[data-hidden-session-tag]")).not.toBeNull();
    expect(host.querySelector('[data-testid="show-hidden-sessions-notice"]')).not.toBeNull();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="hide-hidden-sessions-btn"]')!.click());
    await vi.waitFor(async () => {
      await flush();
      expect(host.textContent).not.toContain("Hidden Session");
    });
  });
});
