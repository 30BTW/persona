// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const screen = vi.hoisted(() => ({ narrow: false }));
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    get matches() { return query === "(max-width: 1023px)" && screen.narrow; },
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
import { useStabilizedActivityOrder } from "../lib/agent-sort";
import { resetDirectionNames } from "../lib/direction-names";
import { resetDirectionTree, type DirectionTree } from "../lib/direction-tree";
import { resetDirectionsMaxVisible, setDirectionsMaxVisible } from "../lib/sidebar-directions";
import { resetSidebarRowDisplay } from "../lib/sidebar-display";
import {
  DIRECTIONS_ORDER_KEY,
  getDirectionsOrder,
  getSidebarTimeSort,
  refreshSidebarTimeOrder,
  resetDirectionsOrder,
  resetSidebarTimeSort,
  setDirectionsOrder,
  setSidebarTimeSort,
  TIME_SORT_KEY,
} from "../lib/sidebar-time-sort";
import { refresh, reset } from "../lib/store";
import type { Session } from "../lib/types";
import { Toasts } from "../ui/atoms";
import { Sidebar } from "./Sidebar";
import { SidebarRowDisplayMenu } from "./SidebarDisplayMenus";
import { DirectionsOrderRow, SidebarTimeSortRows } from "./settings/LookSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const conversation = (session_id: string, title: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "hub",
  session_id,
  title,
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "user",
  updated_at: "2026-12-10T09:00:00Z",
  ...extra,
});

const agentSession = (session_id: string, updated_at: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "mac",
  session_id,
  title: session_id,
  cwd: "/work/repo",
  status: "idle",
  state: "idle",
  updated_at,
  ...extra,
});

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  localStorage.clear();
  screen.narrow = false;
  resetDirectionsMaxVisible();
  resetDirectionsOrder();
  resetSidebarTimeSort();
  resetSidebarRowDisplay();
  history.replaceState(null, "", "/overview");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetDirectionNames();
  resetDirectionTree();
  resetDirectionsMaxVisible();
  resetDirectionsOrder();
  resetSidebarTimeSort();
  resetSidebarRowDisplay();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("Settings › Appearance controls for Directions order and Steady time sorting", () => {
  it("renders manual default and hides bucket/refresh sub-controls until Steady time sorting is turned on", () => {
    act(() => {
      root.render(
        <>
          <DirectionsOrderRow />
          <SidebarTimeSortRows />
        </>,
      );
    });

    const manualRadio = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-row="directions-order"] [role="radio"]')]
      .find((b) => b.textContent === t("ui-look.directions_order_manual"))!;
    const recentRadio = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-row="directions-order"] [role="radio"]')]
      .find((b) => b.textContent === t("ui-look.directions_order_recent"))!;
    expect(manualRadio.getAttribute("aria-checked")).toBe("true");
    expect(recentRadio.getAttribute("aria-checked")).toBe("false");
    expect(localStorage.getItem(DIRECTIONS_ORDER_KEY)).toBeNull();

    // Switch Directions order to Recent activity and back to Manual.
    act(() => { recentRadio.click(); });
    expect(getDirectionsOrder()).toBe("recent");
    expect(localStorage.getItem(DIRECTIONS_ORDER_KEY)).toBe("recent");
    act(() => { manualRadio.click(); });
    expect(getDirectionsOrder()).toBe("manual");
    expect(localStorage.getItem(DIRECTIONS_ORDER_KEY)).toBeNull();

    // Steady time sorting switch defaults to OFF and keeps sub-rows hidden.
    const sw = host.querySelector<HTMLButtonElement>('[data-settings-row="sidebar-time-sort"] [role="switch"]')!;
    expect(sw.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector('[data-settings-row="sidebar-time-sort-bucket"]')).toBeNull();
    expect(host.querySelector('[data-settings-row="sidebar-time-sort-refresh"]')).toBeNull();

    // Turning ON reveals bucket (Hour default) and refresh (1m default) sub-rows.
    act(() => { sw.click(); });
    expect(getSidebarTimeSort()).toEqual({ enabled: true, bucket: "hour", refresh: "1m" });
    expect(localStorage.getItem(TIME_SORT_KEY)).toBe('{"enabled":true}');

    const dayRadio = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-row="sidebar-time-sort-bucket"] [role="radio"]')]
      .find((b) => b.textContent === t("ui-look.time_bucket_day"))!;
    const manualRefreshRadio = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-row="sidebar-time-sort-refresh"] [role="radio"]')]
      .find((b) => b.textContent === t("ui-look.time_refresh_manual"))!;
    act(() => { dayRadio.click(); });
    act(() => { manualRefreshRadio.click(); });
    expect(getSidebarTimeSort()).toEqual({ enabled: true, bucket: "day", refresh: "manual" });

    // Turning OFF hides sub-rows cleanly.
    act(() => { sw.click(); });
    expect(getSidebarTimeSort().enabled).toBe(false);
    expect(host.querySelector('[data-settings-row="sidebar-time-sort-bucket"]')).toBeNull();
    expect(host.querySelector('[data-settings-row="sidebar-time-sort-refresh"]')).toBeNull();
  });

  it("integrates Directions order, Steady time sorting, Refresh order now, and Reset+Undo into SidebarRowDisplayMenu", async () => {
    const anchor = document.createElement("button");
    document.body.append(anchor);
    const renderMenu = () => act(() => {
      root.render(
        <>
          <SidebarRowDisplayMenu anchor={anchor} onClose={() => {}} />
          <Toasts />
        </>,
      );
    });
    renderMenu();

    // At defaults: no "Refresh order now" item and Reset is disabled.
    const findItem = (text: string) =>
      [...document.body.querySelectorAll<HTMLButtonElement>('[role^="menuitem"]')].find((b) => b.textContent?.includes(text));
    expect(findItem(t("sidebar-display.refresh_order_now"))).toBeUndefined();
    expect(findItem(t("sidebar-display.reset"))?.disabled).toBe(true);

    // Enable steady time sorting & recent directions order, then reopen menu.
    act(() => {
      setDirectionsOrder("recent");
      setSidebarTimeSort({ enabled: true, bucket: "minute", refresh: "manual" });
    });
    renderMenu();

    const refreshBtn = findItem(t("sidebar-display.refresh_order_now"))!;
    expect(refreshBtn).toBeDefined();
    expect(findItem(t("sidebar-display.reset"))?.disabled).toBe(false);

    // Reset restores defaults and offers Undo.
    await act(async () => { findItem(t("sidebar-display.reset"))!.click(); });
    expect(getDirectionsOrder()).toBe("manual");
    expect(getSidebarTimeSort()).toEqual({ enabled: false, bucket: "hour", refresh: "1m" });
    expect(localStorage.getItem(DIRECTIONS_ORDER_KEY)).toBeNull();
    expect(localStorage.getItem(TIME_SORT_KEY)).toBeNull();

    const undoBtn = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("sidebar-display.undo"))!;
    expect(undoBtn).toBeDefined();
    act(() => { undoBtn.click(); });
    expect(getDirectionsOrder()).toBe("recent");
    expect(getSidebarTimeSort()).toEqual({ enabled: true, bucket: "minute", refresh: "manual" });

    anchor.remove();
  });
});

describe("Sidebar integration: Directions recent order + folding + stabilized Recent chats + Agents", () => {
  it("keeps Directions manual with drag handles by default, sorts by subtree activity in recent mode, disables drag, and respects maxVisible folding", async () => {
    const tree: DirectionTree = {
      directions: [
        { id: "dir-1", name: "Alpha", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
        { id: "dir-2", name: "Beta", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
        {
          id: "dir-3",
          name: "Gamma",
          counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
          running: true,
          tasks: [{ id: "t-3", title: "Work", state: "working", agents: [{ machine_id: "mac", session_id: "ag-gamma", title: "Worker", state: "working" }] }],
        },
        { id: "dir-4", name: "Delta", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
      ],
    };

    const convs = [
      conversation("main", "Persona"),
      conversation("dir-1", "Alpha", { updated_at: "2026-12-10T08:00:00Z" }),
      conversation("dir-2", "Beta", { updated_at: "2026-12-10T10:00:00Z" }),
      conversation("dir-3", "Gamma", { updated_at: "2026-12-10T07:00:00Z" }),
      conversation("dir-4", "Delta", { updated_at: "2026-12-10T11:00:00Z" }),
      conversation("chat-a", "Chat A", { updated_at: "2026-12-10T10:10:00Z" }),
      conversation("chat-b", "Chat B", { updated_at: "2026-12-10T10:20:00Z" }),
    ];
    // Gamma's active task agent is the most recently active (12:00Z) even though dir-3's own conversation is 07:00Z.
    const sessions = [
      ...convs,
      agentSession("ag-gamma", "2026-12-10T12:00:00Z", { state: "working", status: "working" }),
    ];

    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const path = new URL(url, "http://x").pathname;
      const body = path === "/api/v1/assistant"
        ? { machine_id: "hub", main: "main", leaders: ["dir-1", "dir-2", "dir-3", "dir-4"], conversations: convs }
        : path === "/api/v1/assistant/directions/tree" ? tree
        : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }, { id: "mac", name: "Mac", online: true }] }
        : path === "/api/v1/sessions" ? { sessions }
        : {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }));

    await act(async () => { await refresh(); });
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();

    const dirIds = () => [...host.querySelectorAll<HTMLElement>("[data-directions-section] [data-direction]")].map((el) => el.dataset.direction);
    // Default (manual): exact assistant.leaders order + drag handles active.
    expect(dirIds()).toEqual(["dir-1", "dir-2", "dir-3", "dir-4"]);
    expect(host.querySelectorAll("[data-direction-drag-handle]").length).toBe(4);

    // Switch to recent order + maxVisible = 2:
    // Order becomes Gamma (12:00 subtree), Delta (11:00), Beta (10:00), Alpha (08:00).
    // With maxVisible = 2, only Gamma and Delta are visible; drag-to-reorder is cleanly disabled.
    act(() => {
      setDirectionsOrder("recent");
      setDirectionsMaxVisible(2);
    });
    await flush();
    expect(dirIds()).toEqual(["dir-3", "dir-4"]);
    expect(host.querySelectorAll("[data-direction-drag-handle]").length).toBe(0);
    expect(host.querySelector("[data-directions-overflow-toggle]")).not.toBeNull();

    // Navigating to folded dir-1 keeps it reachable even while recent-sorted + folded.
    act(() => {
      root.render(<Sidebar route={{ name: "persona", sid: "dir-1" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();
    expect(dirIds()).toEqual(["dir-3", "dir-4", "dir-1"]);
  });

  it("stabilizes Recent chats intra-bucket order and waits for refresh cadence while updating live row status", async () => {
    let convs = [
      conversation("main", "Persona"),
      conversation("chat-a", "Chat A", { updated_at: "2026-12-10T10:10:00Z", state: "idle", status: "idle" }),
      conversation("chat-b", "Chat B", { updated_at: "2026-12-10T10:20:00Z", state: "idle", status: "idle" }),
    ];

    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const path = new URL(url, "http://x").pathname;
      const body = path === "/api/v1/assistant"
        ? { machine_id: "hub", main: "main", leaders: [], conversations: convs }
        : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }] }
        : path === "/api/v1/sessions" ? { sessions: convs }
        : {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }));

    act(() => {
      setSidebarTimeSort({ enabled: true, bucket: "hour", refresh: "manual" });
    });
    await act(async () => { await refresh(); });
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();

    const recentIds = () =>
      [...host.querySelectorAll<HTMLAnchorElement>('[data-ui-placement="core/navigation.conversation-recent-section"] a[href^="/persona/"]')]
        .map((a) => a.getAttribute("href")?.replace("/persona/", ""));

    expect(recentIds()).toEqual(["chat-b", "chat-a"]);

    // Update chat-a within the SAME hour (10:45) and mark it working:
    // Status updates LIVE; even after manual refresh, intra-bucket stability keeps [chat-b, chat-a]!
    convs = [
      conversation("main", "Persona"),
      conversation("chat-a", "Chat A", { updated_at: "2026-12-10T10:45:00Z", state: "working", status: "working" }),
      conversation("chat-b", "Chat B", { updated_at: "2026-12-10T10:20:00Z", state: "idle", status: "idle" }),
    ];
    await act(async () => { await refresh(); });
    await flush();
    expect(recentIds()).toEqual(["chat-b", "chat-a"]);
    // Live working indicator updates immediately on chat-a's row.
    const chatARow = host.querySelector<HTMLElement>('a[href="/persona/chat-a"]')!;
    expect(chatARow.querySelector('[data-state="working"]')).not.toBeNull();

    act(() => { refreshSidebarTimeOrder(); });
    await flush();
    expect(recentIds()).toEqual(["chat-b", "chat-a"]);

    // Now chat-a crosses into a newer hour (11:05Z): stays [chat-b, chat-a] in manual mode until explicit refresh!
    convs = [
      conversation("main", "Persona"),
      conversation("chat-a", "Chat A", { updated_at: "2026-12-10T11:05:00Z", state: "working", status: "working" }),
      conversation("chat-b", "Chat B", { updated_at: "2026-12-10T10:20:00Z", state: "idle", status: "idle" }),
    ];
    await act(async () => { await refresh(); });
    await flush();
    expect(recentIds()).toEqual(["chat-b", "chat-a"]);

    act(() => { refreshSidebarTimeOrder(); });
    await flush();
    expect(recentIds()).toEqual(["chat-a", "chat-b"]);
  });

  it("stabilizes Agents recent-activity sorting with time buckets, intra-bucket stability, and manual refresh", () => {
    const out: { current: string[] } = { current: [] };
    function AgentOrderProbe({ sessions, frozen, active }: { sessions: Session[]; frozen: boolean; active: boolean }) {
      const order = useStabilizedActivityOrder(sessions, frozen, active);
      out.current = [...sessions].sort(order.byUpdated).map((s) => s.session_id);
      return null;
    }

    const s1 = [
      agentSession("ag-a", "2026-12-10T10:05:00Z"),
      agentSession("ag-b", "2026-12-10T10:20:00Z"),
    ];
    // Off by default: exact timestamp order.
    act(() => { root.render(createElement(AgentOrderProbe, { sessions: s1, frozen: false, active: true })); });
    expect(out.current).toEqual(["ag-b", "ag-a"]);

    const s2 = [
      agentSession("ag-a", "2026-12-10T10:45:00Z"),
      agentSession("ag-b", "2026-12-10T10:20:00Z"),
    ];
    // With stabilized sorting OFF, ag-a immediately swaps above ag-b within the same hour.
    act(() => { root.render(createElement(AgentOrderProbe, { sessions: s2, frozen: false, active: true })); });
    expect(out.current).toEqual(["ag-a", "ag-b"]);

    // Turn ON stabilized hour-bucket + manual refresh starting from s1 (ag-a: 10:05, ag-b: 10:20).
    act(() => { root.render(createElement(AgentOrderProbe, { sessions: s1, frozen: false, active: true })); });
    act(() => { setSidebarTimeSort({ enabled: true, bucket: "hour", refresh: "manual" }); });
    expect(out.current).toEqual(["ag-b", "ag-a"]);

    // Concurrent same-hour update: ag-a updates to 10:45 -> stays [ag-b, ag-a] even after manual refresh.
    act(() => { root.render(createElement(AgentOrderProbe, { sessions: s2, frozen: false, active: true })); });
    act(() => { refreshSidebarTimeOrder(); });
    expect(out.current).toEqual(["ag-b", "ag-a"]);

    // Newer-hour update: ag-a crosses into 11:05 -> waits in manual mode until explicit refresh.
    const s3 = [
      agentSession("ag-a", "2026-12-10T11:05:00Z"),
      agentSession("ag-b", "2026-12-10T10:20:00Z"),
    ];
    act(() => { root.render(createElement(AgentOrderProbe, { sessions: s3, frozen: false, active: true })); });
    expect(out.current).toEqual(["ag-b", "ag-a"]);
    act(() => { refreshSidebarTimeOrder(); });
    expect(out.current).toEqual(["ag-a", "ag-b"]);
  });
});
