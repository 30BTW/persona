// @vitest-environment jsdom
import { act } from "react";
import { writeSidebarDerivedNav } from "../lib/labs";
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

import { resetDirectionNames } from "../lib/direction-names";
import { resetDirectionTree, type DirectionTree } from "../lib/direction-tree";
import { resetSidebarRowDisplay } from "../lib/sidebar-display";
import { refresh, reset } from "../lib/store";
import type { Session } from "../lib/types";
import { Sidebar } from "./shell/navigation/Sidebar";
import { SidebarDirectionsSection } from "./SidebarDirections";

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

const DIR_IDS = ["dir-1", "dir-2", "dir-3", "dir-4", "dir-5", "dir-6"] as const;

function makeDataTransfer() {
  const data = new Map<string, string>();
  return {
    effectAllowed: "all",
    dropEffect: "none",
    setData: (type: string, val: string) => { data.set(type, val); },
    getData: (type: string) => data.get(type) ?? "",
    types: [] as string[],
  };
}

function dragEvent(type: string, opts: { clientY?: number; dataTransfer?: ReturnType<typeof makeDataTransfer> } = {}) {
  const ev = new Event(type, { bubbles: true, cancelable: true }) as DragEvent;
  Object.defineProperty(ev, "clientY", { value: opts.clientY ?? 0 });
  Object.defineProperty(ev, "dataTransfer", { value: opts.dataTransfer ?? makeDataTransfer() });
  return ev;
}

function mockBox(el: HTMLElement, top: number, height: number) {
  vi.spyOn(el, "getBoundingClientRect").mockReturnValue({
    top,
    bottom: top + height,
    height,
    left: 0,
    right: 220,
    width: 220,
    x: 0,
    y: top,
    toJSON: () => ({}),
  });
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  localStorage.clear();
  writeSidebarDerivedNav(false);
  screen.narrow = false;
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
  resetSidebarRowDisplay();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("SidebarDirectionsSection whole-section folding", () => {
  const entries = [
    { id: "dir-1", conversation: conversation("dir-1", "Alpha") },
    { id: "dir-2", conversation: conversation("dir-2", "Beta") },
    { id: "dir-3", conversation: conversation("dir-3", "Gamma") },
    { id: "dir-4", conversation: conversation("dir-4", "Delta") },
    { id: "dir-5", conversation: conversation("dir-5", "Epsilon", { state: "unread", status: "done" }) },
    { id: "dir-6", conversation: conversation("dir-6", "Zeta") },
  ];

  const tree: DirectionTree = {
    directions: [
      { id: "dir-1", name: "Alpha", counts: { working: 1, needs_you: 0, stuck: 0, review: 0 }, running: true, tasks: [] },
      { id: "dir-2", name: "Beta", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
      { id: "dir-3", name: "Gamma", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
      { id: "dir-4", name: "Delta", counts: { working: 1, needs_you: 2, stuck: 0, review: 0 }, running: true, tasks: [] },
      { id: "dir-5", name: "Epsilon", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
      { id: "dir-6", name: "Zeta", counts: { working: 1, needs_you: 0, stuck: 0, review: 0 }, running: true, tasks: [] },
    ],
  };

  function renderSection(opts: {
    activeId?: string;
    onReorder?: (order: string[]) => void;
  } = {}) {
    act(() => {
      root.render(
        <SidebarDirectionsSection
          directions={entries}
          nameOf={(d) => d.conversation?.title ?? d.id}
          renderRow={(d) => (leading) => (
            <div className="flex items-center">
              {leading}
              <a href={`/persona/${d.id}`} draggable={false} onClick={(e) => e.preventDefault()}>
                {d.conversation?.title}
              </a>
            </div>
          )}
          reg={() => () => {}}
          hover={() => {}}
          go={() => (e) => e.preventDefault()}
          directionTree={tree}
          agentSessions={[]}
          activeId={opts.activeId}
          onReorder={opts.onReorder}
        />,
      );
    });
  }

  const sectionToggle = () =>
    host.querySelector<HTMLButtonElement>('[data-directions-section] [role="heading"] button')!;
  const visibleDirectionIds = () =>
    [...host.querySelectorAll<HTMLElement>("[data-direction]")].map((el) => el.dataset.direction);
  const rowsContainer = () =>
    host.querySelector<HTMLElement>("[data-directions-section] [data-conv-rows]")!;

  it("renders expanded with all directions and ignores legacy directions-max-visible localStorage", () => {
    localStorage.setItem("persona.sidebar-directions-max-visible", "2");
    renderSection();
    expect(sectionToggle().getAttribute("aria-expanded")).toBe("true");
    expect(rowsContainer().hasAttribute("inert")).toBe(false);
    expect(visibleDirectionIds()).toEqual([...DIR_IDS]);
    expect(host.querySelector("[data-directions-overflow-toggle]")).toBeNull();
    expect(host.querySelector('[data-directions-section] [data-conv-heading] [data-testid="state-tally"]')).toBeNull();
    expect(localStorage.getItem("fold:directions")).toBeNull();
  });

  it("collapses and expands the whole section, persists fold state, sets inert, and shows compact status tally when folded", () => {
    renderSection();
    act(() => { sectionToggle().click(); });
    expect(sectionToggle().getAttribute("aria-expanded")).toBe("false");
    expect(rowsContainer().hasAttribute("inert")).toBe(true);
    expect(localStorage.getItem("fold:directions")).toBe("1");

    // Header tally summarizes dir-4 (needs_you), dir-1 + dir-6 (working), dir-5 (unread).
    const headerTally = host.querySelector<HTMLElement>('[data-directions-section] [data-conv-heading] [data-testid="state-tally"]')!;
    expect(headerTally).not.toBeNull();
    expect(headerTally.querySelector('[data-state="needs_you"]')?.textContent).toBe("1");
    expect(headerTally.querySelector('[data-state="working"]')?.textContent).toBe("2");
    expect(headerTally.querySelector('[data-state="unread"]')?.textContent).toBe("1");

    // Remount preserves persisted collapsed state without mounting folded rows.
    act(() => root.unmount());
    root = createRoot(host);
    renderSection();
    expect(sectionToggle().getAttribute("aria-expanded")).toBe("false");
    expect(rowsContainer()).toBeNull();
    expect(visibleDirectionIds()).toEqual([]);
    expect(host.querySelector('[data-directions-section] [data-conv-heading] [data-testid="state-tally"]')).not.toBeNull();

    // Expanding mounts rows without inert, hides header tally, and stores expanded choice.
    act(() => { sectionToggle().click(); });
    expect(sectionToggle().getAttribute("aria-expanded")).toBe("true");
    expect(rowsContainer().hasAttribute("inert")).toBe(false);
    expect(visibleDirectionIds()).toEqual([...DIR_IDS]);
    expect(localStorage.getItem("fold:directions")).toBe("0");
    expect(host.querySelector('[data-directions-section] [data-conv-heading] [data-testid="state-tally"]')).toBeNull();
  });

  it("temporarily unfolds a persisted collapsed section when navigating to a direction without overwriting saved fold", () => {
    localStorage.setItem("fold:directions", "1");
    renderSection();
    expect(sectionToggle().getAttribute("aria-expanded")).toBe("false");

    renderSection({ activeId: "dir-2" });
    expect(sectionToggle().getAttribute("aria-expanded")).toBe("true");
    expect(rowsContainer().hasAttribute("inert")).toBe(false);
    expect(localStorage.getItem("fold:directions")).toBe("1");
  });

  it("preserves full direction order during drag-and-drop reorder", () => {
    const onReorder = vi.fn();
    renderSection({ onReorder });

    const handle1 = host.querySelector<HTMLElement>('[data-direction-drag-handle="dir-1"]')!;
    const item3 = host.querySelector<HTMLElement>('[data-direction-drag-item="dir-3"]')!;
    mockBox(item3, 80, 40);
    const dt1 = makeDataTransfer();
    act(() => { handle1.dispatchEvent(dragEvent("dragstart", { dataTransfer: dt1 })); });
    act(() => { item3.dispatchEvent(dragEvent("dragover", { clientY: 112, dataTransfer: dt1 })); });
    act(() => { item3.dispatchEvent(dragEvent("drop", { clientY: 112, dataTransfer: dt1 })); });
    expect(onReorder).toHaveBeenLastCalledWith(["dir-2", "dir-3", "dir-1", "dir-4", "dir-5", "dir-6"]);

    const handle6 = host.querySelector<HTMLElement>('[data-direction-drag-handle="dir-6"]')!;
    const item1 = host.querySelector<HTMLElement>('[data-direction-drag-item="dir-1"]')!;
    mockBox(item1, 0, 40);
    const dt2 = makeDataTransfer();
    act(() => { handle6.dispatchEvent(dragEvent("dragstart", { dataTransfer: dt2 })); });
    act(() => { item1.dispatchEvent(dragEvent("dragover", { clientY: 8, dataTransfer: dt2 })); });
    act(() => { item1.dispatchEvent(dragEvent("drop", { clientY: 8, dataTransfer: dt2 })); });
    expect(onReorder).toHaveBeenLastCalledWith(["dir-6", "dir-1", "dir-2", "dir-3", "dir-4", "dir-5"]);
  });

  it("omits the retired directions max-visible item from SidebarRowDisplayMenu", async () => {
    localStorage.setItem("persona.sidebar-directions-max-visible", "3");
    const convs = [
      conversation("main", "Persona"),
      ...DIR_IDS.map((id, i) => conversation(id, `Direction ${i + 1}`)),
    ];
    const dirTree: DirectionTree = {
      directions: DIR_IDS.map((id, i) => ({
        id,
        name: `Direction ${i + 1}`,
        counts: { working: 0, needs_you: 0, stuck: 0, review: 0 },
        running: false,
        tasks: [],
      })),
    };
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const path = new URL(url, "http://x").pathname;
      const body = path === "/api/v1/assistant"
        ? { machine_id: "hub", main: "main", leaders: [...DIR_IDS], conversations: convs }
        : path === "/api/v1/assistant/directions/tree" ? dirTree
        : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }] } : {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }));

    await act(() => refresh());
    act(() => {
      root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();

    expect(host.querySelectorAll("[data-direction]")).toHaveLength(6);
    expect(host.querySelector("[data-directions-overflow-toggle]")).toBeNull();

    const trigger = host.querySelector<HTMLButtonElement>("[data-sidebar-row-display-btn]")!;
    act(() => { trigger.click(); });
    await act(() => vi.dynamicImportSettled());
    await flush();

    const menuItems = [...document.body.querySelectorAll<HTMLButtonElement>('[role="menu"] [role="menuitem"]')];
    expect(menuItems.some((b) => b.dataset.menuKey === "directions-max-visible")).toBe(false);
    expect(menuItems.some((b) => b.textContent?.includes("方向显示数量") || b.textContent?.includes("Directions visible"))).toBe(false);
  });
});
