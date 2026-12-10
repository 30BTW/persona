// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { UIPlace } from "../lib/extension-ui";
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
const slotState = vi.hoisted(() => ({ places: [] as UIPlace[] }));
vi.mock("../lib/extension-slots", async (original) => ({
  ...(await original<typeof import("../lib/extension-slots")>()),
  useExtensionSlot: (placement: string) => slotState.places.filter((p) => p.placement === placement),
}));
import { t } from "../i18n";
import { startupMatcher } from "../i18n/startup-keys";
import startupNamespaces from "../i18n/startup-namespaces.json";
import { resetDirectionNames } from "../lib/direction-names";
import { resetDirectionTree } from "../lib/direction-tree";
import { setSidebarCollapsed } from "../lib/layout";
import {
  HIDDEN_NAV_PAGES_KEY,
  resetHiddenNavPages,
  resetSidebarRowDisplay,
  ROW_DISPLAY_KEY,
} from "../lib/sidebar-display";
import { resetSidebarPrefs, setPageShown } from "../lib/sidebar-pages";
import { refresh, reset } from "../lib/store";
import { href } from "../lib/router";
import type { Machine, Session } from "../lib/types";
import { Toasts } from "../ui/atoms";
import { Sidebar, SidebarRail, useNavPages } from "./Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const machines: Machine[] = [
  { id: "hub", name: "Home Hub", online: true },
  { id: "remote-box", name: "Studio Box", online: true },
];

const mainChat: Session = {
  machine_id: "hub",
  execution_machine_id: "remote-box",
  session_id: "main-1",
  title: "Persona",
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  pending_interactions: 2,
  updated_at: "2026-12-09T10:00:00Z",
};

const pinnedDirection: Session = {
  machine_id: "hub",
  execution_machine_id: "remote-box",
  session_id: "lead-1",
  title: "Launch prep",
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "spawned",
  updated_at: "2026-12-09T11:00:00Z",
};

const recentChat: Session = {
  machine_id: "hub",
  execution_machine_id: "remote-box",
  session_id: "recent-1",
  title: "Weekly notes",
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "spawned",
  updated_at: "2026-12-09T12:00:00Z",
};

const extNavPages: UIPlace[] = [
  {
    extension: "demo-ext",
    extension_name: "Demo Extension",
    id: "dashboard",
    title: "Demo Board",
    icon: "star",
    placement: "nav_page",
  },
];

const answers: Record<string, unknown> = {
  "/api/v1/assistant": {
    machine_id: "hub",
    online: true,
    main: "main-1",
    leaders: ["lead-1"],
    conversations: [mainChat, pinnedDirection, recentChat],
  },
  "/api/v1/assistant/directions/tree": {
    directions: [
      {
        id: "lead-1",
        name: "Launch prep",
        running: false,
        counts: { doing: 1, needs_you: 1, user_check: 1 },
        tasks: [],
      },
    ],
  },
  "/api/v1/machines": { machines },
  "/api/v1/sessions": { sessions: [mainChat, pinnedDirection, recentChat] },
  "/api/v1/extensions/ui": { places: extNavPages },
  "/api/v1/todos": { todos: [] },
};

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const openMenuVia = async (btn: HTMLButtonElement) => {
  act(() => btn.click());
  await act(() => vi.dynamicImportSettled());
  await flush();
};

const menuCheckbox = (text: string) =>
  [...document.body.querySelectorAll<HTMLButtonElement>('[role="menu"] [role="menuitemcheckbox"]')].find((el) =>
    el.textContent?.includes(text),
  );

const menuAction = (text: string) =>
  [...document.body.querySelectorAll<HTMLButtonElement>('[role="menu"] [role="menuitem"]')].find((el) =>
    el.textContent?.includes(text),
  );

const closeMenu = async () => {
  act(() => void window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  await flush();
};

beforeEach(() => {
  localStorage.clear();
  setSidebarCollapsed(false);
  reset();
  resetSidebarPrefs();
  resetSidebarRowDisplay();
  resetHiddenNavPages();
  resetDirectionTree();
  resetDirectionNames();
  slotState.places = [...extNavPages];
  vi.stubGlobal(
    "fetch",
    vi.fn((input: string) => {
      const url = new URL(input, "http://hub.example.com");
      const body = answers[url.pathname] ?? {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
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
  resetSidebarPrefs();
  resetSidebarRowDisplay();
  resetHiddenNavPages();
  resetDirectionTree();
  resetDirectionNames();
  slotState.places = [];
  vi.unstubAllGlobals();
});

async function mountSidebar(extra?: React.ReactNode) {
  await act(() => refresh());
  act(() => {
    root.render(
      <>
        <Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />
        {extra}
        <Toasts />
      </>,
    );
  });
  await flush();
}

describe("sidebar outer display-options controls (#27527)", () => {
  it("keeps sidebar-display menu copy out of startup catalogs", () => {
    const inStartup = startupMatcher(startupNamespaces);
    expect(inStartup("sidebar-display.row_header")).toBe(false);
    expect(inStartup("sidebar-display.nav_header")).toBe(false);
  });

  it("toggles row metadata independently, preserves row menus and critical waiting badges, persists across reloads, and resets with Undo", async () => {
    await mountSidebar();

    const mainRow = () => host.querySelector<HTMLAnchorElement>("[data-main-chat-row]")!;
    const leadRow = () => host.querySelector<HTMLAnchorElement>('a[href="/persona/lead-1"]')!;
    const recentRow = () => host.querySelector<HTMLAnchorElement>('a[href="/persona/recent-1"]')!;
    const trigger = () => host.querySelector<HTMLButtonElement>("[data-sidebar-row-display-btn]")!;

    // Default untouched state matches main: machine capsules, fork/origin icons, timestamps, and direction hints all visible
    expect(mainRow().querySelector("[data-execution-machine]")).not.toBeNull();
    expect(leadRow().querySelector("[data-execution-machine]")).not.toBeNull();
    expect(leadRow().querySelector('[data-origin-mark="spawned"]')).not.toBeNull();
    expect(leadRow().textContent).toContain(t("sidebar.leader_needs_you", { count: 1 }));
    expect(recentRow().querySelector("[data-execution-machine]")).not.toBeNull();
    expect(recentRow().querySelector('[data-origin-mark="spawned"]')).not.toBeNull();
    expect(recentRow().querySelector("time")).not.toBeNull();

    // Accessible outer trigger button
    expect(trigger().getAttribute("aria-haspopup")).toBe("menu");
    expect(trigger().getAttribute("aria-expanded")).toBe("false");
    expect(trigger().getAttribute("aria-label")).toBe(t("sidebar.row_display_options"));

    await openMenuVia(trigger());
    expect(trigger().getAttribute("aria-expanded")).toBe("true");

    // 1. Toggle Machine badge off independently
    const machineItem = menuCheckbox(t("sidebar-display.machine_badge"))!;
    expect(machineItem.getAttribute("aria-checked")).toBe("true");
    act(() => machineItem.click());
    await flush();
    expect(menuCheckbox(t("sidebar-display.machine_badge"))!.getAttribute("aria-checked")).toBe("false");
    expect(mainRow().querySelector("[data-execution-machine]")).toBeNull();
    expect(leadRow().querySelector("[data-execution-machine]")).toBeNull();
    expect(recentRow().querySelector("[data-execution-machine]")).toBeNull();
    // Other metadata stays visible
    expect(leadRow().querySelector('[data-origin-mark="spawned"]')).not.toBeNull();
    expect(recentRow().querySelector("time")).not.toBeNull();

    // 2. Toggle Fork / branch origin icon off independently
    act(() => menuCheckbox(t("sidebar-display.origin_mark"))!.click());
    await flush();
    expect(leadRow().querySelector('[data-origin-mark="spawned"]')).toBeNull();
    expect(recentRow().querySelector('[data-origin-mark="spawned"]')).toBeNull();
    expect(recentRow().querySelector("time")).not.toBeNull();

    // 3. Toggle Timestamp off independently
    act(() => menuCheckbox(t("sidebar-display.timestamp"))!.click());
    await flush();
    expect(recentRow().querySelector("time")).toBeNull();
    expect(leadRow().textContent).toContain(t("sidebar.leader_needs_you", { count: 1 }));

    // 4. Toggle Secondary status & counts off independently while keeping critical main waiting badge & row action menus
    act(() => menuCheckbox(t("sidebar-display.secondary_hints"))!.click());
    await flush();
    expect(leadRow().textContent).not.toContain(t("sidebar.leader_needs_you", { count: 1 }));
    expect(mainRow().getAttribute("data-main-waiting")).toBe("2");
    expect(leadRow().closest(".group\\/row")?.querySelector('button[aria-haspopup="menu"]')).not.toBeNull();

    await closeMenu();

    // Persists across reload (unmount + fresh render with same localStorage)
    expect(localStorage.getItem(ROW_DISPLAY_KEY)).toBeTruthy();
    act(() => root.unmount());
    root = createRoot(host);
    await mountSidebar();
    expect(host.querySelector("[data-execution-machine]")).toBeNull();
    expect(host.querySelector('[data-origin-mark="spawned"]')).toBeNull();
    expect(host.querySelector<HTMLAnchorElement>('a[href="/persona/recent-1"]')?.querySelector("time")).toBeNull();

    // One-click Reset to defaults + Undo restores customized state
    await openMenuVia(trigger());
    const resetBtn = menuAction(t("sidebar-display.reset"))!;
    expect(resetBtn.disabled).toBe(false);
    act(() => resetBtn.click());
    await flush();
    expect(localStorage.getItem(ROW_DISPLAY_KEY)).toBeNull();
    expect(leadRow().querySelector("[data-execution-machine]")).not.toBeNull();
    expect(leadRow().querySelector('[data-origin-mark="spawned"]')).not.toBeNull();
    expect(recentRow().querySelector("time")).not.toBeNull();

    const undoBtn = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("sidebar-display.undo"),
    )!;
    expect(undoBtn).toBeDefined();
    act(() => undoBtn.click());
    await flush();
    expect(host.querySelector("[data-execution-machine]")).toBeNull();
    expect(host.querySelector('[data-origin-mark="spawned"]')).toBeNull();
  });

  it("hides and restores built-in (External Reviews) and extension nav_page entries, protects Settings, keeps all/⌘K intact, and auto-hides empty More", async () => {
    let latestNav: ReturnType<typeof useNavPages> | null = null;
    function NavProbe() {
      latestNav = useNavPages();
      return null;
    }

    await mountSidebar(<NavProbe />);
    const navTrigger = () => host.querySelector<HTMLButtonElement>("[data-sidebar-nav-display-btn]")!;
    const moreFold = () => host.querySelector<HTMLElement>('[data-page-list] [data-page-group="more"]');
    const moreLinks = () =>
      [...host.querySelectorAll<HTMLAnchorElement>('[data-page-list] [data-page-group="more"] a')].map((a) =>
        a.getAttribute("href"),
      );

    const extHref = href({ name: "extension", extension: "demo-ext", ui: "dashboard" });
    // Open More to verify External Reviews and extension page are present by default
    act(() => moreFold()!.querySelector<HTMLButtonElement>(":scope > button[aria-expanded]")!.click());
    await flush();
    expect(moreLinks()).toContain("/review-center");
    expect(moreLinks()).toContain(extHref);

    // Open outer nav display-options popover
    expect(navTrigger().getAttribute("aria-haspopup")).toBe("menu");
    expect(navTrigger().getAttribute("aria-expanded")).toBe("false");
    await openMenuVia(navTrigger());
    expect(navTrigger().getAttribute("aria-expanded")).toBe("true");

    // Core protection: Settings is checked & disabled
    const settingsItem = menuCheckbox(t("sidebar.nav_settings"))!;
    expect(settingsItem.getAttribute("aria-checked")).toBe("true");
    expect(settingsItem.disabled).toBe(true);

    // Hide External Reviews and the installed extension nav_page
    act(() => menuCheckbox(t("review-sharing.nav_title"))!.click());
    act(() => menuCheckbox("Demo Board")!.click());
    await flush();

    expect(moreLinks()).not.toContain("/review-center");
    expect(moreLinks()).not.toContain(extHref);
    // Unfiltered `all` (used by ⌘K Quick Search and direct routes) still contains hidden entries
    expect(latestNav!.all.some((p) => p.k === "review-center")).toBe(true);
    expect(latestNav!.all.some((p) => p.k === "p:demo-ext/dashboard")).toBe(true);
    // Persisted to localStorage
    expect(localStorage.getItem(HIDDEN_NAV_PAGES_KEY)).toContain("review-center");
    expect(localStorage.getItem(HIDDEN_NAV_PAGES_KEY)).toContain("p:demo-ext/dashboard");

    await closeMenu();

    // Move Settings to top and hide the remaining More entries -> More auto-collapses, outer trigger stays reachable
    act(() => setPageShown("settings", true));
    await flush();
    await openMenuVia(navTrigger());
    for (const label of [t("sidebar.nav_routines"), t("sidebar.nav_kb"), t("sidebar.nav_machines")]) {
      act(() => menuCheckbox(label)!.click());
    }
    await flush();
    await closeMenu();

    expect(moreFold()).toBeNull();
    // Outer display-options button stays mounted in place so hidden pages are always recoverable
    expect(navTrigger()).not.toBeNull();
    expect(navTrigger().getAttribute("aria-expanded")).toBe("false");

    // Re-enable External Reviews in place -> More reappears immediately
    await openMenuVia(navTrigger());
    expect(navTrigger().getAttribute("aria-expanded")).toBe("true");
    expect(document.body.querySelector('[role="menu"]')).not.toBeNull();
    act(() => menuCheckbox(t("review-sharing.nav_title"))!.click());
    await flush();
    expect(moreFold()).not.toBeNull();

    // One-click Reset to defaults restores all hidden pages (with Undo)
    act(() => menuAction(t("sidebar-display.reset"))!.click());
    await flush();
    expect(localStorage.getItem(HIDDEN_NAV_PAGES_KEY)).toBeNull();
    expect(moreLinks()).toContain("/review-center");
    expect(moreLinks()).toContain(extHref);

    // Collapsed rail also respects hidden pages and exposes the outer display-options trigger
    act(() => root.unmount());
    root = createRoot(host);
    act(() => {
      root.render(<SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();
    expect(host.querySelector("[data-sidebar-nav-display-btn]")).not.toBeNull();
  });
});
