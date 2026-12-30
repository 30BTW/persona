// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { NARROW } from "../../../lib/viewport";
import { getLayout, setSidebarCollapsed } from "../../../lib/layout";
import { navHistorySnapshot, resetNavHistory, setCurrentNavTitle } from "../../../lib/nav-stack";
import { navigate } from "../../../lib/router";
import { preloadNavHistoryMenu } from "./NavHistoryArrows";
import { Sidebar, SidebarRail } from "./Sidebar";
import { SidebarDerived } from "./SidebarDerived";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

beforeAll(async () => {
  await preloadNavHistoryMenu();
});

let host: HTMLDivElement;
let root: Root;
let narrow = false;
const originalMatchMedia = window.matchMedia;

const flush = async () => {
  for (let i = 0; i < 4; i += 1) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  narrow = false;
  window.matchMedia = ((query: string) => ({
    get matches() { return query === NARROW ? narrow : false; },
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  localStorage.clear();
  setSidebarCollapsed(false);
  resetNavHistory();
  history.replaceState(null, "", "/");
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }))));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  window.matchMedia = originalMatchMedia;
  if (getLayout().sidebarCollapsed) setSidebarCollapsed(false);
  resetNavHistory();
  vi.unstubAllGlobals();
});

const navButtons = () => host.querySelector("[data-nav-history-buttons]");

describe("wide-screen history arrows in the sidebar and rail", () => {
  it("shows the arrows in the wide sidebar header and hides them in the narrow drawer or when the macOS bay hosts them", async () => {
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(navButtons()).not.toBeNull();

    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} hideCollapse />));
    await flush();
    expect(navButtons()).toBeNull();

    narrow = true;
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(navButtons()).toBeNull();
  });

  it("keeps the wide sidebar brand row full width: arrows and tools share the top row, the assistant sits alone below", async () => {
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const outer = navButtons()!.parentElement!;
    const tools = host.querySelector("[data-sidebar-collapse]")!.parentElement!;
    const switcher = host.querySelector<HTMLElement>('[data-ui-placement="core/navigation.switch-assistant"][data-ui-protected="true"]')!;
    const brand = switcher.parentElement!;
    expect(switcher).not.toBeNull();
    expect(switcher.className).toContain("min-w-0 flex-1");
    expect(outer.contains(tools)).toBe(true);
    expect(outer.contains(brand)).toBe(true);
    expect(tools.contains(navButtons())).toBe(false);
    expect(tools.querySelector("[data-sidebar-collapse]")).not.toBeNull();
    expect(tools.querySelector('[data-ui-placement="core/navigation.search-chats"]')).not.toBeNull();
    expect(brand.contains(navButtons())).toBe(false);
    expect(brand.contains(tools)).toBe(false);
    expect(tools.compareDocumentPosition(brand) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(outer.className).toContain("flex-wrap");
    expect(outer.className).toContain("justify-between");
    expect(outer.className).toContain("gap-y-1.5");
    expect(brand.className).toContain("basis-full");
    expect(brand.className).toContain("w-full basis-full items-center gap-0.5");

    // a phone's drawer and the macOS desktop keep the single-row head without the arrows
    narrow = true;
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(navButtons()).toBeNull();
    const narrowSwitcher = host.querySelector<HTMLElement>('[data-ui-placement="core/navigation.switch-assistant"]')!;
    expect(narrowSwitcher.className).toContain("order-1");
    expect(narrowSwitcher.parentElement!.className).toBe("contents");
    const narrowTools = host.querySelector('[data-ui-placement="core/navigation.search-chats"]')!.parentElement!;
    expect(narrowTools.className).toContain("order-2");
    expect(narrowTools.querySelector("[data-sidebar-collapse]")).toBeNull();

    narrow = false;
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} hideCollapse />));
    await flush();
    expect(navButtons()).toBeNull();
    expect(host.querySelector('[data-sidebar-collapse]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/navigation.search-chats"]')).toBeNull();
  });

  it("applies the same two-row head to the derived sidebar variant", async () => {
    act(() => root.render(<SidebarDerived route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const outer = navButtons()!.parentElement!;
    const tools = host.querySelector("[data-sidebar-collapse]")!.parentElement!;
    const switcher = host.querySelector<HTMLElement>('[data-ui-placement="core/navigation.switch-assistant"][data-ui-protected="true"]')!;
    const brand = switcher.parentElement!;
    expect(outer.contains(tools)).toBe(true);
    expect(outer.contains(brand)).toBe(true);
    expect(tools.querySelector("[data-sidebar-collapse]")).not.toBeNull();
    expect(brand.contains(navButtons())).toBe(false);
    expect(brand.className).toContain("basis-full");
    expect(switcher.className).toContain("min-w-0 flex-1");

    narrow = true;
    act(() => root.render(<SidebarDerived route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(navButtons()).toBeNull();
    expect(host.querySelector("[data-sidebar-collapse]")).toBeNull();
  });

  it("walks the wide sidebar arrows to both stack boundaries and opens the history menu without leaving the app", async () => {
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    navigate("/overview");
    setCurrentNavTitle("总览");
    navigate("/inbox");
    setCurrentNavTitle("收件箱");
    act(() => root.render(<Sidebar route={{ name: "inbox" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const back = () => host.querySelector<HTMLButtonElement>("[data-nav-history-back]")!;
    const forward = () => host.querySelector<HTMLButtonElement>("[data-nav-history-forward]")!;
    expect(back().getAttribute("aria-disabled")).toBeNull();
    expect(forward().getAttribute("aria-disabled")).toBe("true");

    const go = vi.spyOn(history, "go");
    // Forward at the newest page is inert and never steps the browser forward
    act(() => forward().click());
    expect(go).not.toHaveBeenCalled();

    // Back to /overview enables Forward; Back again reaches the first page and disables Back
    act(() => back().click());
    expect(go).toHaveBeenLastCalledWith(-1);
    await act(async () => {
      await new Promise<void>((resolve) => {
        addEventListener("popstate", () => resolve(), { once: true });
        history.back();
      });
    });
    expect(location.pathname).toBe("/overview");
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(back().getAttribute("aria-disabled")).toBeNull();
    expect(forward().getAttribute("aria-disabled")).toBeNull();
    act(() => back().click());
    expect(go).toHaveBeenLastCalledWith(-1);
    await act(async () => {
      await new Promise<void>((resolve) => {
        addEventListener("popstate", () => resolve(), { once: true });
        history.back();
      });
    });
    expect(location.pathname).toBe("/");
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(back().getAttribute("aria-disabled")).toBe("true");
    expect(forward().getAttribute("aria-disabled")).toBeNull();
    go.mockClear();
    // At the oldest kept entry Back is inert: the browser never leaves the app
    act(() => back().click());
    expect(go).not.toHaveBeenCalled();
    expect(navHistorySnapshot().canGoBack).toBe(false);

    // Right-click opens the history menu; choosing an entry jumps by the exact delta
    act(() => { back().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 30, clientY: 30 })); });
    const rows = [...document.body.querySelectorAll<HTMLButtonElement>('[data-nav-history-menu] [role="menuitem"]')];
    expect(rows).toHaveLength(3);
    expect(rows[0]!.textContent).toContain("/");
    expect(rows[0]!.getAttribute("aria-current")).toBe("page");
    expect(rows[1]!.textContent).toBe("总览");
    expect(rows[2]!.textContent).toBe("收件箱");
    act(() => rows[2]!.click());
    expect(go).toHaveBeenLastCalledWith(2);
    expect(document.body.querySelector("[data-nav-history-menu]")).toBeNull();
  });

  it("shows the arrows stacked in the rail top controls unless the macOS bay hosts them", async () => {
    act(() => root.render(<SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const buttons = navButtons();
    expect(buttons).not.toBeNull();
    expect(buttons!.className).toContain("flex-col");
    expect(host.querySelector("[data-rail-top-controls]")?.contains(buttons)).toBe(true);

    act(() => root.render(<SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} hideCollapse />));
    await flush();
    expect(navButtons()).toBeNull();
  });
});
