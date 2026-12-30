// @vitest-environment jsdom
// End-to-end sidebar locate tests covering:
// - revealSidebarRow sticky-heading clearance & zero-wobble when already visible
// - a row that is the first under a heading further down, opened by its link and located (#41518)
// - unfolding only the target's ancestor groups (classic Sidebar & experimental SidebarDerived)
// - one-click unfold from collapsed rail via revealSidebar
// - identical titles on different machines matching strictly by machine_id + session_id
// - BotMux filter-hidden toast while preserving filter config and scroll position
// - rapid repeat clicks & conversation switch cancellation
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } } as unknown as typeof IntersectionObserver;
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

import { initI18n, t } from "../i18n";
import { refreshAgentSessions, resetAgents, type AgentSession } from "../lib/agents";
import { refreshAgentsDisplay, resetAgentsDisplay, seedAgentsDisplay } from "../lib/agents-display";
import { keepAgentsSnapshot, resetAgentsSnapshot } from "../lib/agents-snapshot";
import { writeSidebarDerivedNav } from "../lib/labs";
import { getLayout, revealSidebar, setSidebarCollapsed } from "../lib/layout";
import { clearSidebarLocate, getPendingSidebarLocate, locateInSidebar, setAgentGrouping, sidebarLocateTarget } from "../lib/sidebar-api";
import { resolveAgentsLocateMiss, revealSidebarRow, SidebarLocateContext } from "../lib/sidebar-locate";
import { connect, disconnect, getState, refresh, refreshAssistant, reset, upsertSession } from "../lib/store";
import type { Machine, Session } from "../lib/types";
import * as atoms from "../ui/atoms";
import { Toasts } from "../ui/atoms";
import { LocalAgentsTab } from "./agents/LocalAgentsTab";
import { Sidebar } from "./shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

async function flush(rounds = 6) {
  for (let i = 0; i < rounds; i++) {
    await act(async () => {
      await vi.dynamicImportSettled();
      await new Promise((r) => setTimeout(r, 0));
    });
  }
}

// Where a list draws what has its place `top` px down: higher as the list scrolls, and a heading never higher than
// `sticks`, its place below the headings around it (styles.css .sidebar-group-heading). jsdom lays nothing out.
const drawnAt = (list: HTMLElement, top: number, height: number, sticks = -Infinity) =>
  new DOMRect(0, Math.max(top - list.scrollTop, sticks), 280, height);

describe("revealSidebarRow geometry", () => {
  let box: HTMLDivElement;

  beforeEach(() => {
    box = document.createElement("div");
    document.body.append(box);
  });

  afterEach(() => {
    box.remove();
  });

  it("does not scroll when the row is already fully visible below sticky group headings", () => {
    box.style.overflowY = "auto";
    box.scrollTop = 120;
    const group = document.createElement("div");
    group.setAttribute("data-sidebar-group", "");
    const heading = document.createElement("div");
    heading.setAttribute("data-sidebar-group-heading", "");
    heading.style.position = "sticky";
    const row = document.createElement("a");
    group.append(heading, row);
    box.append(group);

    vi.spyOn(box, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 280, 500));
    vi.spyOn(heading, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 280, 32));
    vi.spyOn(row, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 80, 280, 30));

    expect(revealSidebarRow(row)).toBe("visible");
    expect(box.scrollTop).toBe(120);
  });

  it("scrolls when obscured by a sticky heading and avoids placing the row underneath it", () => {
    box.style.overflowY = "auto";
    box.scrollTop = 300;
    const group = document.createElement("div");
    group.setAttribute("data-sidebar-group", "");
    const heading = document.createElement("div");
    heading.setAttribute("data-sidebar-group-heading", "");
    heading.style.position = "sticky";
    const row = document.createElement("a");
    group.append(heading, row);
    box.append(group);

    vi.spyOn(box, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 280, 400));
    vi.spyOn(heading, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 280, 40));
    // Row top (20) is behind the sticky heading (bottom 40).
    vi.spyOn(row, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 20, 280, 32));

    expect(revealSidebarRow(row)).toBe("scrolled");
    // Visible band is [40, 400], center = 220; row center = 36 -> delta = 36 - 220 = -184 -> scrollTop = 116.
    expect(box.scrollTop).toBe(116);
  });

  // A heading further down than the list's lower edge left no space below it: its first row went to that edge, just out
  // of view, and stayed there however often it was looked for (#41518).
  it("brings a row to the same place wherever its headings were, the first one under a heading further down too", () => {
    box.style.overflowY = "auto";
    const heading = (group: HTMLElement) => {
      group.setAttribute("data-sidebar-group", "");
      const el = document.createElement("div");
      el.setAttribute("data-sidebar-group-heading", "");
      el.style.position = "sticky";
      group.append(el);
      return el;
    };
    const agents = document.createElement("div"), todo = document.createElement("div");
    const outer = heading(agents), inner = heading(todo);
    const first = document.createElement("a"), last = document.createElement("a");
    todo.append(first, last);
    agents.append(todo);
    box.append(agents);
    vi.spyOn(box, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 280, 500));
    vi.spyOn(outer, "getBoundingClientRect").mockImplementation(() => drawnAt(box, 100, 62, 0));
    vi.spyOn(inner, "getBoundingClientRect").mockImplementation(() => drawnAt(box, 1000, 26, 62));
    vi.spyOn(first, "getBoundingClientRect").mockImplementation(() => drawnAt(box, 1026, 32));
    vi.spyOn(last, "getBoundingClientRect").mockImplementation(() => drawnAt(box, 1400, 32));

    for (const row of [first, last])
      // the list at its top, with the heading at its lower edge, and past the row
      for (const from of [0, 526, 1500]) {
        box.scrollTop = from;
        expect(revealSidebarRow(row)).toBe("scrolled");
        // the headings take 62 + 26 px where they stick, so the middle of [88, 500] is the row's
        expect(row.getBoundingClientRect().top).toBe(278);
        expect(revealSidebarRow(row)).toBe("visible");
        expect(row.getBoundingClientRect().top).toBe(278);
      }
  });

  // Under liquid-glass, .sidebar-group-heading is position: static (styles.css), so headings scroll away with their
  // rows and must not reserve covered space above the row (#41581).
  it("reserves heading space only when headings stick, centering static headings across the full list (#41581)", () => {
    box.style.overflowY = "auto";
    const heading = (group: HTMLElement) => {
      group.setAttribute("data-sidebar-group", "");
      const el = document.createElement("div");
      el.setAttribute("data-sidebar-group-heading", "");
      group.append(el);
      return el;
    };
    const agents = document.createElement("div"), todo = document.createElement("div");
    const outer = heading(agents), inner = heading(todo);
    const first = document.createElement("a"), last = document.createElement("a");
    todo.append(first, last);
    agents.append(todo);
    box.append(agents);

    let listHeight = 500;
    let sticky = true;
    vi.spyOn(box, "getBoundingClientRect").mockImplementation(() => new DOMRect(0, 0, 280, listHeight));
    vi.spyOn(outer, "getBoundingClientRect").mockImplementation(() => drawnAt(box, 100, 62, sticky ? 0 : -Infinity));
    vi.spyOn(inner, "getBoundingClientRect").mockImplementation(() => drawnAt(box, 1000, 26, sticky ? 62 : -Infinity));
    vi.spyOn(first, "getBoundingClientRect").mockImplementation(() => drawnAt(box, 1026, 32));
    vi.spyOn(last, "getBoundingClientRect").mockImplementation(() => drawnAt(box, 1400, 32));

    // Same list with sticky headings: band is [88, 500], middle = 294 -> row top = 278.
    sticky = true;
    outer.style.position = "sticky";
    inner.style.position = "sticky";
    for (const row of [first, last]) {
      box.scrollTop = 0;
      expect(revealSidebarRow(row)).toBe("scrolled");
      expect(row.getBoundingClientRect().top).toBe(278);
    }

    // Same list with static headings: band is [0, 500], middle = 250 -> row top = 234.
    sticky = false;
    outer.style.position = "static";
    inner.style.position = "static";
    for (const row of [first, last]) {
      for (const from of [0, 526, 1500]) {
        box.scrollTop = from;
        expect(revealSidebarRow(row)).toBe("scrolled");
        expect(row.getBoundingClientRect().top).toBe(234);
        expect(revealSidebarRow(row)).toBe("visible");
        expect(row.getBoundingClientRect().top).toBe(234);
      }
    }

    // In a short window (120 px), sticky headings (88 px) leave only [88, 120] while static headings keep [0, 120].
    listHeight = 120;
    sticky = true;
    outer.style.position = "sticky";
    inner.style.position = "sticky";
    box.scrollTop = 0;
    expect(revealSidebarRow(first)).toBe("scrolled");
    expect(first.getBoundingClientRect().top).toBe(88);

    sticky = false;
    outer.style.position = "static";
    inner.style.position = "static";
    box.scrollTop = 0;
    expect(revealSidebarRow(first)).toBe("scrolled");
    expect(first.getBoundingClientRect().top).toBe(44);
  });

  it("returns clipped while inside an inert or 0px Collapse container", () => {
    box.style.overflowY = "auto";
    const collapse = document.createElement("div");
    collapse.style.overflowY = "clip";
    const row = document.createElement("a");
    collapse.append(row);
    box.append(collapse);

    vi.spyOn(collapse, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 280, 0));
    expect(revealSidebarRow(row)).toBe("clipped");
  });
});

describe("Sidebar locate current conversation", () => {
  let host: HTMLDivElement;
  let root: Root;

  const machineA: Machine = { id: "m1", name: "Mac Studio", online: true };
  const machineB: Machine = { id: "m2", name: "Linux Box", online: true };
  const mainConv: Session = {
    machine_id: "m1",
    manager: "assistant",
    session_id: "c-main",
    title: "Persona",
    assistant: true,
    cwd: "",
    status: "idle",
    state: "idle",
    updated_at: "2026-12-09T09:00:00Z",
  };
  const sessionA: Session = {
    machine_id: "m1",
    session_id: "s-a",
    title: "General Greeting",
    cwd: "/code/alpha",
    space_name: "alpha",
    status: "idle",
    state: "idle",
    updated_at: "2026-12-09T09:01:00Z",
  };
  const sessionB: Session = {
    machine_id: "m2",
    session_id: "s-b",
    title: "General Greeting",
    cwd: "/code/beta",
    space_name: "beta",
    status: "working",
    state: "working",
    updated_at: "2026-12-09T09:02:00Z",
  };
  const botmuxSession: Session = {
    machine_id: "m1",
    session_id: "s-bot",
    title: "Lark Bot Task",
    cwd: "/code/alpha",
    space_name: "alpha",
    pane_id: "botmux:oc_123",
    status: "idle",
    state: "idle",
    updated_at: "2026-12-09T09:03:00Z",
  };

  beforeEach(async () => {
    await initI18n("zh-Hans");
    localStorage.clear();
    localStorage.setItem("sidebar.agents.always_show", "1");
    sessionStorage.clear();
    clearSidebarLocate();
    writeSidebarDerivedNav(false);
    setSidebarCollapsed(false);
    resetAgents();
    resetAgentsDisplay();
    reset();

    const sessions = [sessionA, sessionB, botmuxSession];
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://x").pathname;
        const body = path === "/api/v1/assistant"
          ? { machine_id: "m1", main: "c-main", name: "Assistant", conversations: [mainConv] }
          : path === "/api/v1/machines"
            ? { machines: [machineA, machineB] }
            : path === "/api/v1/sessions"
              ? { sessions }
              : {};
        return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
      }),
    );

    Object.assign(getState(), {
      loaded: true,
      machines: [machineA, machineB],
      sessions: { m1: [mainConv, sessionA, botmuxSession], m2: [sessionB] },
    });
    upsertSession(mainConv);
    upsertSession(sessionA);
    upsertSession(sessionB);
    upsertSession(botmuxSession);

    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    clearSidebarLocate();
    writeSidebarDerivedNav(false);
    setSidebarCollapsed(false);
    vi.unstubAllGlobals();
    localStorage.clear();
    sessionStorage.clear();
    resetAgents();
    resetAgentsDisplay();
    reset();
  });

  it("unfolds only the target machine group after manual collapse and matches identical titles by machineId+sessionId", async () => {
    await refreshAssistant();
    setAgentGrouping("machine");

    await act(async () => {
      root.render(
        <>
          <Sidebar route={{ name: "session", mid: "m1", sid: "s-a" }} onSearch={() => {}} onNewAgent={() => {}} />
          <Toasts />
        </>,
      );
    });
    await flush();

    // Manually fold both Mac Studio (holds active s-a) and Linux Box.
    const headingButtons = () => [...host.querySelectorAll<HTMLButtonElement>("[data-sidebar-group-heading] button[aria-expanded]")];
    const macHeading = headingButtons().find((b) => b.textContent?.includes("Mac Studio"));
    const linuxHeading = headingButtons().find((b) => b.textContent?.includes("Linux Box"));
    expect(macHeading).toBeDefined();
    expect(linuxHeading).toBeDefined();

    if (macHeading!.getAttribute("aria-expanded") === "true") act(() => macHeading!.click());
    if (linuxHeading!.getAttribute("aria-expanded") === "true") act(() => linuxHeading!.click());
    await flush();
    expect(macHeading!.getAttribute("aria-expanded")).toBe("false");
    expect(linuxHeading!.getAttribute("aria-expanded")).toBe("false");

    // Trigger explicit locate for m1/s-a (same active route, session id unchanged!).
    act(() => {
      locateInSidebar({ key: "s:m1/s-a", session: { machineId: "m1", sessionId: "s-a" } });
    });
    await flush();

    // Only Mac Studio opens; Linux Box stays folded!
    const macAfter = headingButtons().find((b) => b.textContent?.includes("Mac Studio"));
    const linuxAfter = headingButtons().find((b) => b.textContent?.includes("Linux Box"));
    expect(macAfter?.getAttribute("aria-expanded")).toBe("true");
    expect(linuxAfter?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('a[href="/s/m1/s-a"]')).not.toBeNull();
  });

  // "Linux Box" is 2,000 px down a list 500 px tall, and its only Agent is the row right below that heading (#41518, #41581).
  it.each([
    ["Sidebar", "sticky", false, 278],
    ["Sidebar", "static", false, 234],
    ["SidebarDerived", "sticky", true, 278],
    ["SidebarDerived", "static", true, 234],
  ] as const)("%s (%s headings) brings the first row under a heading further down into view, opened by its link and located", async (_name, position, derived, expectedTop) => {
    const agentsHeading = (el: Element) => el.matches("[data-sidebar-group-heading]") && el.querySelector("[data-sidebar-agents-controls]") !== null;
    const linuxHeading = (el: Element) => el.matches("[data-sidebar-group-heading]") && !agentsHeading(el) && Boolean(el.textContent?.includes("Linux Box"));
    const list = () => host.querySelector<HTMLElement>("[data-sidebar-scroller]")!;
    const row = () => host.querySelector<HTMLElement>('a[href="/s/m2/s-b"]')!;
    const soon = (check: () => void) => vi.waitFor(check, { timeout: 4000 });
    const scrolls = document.createElement("style");
    scrolls.textContent = `[data-sidebar-scroller] { overflow-y: auto; } .sidebar-group-heading { position: ${position}; }`;
    document.head.append(scrolls);
    const height = vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(32);
    const layout = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (agentsHeading(this)) return drawnAt(list(), 100, 62, position === "sticky" ? 0 : -Infinity);
      if (linuxHeading(this)) return drawnAt(list(), 2000, 26, position === "sticky" ? 62 : -Infinity);
      if (this.contains(row()) && !this.contains(list()) && !this.querySelector("[data-sidebar-group-heading]")) return drawnAt(list(), 2026, 32);
      return new DOMRect(0, 0, 280, 500);
    });
    try {
      await refreshAssistant();
      writeSidebarDerivedNav(derived);
      localStorage.setItem("persona.sidebarPrimaryTab", "local");
      setAgentGrouping("machine");
      await act(async () => {
        root.render(<Sidebar route={{ name: "session", mid: "m2", sid: "s-b" }} onSearch={() => {}} onNewAgent={() => {}} />);
      });
      await flush(10);
      expect([...host.querySelectorAll("[data-sidebar-group-heading]")].some(linuxHeading), "the row stands under the heading the test lays out").toBe(true);
      await soon(() => expect(row().getBoundingClientRect().top).toBe(expectedTop));

      // the reader scrolls back to the top of the list, and presses Locate in the chat's header
      act(() => void list().dispatchEvent(new Event("wheel", { bubbles: true })));
      list().scrollTop = 0;
      await flush();
      expect(row().getBoundingClientRect().top).toBe(2026);
      const locate = () => act(() => void locateInSidebar(sidebarLocateTarget({ mid: "m2", sid: "s-b" })));
      locate();
      await soon(() => expect(row().getBoundingClientRect().top).toBe(expectedTop));

      // located again while it is in view, it stays where it is
      const done = () => soon(() => expect(getPendingSidebarLocate()).toBeNull());
      await done();
      list().scrollTop -= 60;
      locate();
      await done();
      expect(row().getBoundingClientRect().top).toBe(expectedTop + 60);
    } finally {
      layout.mockRestore();
      height.mockRestore();
      scrolls.remove();
    }
  });

  it("shows filter-hidden toast and preserves BotMux hide rule without unfolding or scrolling", async () => {
    await refreshAssistant();
    setAgentGrouping("machine");

    await act(async () => {
      root.render(
        <>
          <Sidebar route={{ name: "session", mid: "m1", sid: "s-bot" }} onSearch={() => {}} onNewAgent={() => {}} />
          <Toasts />
        </>,
      );
    });
    await flush();

    const scroller = host.querySelector<HTMLElement>("[data-sidebar-scroller]")!;
    scroller.scrollTop = 180;

    act(() => {
      locateInSidebar({ key: "s:m1/s-bot", session: { machineId: "m1", sessionId: "s-bot" } });
    });
    await flush();

    expect(scroller.scrollTop).toBe(180);
    expect(host.querySelector('a[href="/s/m1/s-bot"]')).toBeNull();
    expect(document.body.textContent).toContain("当前对话已被侧栏筛选隐藏");
  });

  it("switches to the local tab and unfolds target in experimental SidebarDerived, while still respecting BotMux hide", async () => {
    await refreshAssistant();
    writeSidebarDerivedNav(true);
    localStorage.setItem("persona.sidebarPrimaryTab", "chats");
    setAgentGrouping("machine");

    await act(async () => {
      root.render(
        <>
          <Sidebar route={{ name: "session", mid: "m2", sid: "s-b" }} onSearch={() => {}} onNewAgent={() => {}} />
          <Toasts />
        </>,
      );
    });
    await flush();

    expect(host.querySelector('[data-primary-tab="chats"]')?.getAttribute("aria-checked")).toBe("true");

    act(() => {
      locateInSidebar({ key: "s:m2/s-b", session: { machineId: "m2", sessionId: "s-b" } });
    });
    await flush(10);

    expect(host.querySelector('[data-primary-tab="local"]')?.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector('a[href="/s/m2/s-b"]')).not.toBeNull();

    // Locate the BotMux-hidden conversation: stays on current filter & shows toast without exposing the hidden row.
    act(() => {
      locateInSidebar({ key: "s:m1/s-bot", session: { machineId: "m1", sessionId: "s-bot" } });
    });
    await flush();

    expect(host.querySelector('a[href="/s/m1/s-bot"]')).toBeNull();
    expect(document.body.textContent).toContain("当前对话已被侧栏筛选隐藏");
  });

  it("reveals collapsed sidebar layout in one call and collapses rapid duplicate locate clicks", () => {
    setSidebarCollapsed(true);
    expect(getLayout().sidebarCollapsed).toBe(true);
    revealSidebar();
    expect(getLayout().sidebarCollapsed).toBe(false);
    expect(getLayout().maximized).toBe(false);

    const r1 = locateInSidebar({ key: "s:m1/s-a", session: { machineId: "m1", sessionId: "s-a" } });
    const r2 = locateInSidebar({ key: "s:m1/s-a", session: { machineId: "m1", sessionId: "s-a" } });
    expect(r2.id).toBe(r1.id);
  });

  it("marks and locates slash-containing local agent rows in by-state grouping without duplicate key warnings", async () => {
    const slashMachine: Machine = { id: "m2/team", name: "Team Box", online: true };
    const targetSession: Session = {
      machine_id: "m2",
      session_id: "team/s-b",
      title: "Team Worker B",
      cwd: "/code/beta",
      space_name: "beta",
      status: "working",
      state: "working",
      updated_at: "2026-12-09T09:05:00Z",
    };
    const collidingSession: Session = {
      machine_id: "m2/team",
      session_id: "s-b",
      title: "Colliding Worker",
      cwd: "/code/team",
      space_name: "team",
      status: "working",
      state: "working",
      updated_at: "2026-12-09T09:04:00Z",
    };
    const sessions = [sessionA, targetSession, collidingSession];
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://x").pathname;
        const body = path === "/api/v1/assistant"
          ? { machine_id: "m1", main: "c-main", name: "Assistant", conversations: [mainConv] }
          : path === "/api/v1/machines"
            ? { machines: [machineA, machineB, slashMachine] }
            : path === "/api/v1/sessions"
              ? { sessions }
              : {};
        return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
      }),
    );
    Object.assign(getState(), {
      loaded: true,
      machines: [machineA, machineB, slashMachine],
      sessions: { m1: [mainConv, sessionA], m2: [targetSession], "m2/team": [collidingSession] },
    });
    upsertSession(targetSession);
    upsertSession(collidingSession);
    await refreshAssistant();
    writeSidebarDerivedNav(true);
    localStorage.setItem("persona.sidebarPrimaryTab", "local");
    setAgentGrouping("state");

    const consoleError = vi.spyOn(console, "error");
    try {
      await act(async () => {
        root.render(
          <>
            <Sidebar route={{ name: "session", mid: "m2", sid: "team/s-b" }} onSearch={() => {}} onNewAgent={() => {}} />
            <Toasts />
          </>,
        );
      });
      await flush(10);

      const currentBefore = host.querySelector<HTMLAnchorElement>('a[aria-current="page"]');
      expect(currentBefore).not.toBeNull();
      expect(currentBefore?.getAttribute("href")).toBe("/s/m2/team%2Fs-b");

      // Manually fold the Working section, then explicitly locate m2 / team/s-b.
      const workingHeading = [...host.querySelectorAll<HTMLButtonElement>("[data-sidebar-group-heading] button[aria-expanded]")]
        .find((b) => b.getAttribute("aria-expanded") === "true");
      if (workingHeading) {
        act(() => workingHeading.click());
        await flush();
      }
      act(() => {
        locateInSidebar(sidebarLocateTarget({ mid: "m2", sid: "team/s-b" }));
      });
      await flush(10);

      const currentAfter = host.querySelector<HTMLAnchorElement>('a[aria-current="page"]');
      expect(currentAfter).not.toBeNull();
      expect(currentAfter?.getAttribute("href")).toBe("/s/m2/team%2Fs-b");
      expect(
        consoleError.mock.calls.filter((args) => args.some((arg) => typeof arg === "string" && arg.includes("same key"))),
        "no React duplicate-key warning for slash-colliding workers",
      ).toEqual([]);
    } finally {
      consoleError.mockRestore();
    }
  });

  // A bot's chat in a hidden folder has only its row under Bots: Locate brings that row into view, opening Bots if
  // folded, without showing a filter-hidden toast; a hidden-folder chat without a bot stays unchanged (#41581).
  it.each([
    ["Sidebar (show_botmux=true)", false, true],
    ["Sidebar (default botmux hidden)", false, false],
    ["SidebarDerived", true, true],
  ] as const)("%s locates a bot's chat in a hidden folder via Bots (open and folded) and leaves one without a bot unchanged (#41581)", async (_label, derived, showBotmux) => {
    const hiddenBotChat: Session = {
      machine_id: "m1",
      session_id: "s-hidden-bot",
      title: "Backup keeper chat",
      cwd: "/quiet/backup",
      space_name: "backup",
      status: "idle",
      state: "idle",
      hidden_by_directory: true,
      updated_at: "2026-12-09T09:04:00Z",
    };
    const hiddenPlainChat: Session = {
      machine_id: "m1",
      session_id: "s-hidden-plain",
      title: "Hidden plain chat",
      cwd: "/quiet/plain",
      space_name: "plain",
      status: "idle",
      state: "idle",
      hidden_by_directory: true,
      updated_at: "2026-12-09T09:04:00Z",
    };
    const botAgents: AgentSession[] = [
      {
        id: "bot_backup:endpoint",
        source: "bot_backup",
        sessionKey: "endpoint",
        accountId: "backup",
        provider: "bot",
        title: "Backup keeper",
        kind: "bot",
        canSend: true,
        unreadCount: 0,
        rankTimeMs: 2,
        bot: { machineId: "m1", sessionId: "s-hidden-bot", agent: "claude", status: "idle" },
      },
      {
        id: "bot_beta:endpoint",
        source: "bot_beta",
        sessionKey: "endpoint",
        accountId: "beta",
        provider: "bot",
        title: "Beta bot",
        kind: "bot",
        canSend: true,
        unreadCount: 0,
        rankTimeMs: 1,
        bot: { machineId: "m2", sessionId: "s-b", agent: "claude", status: "working" },
      },
    ];
    const sessions = [sessionA, sessionB, hiddenBotChat, hiddenPlainChat];
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://x").pathname;
        const body = path === "/api/v1/assistant"
          ? { machine_id: "m1", main: "c-main", name: "Assistant", conversations: [mainConv] }
          : path === "/api/v1/machines"
            ? { machines: [machineA, machineB] }
            : path === "/api/v1/sessions"
              ? { sessions }
              : path === "/api/v1/agents"
                ? { sources: botAgents.map((a) => ({ source: a.source, enabled: true })) }
                : path === "/api/v1/agents/sessions"
                  ? { sessions: botAgents }
                  : path === "/api/v1/agents/display-settings"
                    ? { show_botmux: showBotmux, configured: true }
                    : {};
        return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
      }),
    );
    Object.assign(getState(), {
      loaded: true,
      machines: [machineA, machineB],
      sessions: { m1: [mainConv, sessionA, hiddenBotChat, hiddenPlainChat], m2: [sessionB] },
    });
    upsertSession(hiddenBotChat);
    upsertSession(hiddenPlainChat);

    const list = () => host.querySelector<HTMLElement>("[data-sidebar-scroller]")!;
    const botHeading = (el: Element) => el.matches("[data-sidebar-group-heading]") && Boolean(el.textContent?.includes(t("sidebar.personal_agents")));
    const botButton = () => [...host.querySelectorAll<HTMLButtonElement>("[data-sidebar-group-heading] button[aria-expanded]")]
      .find((b) => b.textContent?.includes(t("sidebar.personal_agents")));
    const backupRow = () => host.querySelector<HTMLElement>('a[href="/s/m1/s-hidden-bot"]');
    const ownVisibleRow = () => [...host.querySelectorAll<HTMLElement>('a[href="/s/m2/s-b"]')].find((el) => el.textContent?.includes("General Greeting")) ?? null;
    const soon = (check: () => void) => vi.waitFor(check, { timeout: 4000 });
    const scrolls = document.createElement("style");
    scrolls.textContent = "[data-sidebar-scroller] { overflow-y: auto; } .sidebar-group-heading { position: sticky; }";
    document.head.append(scrolls);
    const height = vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(42);
    const toastSpy = vi.spyOn(atoms, "toast");
    const layout = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (botHeading(this)) return drawnAt(list(), 200, 26, 0);
      if (this.matches("[data-sidebar-group-heading]")) return new DOMRect(0, 0, 280, 26);
      if (backupRow() && (this === backupRow() || this.contains(backupRow()!)) && !this.contains(list()) && !this.querySelector("[data-sidebar-group-heading]")) {
        return drawnAt(list(), 226, 42);
      }
      if (ownVisibleRow() && (this === ownVisibleRow() || this.contains(ownVisibleRow()!)) && !this.contains(list()) && !this.querySelector("[data-sidebar-group-heading]")) {
        return drawnAt(list(), 1200, 32);
      }
      return new DOMRect(0, 0, 280, 500);
    });

    try {
      await refreshAssistant();
      await refreshAgentsDisplay();
      await act(async () => { await refreshAgentSessions(); });
      writeSidebarDerivedNav(derived);
      localStorage.setItem("persona.sidebarPrimaryTab", "local");
      setAgentGrouping("machine");

      // 1. Bots section open: hidden-folder bot chat has only its Bots row; Locate brings it into view.
      await act(async () => {
        root.render(
          <>
            <Sidebar route={{ name: "session", mid: "m1", sid: "s-hidden-bot" }} onSearch={() => {}} onNewAgent={() => {}} />
            <Toasts />
          </>,
        );
      });
      await flush(10);
      expect(host.querySelectorAll('a[href="/s/m1/s-hidden-bot"]').length).toBe(1);
      expect(botButton()?.getAttribute("aria-expanded")).toBe("true");

      act(() => void list().dispatchEvent(new Event("wheel", { bubbles: true })));
      list().scrollTop = 1000;
      await flush();
      expect(backupRow()!.getBoundingClientRect().top).toBeLessThan(0);

      act(() => void locateInSidebar(sidebarLocateTarget({ mid: "m1", sid: "s-hidden-bot" })));
      await soon(() => expect(getPendingSidebarLocate()).toBeNull());
      // Band below the 26 px sticky Bots heading is [26, 500], middle 263 -> 42 px row top = 242.
      expect(backupRow()!.getBoundingClientRect().top).toBe(242);
      expect(toastSpy).not.toHaveBeenCalled();

      // 2. Bots section folded: Locate unfolds Bots (without overwriting stored fold) and brings the bot row into view.
      act(() => botButton()!.click());
      await flush(10);
      expect(botButton()?.getAttribute("aria-expanded")).toBe("false");
      expect(localStorage.getItem("fold:personal-agents")).toBe("1");
      act(() => void list().dispatchEvent(new Event("wheel", { bubbles: true })));
      list().scrollTop = 1000;
      await flush();

      act(() => void locateInSidebar(sidebarLocateTarget({ mid: "m1", sid: "s-hidden-bot" })));
      await soon(() => expect(botButton()?.getAttribute("aria-expanded")).toBe("true"));
      await soon(() => expect(backupRow()).not.toBeNull());
      await soon(() => expect(getPendingSidebarLocate()).toBeNull());
      expect(backupRow()!.getBoundingClientRect().top).toBe(242);
      expect(localStorage.getItem("fold:personal-agents")).toBe("1");
      expect(toastSpy).not.toHaveBeenCalled();

      // 3. Visible bot chat (own row exists in Agents) with Bots folded: Locate reveals the own row and keeps Bots folded.
      act(() => botButton()!.click());
      await flush(10);
      expect(botButton()?.getAttribute("aria-expanded")).toBe("false");
      await act(async () => {
        root.render(
          <>
            <Sidebar route={{ name: "session", mid: "m2", sid: "s-b" }} onSearch={() => {}} onNewAgent={() => {}} />
            <Toasts />
          </>,
        );
      });
      await flush(10);
      act(() => void list().dispatchEvent(new Event("wheel", { bubbles: true })));
      list().scrollTop = 0;
      await flush();
      act(() => void locateInSidebar(sidebarLocateTarget({ mid: "m2", sid: "s-b" })));
      await soon(() => expect(getPendingSidebarLocate()).toBeNull());
      expect(botButton()?.getAttribute("aria-expanded")).toBe("false");
      expect(ownVisibleRow()!.getBoundingClientRect().top).toBeGreaterThanOrEqual(0);
      expect(ownVisibleRow()!.getBoundingClientRect().bottom).toBeLessThanOrEqual(500);

      // 4. Hidden-folder chat WITHOUT a bot: Bots stays folded and scroll does not move.
      await act(async () => {
        root.render(
          <>
            <Sidebar route={{ name: "session", mid: "m1", sid: "s-hidden-plain" }} onSearch={() => {}} onNewAgent={() => {}} />
            <Toasts />
          </>,
        );
      });
      await flush(10);
      expect(botButton()?.getAttribute("aria-expanded")).toBe("false");
      act(() => void list().dispatchEvent(new Event("wheel", { bubbles: true })));
      list().scrollTop = 420;
      await flush();
      act(() => void locateInSidebar(sidebarLocateTarget({ mid: "m1", sid: "s-hidden-plain" })));
      await flush(10);
      expect(botButton()?.getAttribute("aria-expanded")).toBe("false");
      expect(list().scrollTop).toBe(420);
      expect(host.querySelector('a[href="/s/m1/s-hidden-plain"]')).toBeNull();
    } finally {
      toastSpy.mockRestore();
      layout.mockRestore();
      height.mockRestore();
      scrolls.remove();
    }
  });
});

// With a kept Agents snapshot on reload, Locate waits for the fresh list before reporting a chat absent from the
// kept list, while still ending if the fresh list cannot be read (#41657).
describe("Sidebar locate with a kept Agents snapshot (#41657)", () => {
  class FakeSocket {
    static OPEN = 1;
    static last: FakeSocket | null = null;
    readyState = 1;
    onopen: (() => void) | null = null;
    onmessage: ((ev: { data: string }) => void) | null = null;
    onclose: ((ev: { code: number; reason: string }) => void) | null = null;
    constructor() { FakeSocket.last = this; }
    send() {}
    close() { this.readyState = 3; }
  }

  let host: HTMLDivElement;
  let root: Root;

  const machine: Machine = { id: "m1", name: "Mac Studio", online: true };
  const mainConv: Session = {
    machine_id: "m1",
    manager: "assistant",
    session_id: "c-main",
    title: "Persona",
    assistant: true,
    cwd: "",
    status: "idle",
    state: "idle",
    updated_at: "2026-12-09T09:00:00Z",
  };
  const keptSession: Session = {
    machine_id: "m1",
    session_id: "s-old",
    title: "Kept Agent",
    cwd: "/code/alpha",
    space_name: "alpha",
    status: "working",
    state: "working",
    updated_at: "2026-12-09T09:01:00Z",
  };
  const freshSession: Session = {
    machine_id: "m1",
    session_id: "s-fresh",
    title: "Fresh Agent",
    cwd: "/code/beta",
    space_name: "beta",
    status: "working",
    state: "working",
    updated_at: "2026-12-09T09:05:00Z",
  };
  const botForFresh: AgentSession = {
    id: "bot_fresh:endpoint",
    source: "bot_fresh",
    sessionKey: "endpoint",
    accountId: "fresh",
    provider: "bot",
    title: "Fresh Bot",
    kind: "bot",
    canSend: true,
    unreadCount: 0,
    rankTimeMs: 2,
    bot: { machineId: "m1", sessionId: "s-fresh", agent: "claude", status: "working" },
  };
  const botForAbsent: AgentSession = {
    id: "bot_absent:endpoint",
    source: "bot_absent",
    sessionKey: "endpoint",
    accountId: "absent",
    provider: "bot",
    title: "Hidden Bot",
    kind: "bot",
    canSend: true,
    unreadCount: 0,
    rankTimeMs: 1,
    bot: { machineId: "m1", sessionId: "s-absent-bot", agent: "claude", status: "idle" },
  };

  const json = (body: unknown, status = 200) =>
    Promise.resolve(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }));

  const seedKeptSnapshot = () => {
    resetAgentsSnapshot();
    keepAgentsSnapshot([machine], [keptSession], Date.parse("2026-12-09T09:02:00Z"));
    window.dispatchEvent(new Event("pagehide"));
    resetAgentsSnapshot(); // next page load reads the kept snapshot from localStorage
  };

  const localOnlyAll = { includeDispatched: true, onToggleIncludeDispatched: () => {}, dispatchedKeys: new Set<string>() };

  beforeEach(async () => {
    await initI18n("zh-Hans");
    localStorage.clear();
    localStorage.setItem("sidebar.agents.always_show", "1");
    sessionStorage.clear();
    clearSidebarLocate();
    writeSidebarDerivedNav(false);
    setSidebarCollapsed(false);
    resetAgents();
    resetAgentsDisplay();
    resetAgentsSnapshot();
    reset();
    localStorage.setItem("persona.token", "token");
    localStorage.setItem("persona.sidebarPrimaryTab", "local");
    localStorage.setItem("fold:personal-agents", "1");
    setAgentGrouping("machine");
    seedKeptSnapshot();
    FakeSocket.last = null;
    vi.stubGlobal("WebSocket", FakeSocket);

    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    disconnect();
    act(() => root.unmount());
    host.remove();
    clearSidebarLocate();
    writeSidebarDerivedNav(false);
    setSidebarCollapsed(false);
    vi.unstubAllGlobals();
    localStorage.clear();
    sessionStorage.clear();
    resetAgents();
    resetAgentsDisplay();
    resetAgentsSnapshot();
    reset();
  });

  it.each([
    ["Sidebar (show_botmux=true)", false, true],
    ["Sidebar (default botmux hidden)", false, false],
    ["SidebarDerived / LocalAgentsTab (show_botmux=true)", true, true],
  ] as const)("%s waits for the fresh list when the chat is only there, then scrolls its own row into view without falling back to Bots", async (_label, derived, showBotmux) => {
    let sessionsAnswer: Session[] | null = null;
    const bots = [botForFresh];
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://hub.example.com").pathname;
        if (path === "/api/v1/assistant") return json({ machine_id: "m1", main: "c-main", name: "Assistant", conversations: [mainConv] });
        if (path === "/api/v1/machines") return json({ machines: [machine] });
        if (path === "/api/v1/agents") return json({ sources: bots.map((b) => ({ source: b.source, enabled: true })) });
        if (path === "/api/v1/agents/sessions") return json({ sessions: bots });
        if (path === "/api/v1/agents/display-settings") return json({ show_botmux: showBotmux, configured: true });
        if (path === "/api/v1/sessions") {
          if (!sessionsAnswer) return new Promise<Response>(() => {});
          return json({ sessions: sessionsAnswer });
        }
        return json({});
      }),
    );

    const list = () => host.querySelector<HTMLElement>("[data-sidebar-scroller]")!;
    const botButton = () => [...host.querySelectorAll<HTMLButtonElement>("[data-sidebar-group-heading] button[aria-expanded]")]
      .find((b) => b.textContent?.includes(t("sidebar.personal_agents")));
    const ownFreshRow = () => [...host.querySelectorAll<HTMLElement>('a[href="/s/m1/s-fresh"]')]
      .find((el) => el.textContent?.includes("Fresh Agent")) ?? null;
    const soon = (check: () => void) => vi.waitFor(check, { timeout: 4000 });
    const scrolls = document.createElement("style");
    scrolls.textContent = "[data-sidebar-scroller] { overflow-y: auto; } .sidebar-group-heading { position: sticky; }";
    document.head.append(scrolls);
    const height = vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(32);
    const toastSpy = vi.spyOn(atoms, "toast");
    const layout = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this.matches("[data-sidebar-group-heading]")) return new DOMRect(0, 0, 280, 26);
      if (ownFreshRow() && (this === ownFreshRow() || this.contains(ownFreshRow()!)) && !this.contains(list()) && !this.querySelector("[data-sidebar-group-heading]")) {
        return drawnAt(list(), 1200, 32);
      }
      return new DOMRect(0, 0, 280, 500);
    });

    try {
      await refreshAssistant();
      seedAgentsDisplay({ show_botmux: showBotmux, configured: true });
      await act(async () => { await refreshAgentSessions(); });
      writeSidebarDerivedNav(derived);

      await act(async () => {
        root.render(
          <>
            <Sidebar route={{ name: "session", mid: "m1", sid: "s-fresh" }} onSearch={() => {}} onNewAgent={() => {}} />
            <Toasts />
          </>,
        );
      });
      await flush(10);

      // Kept snapshot is shown; fresh list has not arrived yet.
      expect(host.querySelector("[data-agents-snapshot]")?.getAttribute("data-agents-snapshot")).toBe("loading");
      expect(ownFreshRow()).toBeNull();
      expect(botButton()?.getAttribute("aria-expanded")).toBe("false");

      act(() => void list().dispatchEvent(new Event("wheel", { bubbles: true })));
      list().scrollTop = 0;
      await flush();

      act(() => void locateInSidebar(sidebarLocateTarget({ mid: "m1", sid: "s-fresh" })));
      await flush(10);

      // Still waiting for the fresh list: Locate stays pending, Bots stays folded, and no filter-hidden toast fires.
      expect(getPendingSidebarLocate()).not.toBeNull();
      expect(botButton()?.getAttribute("aria-expanded")).toBe("false");
      expect(toastSpy).not.toHaveBeenCalled();

      // Fresh list arrives containing s-fresh: its own row is scrolled into view and Bots never opens.
      sessionsAnswer = [keptSession, freshSession];
      await act(async () => { await refresh(); });
      await soon(() => expect(ownFreshRow()).not.toBeNull());
      await soon(() => expect(getPendingSidebarLocate()).toBeNull());
      expect(host.querySelector("[data-agents-snapshot]")).toBeNull();
      expect(ownFreshRow()!.getBoundingClientRect().top).toBeGreaterThanOrEqual(0);
      expect(ownFreshRow()!.getBoundingClientRect().bottom).toBeLessThanOrEqual(500);
      expect(botButton()?.getAttribute("aria-expanded")).toBe("false");
      expect(toastSpy).not.toHaveBeenCalled();
    } finally {
      toastSpy.mockRestore();
      layout.mockRestore();
      height.mockRestore();
      scrolls.remove();
    }
  });

  it.each([
    ["Sidebar", false],
    ["SidebarDerived / LocalAgentsTab", true],
  ] as const)("%s waits for the fresh list before reporting a chat in neither list, then reports once", async (_label, derived) => {
    let sessionsAnswer: Session[] | null = null;
    const bots = [botForAbsent];
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://hub.example.com").pathname;
        if (path === "/api/v1/assistant") return json({ machine_id: "m1", main: "c-main", name: "Assistant", conversations: [mainConv] });
        if (path === "/api/v1/machines") return json({ machines: [machine] });
        if (path === "/api/v1/agents") return json({ sources: bots.map((b) => ({ source: b.source, enabled: true })) });
        if (path === "/api/v1/agents/sessions") return json({ sessions: bots });
        if (path === "/api/v1/agents/display-settings") return json({ show_botmux: true, configured: true });
        if (path === "/api/v1/sessions") {
          if (!sessionsAnswer) return new Promise<Response>(() => {});
          return json({ sessions: sessionsAnswer });
        }
        return json({});
      }),
    );

    const list = () => host.querySelector<HTMLElement>("[data-sidebar-scroller]")!;
    const botButton = () => [...host.querySelectorAll<HTMLButtonElement>("[data-sidebar-group-heading] button[aria-expanded]")]
      .find((b) => b.textContent?.includes(t("sidebar.personal_agents")));
    const absentBotRow = () => host.querySelector<HTMLElement>('a[href="/s/m1/s-absent-bot"]');
    const soon = (check: () => void) => vi.waitFor(check, { timeout: 4000 });
    const scrolls = document.createElement("style");
    scrolls.textContent = "[data-sidebar-scroller] { overflow-y: auto; } .sidebar-group-heading { position: sticky; }";
    document.head.append(scrolls);
    const height = vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(32);
    const toastSpy = vi.spyOn(atoms, "toast");
    const layout = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this.matches("[data-sidebar-group-heading]")) return new DOMRect(0, 0, 280, 26);
      if (absentBotRow() && (this === absentBotRow() || this.contains(absentBotRow()!)) && !this.contains(list()) && !this.querySelector("[data-sidebar-group-heading]")) {
        return drawnAt(list(), 226, 32);
      }
      return new DOMRect(0, 0, 280, 500);
    });

    try {
      await refreshAssistant();
      seedAgentsDisplay({ show_botmux: true, configured: true });
      await act(async () => { await refreshAgentSessions(); });
      writeSidebarDerivedNav(derived);

      await act(async () => {
        root.render(
          <>
            <Sidebar route={{ name: "session", mid: "m1", sid: "s-absent-bot" }} onSearch={() => {}} onNewAgent={() => {}} />
            <Toasts />
          </>,
        );
      });
      await flush(10);

      expect(botButton()?.getAttribute("aria-expanded")).toBe("false");
      act(() => void locateInSidebar(sidebarLocateTarget({ mid: "m1", sid: "s-absent-bot" })));
      await flush(10);

      // Must wait for the fresh list before falling back to Bots.
      expect(getPendingSidebarLocate()).not.toBeNull();
      expect(botButton()?.getAttribute("aria-expanded")).toBe("false");

      // Fresh list arrives without s-absent-bot: now Bots unfolds once and reveals the fallback row.
      sessionsAnswer = [keptSession];
      await act(async () => { await refresh(); });
      await soon(() => expect(botButton()?.getAttribute("aria-expanded")).toBe("true"));
      await soon(() => expect(absentBotRow()).not.toBeNull());
      await soon(() => expect(getPendingSidebarLocate()).toBeNull());
      expect(toastSpy).not.toHaveBeenCalled();

      // Without a Bots row either (classic Sidebar, no filters): waits while snapshot shows, then ends once fresh list arrives.
      if (!derived) {
        reset();
        seedKeptSnapshot();
        sessionsAnswer = null;
        await refreshAssistant();
        seedAgentsDisplay({ show_botmux: true, configured: true });
        await act(async () => {
          root.render(
            <>
              <Sidebar route={{ name: "session", mid: "m1", sid: "s-absent" }} onSearch={() => {}} onNewAgent={() => {}} />
              <Toasts />
            </>,
          );
        });
        await flush(10);
        act(() => void locateInSidebar(sidebarLocateTarget({ mid: "m1", sid: "s-absent" })));
        await flush(10);
        expect(getPendingSidebarLocate()).not.toBeNull();
        sessionsAnswer = [keptSession];
        await act(async () => { await refresh(); });
        await soon(() => expect(getPendingSidebarLocate()).toBeNull());
        expect(toastSpy).not.toHaveBeenCalled();
      }
    } finally {
      toastSpy.mockRestore();
      layout.mockRestore();
      height.mockRestore();
      scrolls.remove();
    }
  });

  it.each([
    ["Sidebar", false],
    ["SidebarDerived / LocalAgentsTab", true],
  ] as const)("%s still ends Locate when the hub becomes unreachable while showing a kept snapshot", async (_label, derived) => {
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://hub.example.com").pathname;
        if (path === "/api/v1/assistant") return json({ machine_id: "m1", main: "c-main", name: "Assistant", conversations: [mainConv] });
        if (path === "/api/v1/agents/display-settings") return json({ show_botmux: true, configured: true });
        return new Promise<Response>(() => {});
      }),
    );

    const soon = (check: () => void) => vi.waitFor(check, { timeout: 4000 });
    const toastSpy = vi.spyOn(atoms, "toast");
    try {
      await refreshAssistant();
      seedAgentsDisplay({ show_botmux: true, configured: true });
      writeSidebarDerivedNav(derived);

      await act(async () => {
        root.render(
          <>
            <Sidebar route={{ name: "session", mid: "m1", sid: "s-fresh" }} onSearch={() => {}} onNewAgent={() => {}} />
            <Toasts />
          </>,
        );
      });
      await flush(10);

      act(() => void locateInSidebar(sidebarLocateTarget({ mid: "m1", sid: "s-fresh" })));
      await flush(10);
      expect(getPendingSidebarLocate()).not.toBeNull();

      // Three failed cold socket attempts transition conn to "offline" and hubUnreachable to true.
      for (let i = 0; i < 3; i++) {
        act(() => {
          connect();
          FakeSocket.last?.onclose?.({ code: 1006, reason: "" });
        });
      }
      await soon(() => expect(host.querySelector("[data-agents-snapshot]")?.getAttribute("data-agents-snapshot")).toBe("offline"));
      await soon(() => expect(getPendingSidebarLocate()).toBeNull());
      expect(toastSpy).not.toHaveBeenCalled();
    } finally {
      toastSpy.mockRestore();
    }
  });

  it.each([
    ["Sidebar", false],
    ["SidebarDerived / LocalAgentsTab", true],
  ] as const)("%s still ends Locate when the fresh complete list read fails with an error", async (_label, derived) => {
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://hub.example.com").pathname;
        if (path === "/api/v1/assistant") return json({ machine_id: "m1", main: "c-main", name: "Assistant", conversations: [mainConv] });
        if (path === "/api/v1/machines") return json({ machines: [machine] });
        if (path === "/api/v1/pins") return json({ sessions: [], spaces: [] });
        if (path === "/api/v1/mutes") return json({ spaces: [], sessions: [], allowed: [] });
        if (path === "/api/v1/interactions") return json({ interactions: [] });
        if (path === "/api/v1/todos") return json({ todos: [] });
        if (path === "/api/v1/agents/display-settings") return json({ show_botmux: true, configured: true });
        if (path === "/api/v1/sessions") return json({ error: "read failed" }, 500);
        return json({});
      }),
    );

    const soon = (check: () => void) => vi.waitFor(check, { timeout: 4000 });
    const toastSpy = vi.spyOn(atoms, "toast");
    try {
      await refreshAssistant();
      seedAgentsDisplay({ show_botmux: true, configured: true });
      // By-state grouping always uses LegacyAgentsBlock even when the hub declares sessions_list.
      setAgentGrouping("state");
      writeSidebarDerivedNav(derived);

      await act(async () => {
        root.render(
          <>
            <Sidebar route={{ name: "session", mid: "m1", sid: "s-fresh" }} onSearch={() => {}} onNewAgent={() => {}} />
            <Toasts />
          </>,
        );
      });
      await flush(10);

      act(() => void locateInSidebar(sidebarLocateTarget({ mid: "m1", sid: "s-fresh" })));
      await flush(10);
      expect(getPendingSidebarLocate()).not.toBeNull();

      // Hub says hello with sessions_list; store.refresh() completes (dropping snapshot), then useFullAgentSessions
      // reads /api/v1/sessions and receives HTTP 500 (listError set while loaded stays false).
      act(() => {
        connect();
        FakeSocket.last?.onopen?.();
        FakeSocket.last?.onmessage?.({ data: JSON.stringify({ type: "hello", features: ["sessions_list"] }) });
      });
      await act(async () => { await refresh(); });
      await soon(() => expect(getPendingSidebarLocate()).toBeNull());
      expect(toastSpy).not.toHaveBeenCalled();
    } finally {
      toastSpy.mockRestore();
    }
  });

  it("LocalAgentsTab directly reports nothing while snapshot waits, nothing when chat is in fresh list, and once on miss or failure", async () => {
    let sessionsAnswer: Session[] | null = null;
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://hub.example.com").pathname;
        if (path === "/api/v1/machines") return json({ machines: [machine] });
        if (path === "/api/v1/agents/display-settings") return json({ show_botmux: true, configured: true });
        if (path === "/api/v1/sessions") {
          if (!sessionsAnswer) return new Promise<Response>(() => {});
          return json({ sessions: sessionsAnswer });
        }
        return json({});
      }),
    );

    seedAgentsDisplay({ show_botmux: true, configured: true });
    const renderTab = (reqId: number, sid: string, report: (id: number, status: "pending" | "present" | "hidden-by-filter" | "missing") => void, hubUnreachable = false) =>
      act(async () => {
        root.render(
          <SidebarLocateContext.Provider
            value={{
              request: { id: reqId, key: `s:m1/${sid}`, session: { machineId: "m1", sessionId: sid } },
              report,
            }}
          >
            <LocalAgentsTab
              reg={() => () => {}}
              hover={() => {}}
              activeKey={`s:m1/${sid}`}
              go={() => () => {}}
              onNewAgent={() => {}}
              localOnly={localOnlyAll}
              hubUnreachable={hubUnreachable}
            />
          </SidebarLocateContext.Provider>,
        );
      });

    // Switch LocalAgentsTab's status filter to "all" so no filter is active.
    const reportFresh = vi.fn();
    await renderTab(101, "s-fresh", reportFresh);
    await flush(6);
    const allTab = host.querySelector<HTMLButtonElement>('[data-filter-key="all"]');
    if (allTab && allTab.getAttribute("aria-checked") !== "true") {
      act(() => allTab.click());
      await flush(6);
    }

    // 1. Chat is in the fresh list only: nothing reported while waiting or after the fresh list arrives.
    expect(reportFresh).not.toHaveBeenCalled();
    sessionsAnswer = [keptSession, freshSession];
    await act(async () => { await refresh(); });
    await flush(8);
    expect(host.querySelector('a[href="/s/m1/s-fresh"]')).not.toBeNull();
    expect(reportFresh).not.toHaveBeenCalled();

    // 2. Chat is in neither kept snapshot nor fresh list: reported once, only after the fresh list arrives.
    reset();
    seedKeptSnapshot();
    sessionsAnswer = null;
    const reportNeither = vi.fn();
    await renderTab(102, "s-absent", reportNeither);
    await flush(8);
    expect(host.querySelector("[data-agents-snapshot]")?.getAttribute("data-agents-snapshot")).toBe("loading");
    expect(reportNeither).not.toHaveBeenCalled();

    sessionsAnswer = [keptSession];
    await act(async () => { await refresh(); });
    await flush(8);
    expect(reportNeither).toHaveBeenCalledTimes(1);
    expect(reportNeither).toHaveBeenCalledWith(102, "missing");

    // 3. Fresh list fails (hubUnreachable while kept snapshot is shown): reported once as missing.
    reset();
    seedKeptSnapshot();
    sessionsAnswer = null;
    const reportFailed = vi.fn();
    await renderTab(103, "s-fresh", reportFailed, false);
    await flush(8);
    expect(reportFailed).not.toHaveBeenCalled();

    await renderTab(103, "s-fresh", reportFailed, true);
    await flush(8);
    expect(reportFailed).toHaveBeenCalledTimes(1);
    expect(reportFailed).toHaveBeenCalledWith(103, "missing");

    // Restore default "working" filter so module state stays clean for other tests.
    const workingTab = host.querySelector<HTMLButtonElement>('[data-filter-key="working"]');
    if (workingTab) {
      act(() => workingTab.click());
      await flush(4);
    }
  });

  it("resolveAgentsLocateMiss waits on snapshot or loading, ends on failure, and reports filter/missing once loaded", () => {
    const base = {
      botmuxExcluded: false,
      machineExcluded: false,
      anyFilter: false,
      inRoster: false,
      loaded: false,
      fromSnapshot: true,
      listFailed: false,
      listPending: false,
    };
    // Kept snapshot still waiting for fresh list: never reports early, with or without filters.
    expect(resolveAgentsLocateMiss(base)).toBeNull();
    expect(resolveAgentsLocateMiss({ ...base, anyFilter: true })).toBeNull();
    // Stale snapshot still drawn while paged chunk loads, even if full list already loaded.
    expect(resolveAgentsLocateMiss({ ...base, loaded: true, fromSnapshot: true })).toBeNull();
    // Non-error loading note (e.g. pending to-dos) waits.
    expect(resolveAgentsLocateMiss({ ...base, loaded: true, fromSnapshot: false, listPending: true })).toBeNull();
    // Fresh list failure ends Locate as missing (or hidden-by-filter if present in the held roster).
    expect(resolveAgentsLocateMiss({ ...base, listFailed: true })).toBe("missing");
    expect(resolveAgentsLocateMiss({ ...base, listFailed: true, anyFilter: true })).toBe("missing");
    expect(resolveAgentsLocateMiss({ ...base, listFailed: true, inRoster: true })).toBe("hidden-by-filter");
    // Fresh list arrived without the row: reports missing or hidden-by-filter.
    expect(resolveAgentsLocateMiss({ ...base, loaded: true, fromSnapshot: false })).toBe("missing");
    expect(resolveAgentsLocateMiss({ ...base, loaded: true, fromSnapshot: false, anyFilter: true })).toBe("hidden-by-filter");
    expect(resolveAgentsLocateMiss({ ...base, loaded: true, fromSnapshot: false, inRoster: true })).toBe("hidden-by-filter");
    // Known immediate exclusions report without waiting.
    expect(resolveAgentsLocateMiss({ ...base, botmuxExcluded: true })).toBe("hidden-by-filter");
    expect(resolveAgentsLocateMiss({ ...base, machineExcluded: true })).toBe("hidden-by-filter");
    expect(resolveAgentsLocateMiss({ ...base, target: { hidden_by_directory: true } })).toBe("missing");
    expect(resolveAgentsLocateMiss({ ...base, target: { archived: true }, anyFilter: true })).toBe("hidden-by-filter");
  });
});

describe("Sidebar locate for omitted bot.home sessions (#42034)", () => {
  let host: HTMLDivElement;
  let root: Root;

  const machine: Machine = { id: "m1", name: "Mac Studio", online: true };
  const mainConv: Session = {
    machine_id: "m1",
    manager: "assistant",
    session_id: "c-main",
    title: "Persona",
    assistant: true,
    cwd: "",
    status: "idle",
    state: "idle",
    updated_at: "2026-12-09T09:00:00Z",
  };
  const botHome: Session = {
    machine_id: "m1",
    session_id: "s-bot-home",
    title: "Release Home",
    cwd: "/bots/release",
    space_kind: "orca",
    space_id: "bots::release",
    space_name: "release",
    status: "working",
    state: "working",
    updated_at: "2026-12-09T09:05:00Z",
    bot: { id: "bot_release", name: "Release bot", home: true },
  };
  const plain: Session = {
    machine_id: "m1",
    session_id: "s-plain",
    title: "Ordinary Agent",
    cwd: "/code/app",
    space_kind: "orca",
    space_id: "app::main",
    space_name: "app",
    status: "working",
    state: "working",
    updated_at: "2026-12-09T09:04:00Z",
  };
  const botRow: AgentSession = {
    id: "bot_release:endpoint",
    source: "bot_release",
    sessionKey: "endpoint",
    accountId: "release",
    provider: "bot",
    title: "Release bot",
    kind: "bot",
    canSend: true,
    unreadCount: 0,
    rankTimeMs: 100,
    bot: { machineId: "m1", sessionId: "s-bot-home", agent: "claude", status: "working" },
  };

  beforeEach(async () => {
    await initI18n("en");
    localStorage.clear();
    localStorage.setItem("sidebar.agents.always_show", "1");
    reset();
    resetAgents();
    resetAgentsDisplay();
    clearSidebarLocate();
    writeSidebarDerivedNav(false);
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const path = new URL(url, "http://hub.invalid").pathname;
      const body = path === "/api/v1/assistant"
        ? { machine_id: "m1", main: "c-main", name: "Assistant", conversations: [mainConv] }
        : path === "/api/v1/machines"
          ? { machines: [machine] }
          : path === "/api/v1/sessions"
            ? { sessions: [botHome, plain] }
            : path === "/api/v1/agents"
              ? { sources: [{ source: "bot_release", enabled: true }] }
              : path === "/api/v1/agents/sessions"
                ? { sessions: [botRow] }
                : path === "/api/v1/agents/display"
                  ? { grouping: "machine", sort: "priority", style: "list" }
                  : {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }));
    upsertSession(mainConv);
    upsertSession(botHome);
    upsertSession(plain);
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    clearSidebarLocate();
    reset();
    resetAgents();
    resetAgentsDisplay();
    writeSidebarDerivedNav(false);
    vi.unstubAllGlobals();
    localStorage.clear();
    await initI18n("zh-Hans");
  });

  it.each([false, true])("routes Locate directly to the Bots row when Bots is folded without opening Agents or switching tabs (derived=%s)", async (derived) => {
    const toastSpy = vi.spyOn(atoms, "toast");
    const scrolls = document.createElement("style");
    scrolls.textContent = "[data-sidebar-scroller] { overflow-y: auto; } .sidebar-group-heading { position: sticky; }";
    document.head.append(scrolls);
    const list = () => host.querySelector<HTMLElement>("[data-sidebar-scroller]")!;
    const botLink = () => host.querySelector<HTMLAnchorElement>('a[href="/s/m1/s-bot-home"]');
    const botHeading = (el: Element) => el.matches("[data-sidebar-group-heading]") && Boolean(el.textContent?.includes(t("sidebar.personal_agents")));
    const botToggle = () => [...host.querySelectorAll<HTMLButtonElement>("[data-sidebar-group-heading] button")]
      .find((b) => b.textContent?.includes(t("sidebar.personal_agents")));
    const soon = async (check: () => void) => {
      let last: unknown;
      for (let i = 0; i < 30; i += 1) {
        try { check(); return; } catch (err) { last = err; }
        await flush();
      }
      throw last;
    };
    const height = vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(42);
    const layout = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this === list()) return new DOMRect(0, 0, 280, 500);
      if (botHeading(this)) return drawnAt(list(), 80, 26, 0);
      if (botLink() && (this === botLink() || this.contains(botLink()!)) && !this.contains(list()) && !this.querySelector("[data-sidebar-group-heading]")) {
        return drawnAt(list(), 110, 42);
      }
      return new DOMRect(0, 0, 280, 500);
    });

    try {
      await refreshAssistant();
      await refreshAgentsDisplay();
      await act(async () => { await refreshAgentSessions(); });
      await act(async () => { await refresh(); });
      writeSidebarDerivedNav(derived);
      localStorage.setItem("fold:personal-agents", "1");
      localStorage.setItem("fold:agents", "1");
      localStorage.setItem("persona.sidebarPrimaryTab", "chats");
      setAgentGrouping("machine");

      await act(async () => {
        root.render(
          <>
            <Sidebar route={{ name: "session", mid: "m1", sid: "s-bot-home" }} onSearch={() => {}} onNewAgent={() => {}} />
            <Toasts />
          </>,
        );
      });
      await flush(10);

      expect(botToggle()?.getAttribute("aria-expanded")).toBe("false");
      // While Bots is folded, no duplicate row exists in Agents either.
      expect(host.querySelectorAll('a[href="/s/m1/s-bot-home"]').length).toBe(0);

      act(() => void list().dispatchEvent(new Event("wheel", { bubbles: true })));
      list().scrollTop = 900;
      await flush();

      act(() => void locateInSidebar(sidebarLocateTarget({ mid: "m1", sid: "s-bot-home" })));
      await soon(() => expect(botToggle()?.getAttribute("aria-expanded")).toBe("true"));
      await soon(() => expect(host.querySelectorAll('a[href="/s/m1/s-bot-home"]').length).toBe(1));
      await soon(() => expect(getPendingSidebarLocate()).toBeNull());
      expect(toastSpy).not.toHaveBeenCalled();
      expect(localStorage.getItem("fold:personal-agents")).toBe("1");
      if (!derived) {
        const agentsBtn = [...host.querySelectorAll<HTMLButtonElement>("[data-sidebar-agents] button")]
          .find((b) => b.textContent?.trim() === "Agents");
        expect(agentsBtn?.getAttribute("aria-expanded")).toBe("false");
      } else {
        expect(localStorage.getItem("persona.sidebarPrimaryTab")).toBe("chats");
      }
    } finally {
      toastSpy.mockRestore();
      layout.mockRestore();
      height.mockRestore();
      scrolls.remove();
    }
  });
});
