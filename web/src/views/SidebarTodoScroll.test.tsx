// @vitest-environment jsdom
// End-to-end sidebar todo/task scroll regression tests:
// - Clicking todo/task entries in the sidebar keeps the sidebar scroll position across split hubs,
//   legacy hubs, slow (>2s) Personal To-dos redirects, and the DerivedChatsPopover.
// - Split /todos transit routes keep the active key on "tasks" (no highlight flicker).
// - Direct navigation (links, notifications, ⌘K), Locate in sidebar, fallback Agent rows, and
//   Labs "Keep the sidebar in place" keep their existing reveal/scroll behavior.
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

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

import { connectModuleHub, registerModule, resetModulesForTest } from "../core/module-host";
import type { DispatchedTaskItem, DispatchedTasksModel } from "../lib/agent-task-view";
import { sidebarKeepPlace, SIDEBAR_KEEP_PLACE_KEY } from "../lib/labs";
import { resetManagerChoice } from "../lib/manager-choice";
import { currentRoster, onRoster, resetRoster, setRoster } from "../lib/managers";
import { resetNavHistory } from "../lib/nav-stack";
import { navigate, useRoute } from "../lib/router";
import { clearSidebarLocate, holdSidebarScroll, locateInSidebar, openSidebarTodoRoute, type SidebarLocateRequest } from "../lib/sidebar-api";
import { SidebarLocateContext } from "../lib/sidebar-locate";
import { getState, reset, subscribe } from "../lib/store";
import { openTodoFromTag, type Todo } from "../lib/todos";
import type { Session } from "../lib/types";
import { DispatchedTasksPanel } from "./agents/DispatchedTasksPanel";
import { DerivedChatsPopover } from "./assistant/DerivedChatsPopover";
import { useActiveKey, useSidebarGlide } from "./SidebarParts";
import { preloadTodosSplitGate, TodosSplitGate } from "./TodosSplitGate";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock("../lib/use-child-sessions", () => ({
  useChildSessions: () => ({ rows: [] }),
}));

beforeAll(async () => {
  await Promise.all([preloadTodosSplitGate(), import("./TodosLinkPages")]);
}, 60_000);

const SPLIT_MANAGER = {
  id: "current",
  name: "Current",
  online: true,
  tasks_contracts_v1: true,
  module_features: ["modules", "module.personal-todos"],
};
const LEGACY_MANAGER = { id: "older", name: "Older", online: true };

const ROW_TOPS: Record<string, number> = {
  tasks: 20,
  todos: 20,
  "personal-todos": 56,
  persona: 92,
  "s:mac/agent-1": 800,
};

let host: HTMLDivElement;
let popoverAnchor: HTMLButtonElement;
let root: Root;
let frames: FrameRequestCallback[];
let seenActiveKeys: string[];
let locateState: SidebarLocateRequest | null;
let rerenderLocate: (() => void) | null;
const origOffsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight")!;

const todoItem = (id: string, title: string, manager?: string): Todo => ({
  id,
  title,
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
  ...(manager ? { manager } : {}),
});

const dispatchedRow = (key: string, title: string, todo?: Todo, bucket: DispatchedTaskItem["bucket"] = "active"): DispatchedTaskItem => ({
  key,
  title,
  todo,
  bucket,
  sessions: todo ? [] : [{
    machine_id: "mac",
    session_id: "agent-1",
    title: "Fallback agent",
    cwd: "/work",
    status: "idle",
    state: "idle",
    updated_at: "2026-12-01T00:00:00Z",
  }],
  needs: 0,
  working: 0,
  total: todo ? 0 : 1,
  latestMs: 1,
  isFallback: !todo,
});

function buildModel(): DispatchedTasksModel {
  const done: DispatchedTaskItem[] = Array.from({ length: 22 }, (_, idx) =>
    dispatchedRow(`done-${idx}`, `Done task ${idx}`, todoItem(`todo-done-${idx}`, `Done task ${idx}`, "current"), "done"),
  );
  return {
    active: [
      dispatchedRow("task-b", "Inspect cache stats", todoItem("todo-b", "Inspect cache stats", "current")),
      dispatchedRow("task-personal", "Buy groceries", todoItem("todo-personal", "Buy groceries", "current")),
      dispatchedRow("fallback-agent", "Other dispatched", undefined),
    ],
    queued: [],
    done,
    activeBadgeCount: 0,
    localSessions: [],
    localActiveCount: 0,
    dispatchedKeys: new Set<string>(),
  };
}

function Harness({
  legacy = false,
  showPopover = false,
}: {
  legacy?: boolean;
  showPopover?: boolean;
}) {
  const route = useRoute();
  const activeKey = useActiveKey(route);
  seenActiveKeys.push(activeKey);
  const locateCtx = {
    request: locateState,
    report: () => {},
  };
  const { nav, reg } = useSidebarGlide(activeKey, {
    request: locateState,
    opening: false,
    onSettled: () => {
      locateState = null;
      clearSidebarLocate();
    },
  });
  const model = buildModel();
  const conv: Session = {
    machine_id: "mac",
    manager: "current",
    session_id: "conv-1",
    title: "Daily planning",
    assistant: true,
    cwd: "",
    status: "idle",
    state: "idle",
    updated_at: "2026-12-01T00:00:00Z",
  };
  const popoverTodo = todoItem("todo-b", "Inspect cache stats", "current");

  return (
    <SidebarLocateContext.Provider value={locateCtx}>
      <div ref={nav} data-sidebar-root data-list style={{ overflowY: "auto" }}>
        {legacy ? (
          <a ref={reg("todos")} data-row="todos" href="/todos">To-dos</a>
        ) : (
          <>
            <a ref={reg("tasks")} data-row="tasks" href="/tasks">Tasks</a>
            <a ref={reg("personal-todos")} data-row="personal-todos" href="/personal-todos">Personal To-dos</a>
          </>
        )}
        <a ref={reg("persona")} data-row="persona" href="/">Persona</a>
        <a ref={reg("s:mac/agent-1")} data-row="s:mac/agent-1" href="/s/mac/agent-1">Agent 1</a>
        <button
          type="button"
          data-open-from-tag
          onClick={() => openTodoFromTag(legacy ? "todo-legacy" : "todo-b", navigate)}
        >
          Open from tag
        </button>
        <button
          type="button"
          data-open-direct-task
          onClick={() => openSidebarTodoRoute({ name: "tasks", id: "todo-b", manager: "current" }, navigate)}
        >
          Open direct task
        </button>
        <DispatchedTasksPanel model={model} activeKey={activeKey} />
      </div>
      {showPopover && (
        <DerivedChatsPopover
          open
          onClose={() => {}}
          anchor={popoverAnchor}
          target={{ kind: "task", key: "task-b", title: "Inspect cache stats", todo: popoverTodo, sessions: [] }}
          conversations={[conv]}
          activeKey={activeKey}
        />
      )}
      <Suspense fallback={<p>Loading</p>}>
        {route.name === "todos" ? <TodosSplitGate route={route} /> : <p data-route-name={route.name}>{location.pathname}</p>}
      </Suspense>
    </SidebarLocateContext.Provider>
  );
}

const listEl = () => host.querySelector<HTMLElement>("[data-list]")!;
const scrollTop = () => listEl().scrollTop;

async function flushPaint(rounds = 4) {
  for (let i = 0; i < rounds; i++) {
    await act(async () => {
      await vi.dynamicImportSettled();
      const pending = frames.splice(0);
      for (const cb of pending) cb(0);
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
  }
}

async function scrollListByUser(to: number) {
  await act(async () => {
    const el = listEl();
    el.dispatchEvent(new Event("wheel", { bubbles: true }));
    el.scrollTop = to;
  });
  await flushPaint(2);
}

async function mountApp(path: string, opts: { legacy?: boolean; showPopover?: boolean } = {}) {
  history.replaceState(null, "", path);
  resetNavHistory();
  seenActiveKeys = [];
  if (opts.legacy) {
    setRoster({ default: LEGACY_MANAGER.id, managers: [LEGACY_MANAGER] });
  } else {
    setRoster({ default: SPLIT_MANAGER.id, managers: [SPLIT_MANAGER] });
    connectModuleHub(() => ({ ...getState(), features: ["modules", "tasks_contracts_v1"] }), subscribe, {
      read: () => SPLIT_MANAGER.module_features,
      subscribe: onRoster,
    });
    registerModule({
      id: "personal-todos",
      feature: "module.personal-todos",
      title: () => "Personal To-dos",
      description: () => "",
      routes: [{ base: "personal-todos", managerScoped: true, title: () => "Personal To-dos" }],
      navItems: [{ key: "personal-todos", path: "/personal-todos", icon: "todo", label: () => "Personal To-dos", after: "tasks" }],
      load: async () => ({}),
    });
  }
  rerenderLocate = () => {
    root.render(<Harness legacy={opts.legacy} showPopover={opts.showPopover} />);
  };
  await act(async () => {
    rerenderLocate!();
  });
  // Emulate real browser scrollTop clamping [0, maxScroll] on the jsdom list box.
  const list = listEl();
  let top = 0;
  Object.defineProperty(list, "scrollTop", {
    configurable: true,
    get: () => top,
    set: (v: number) => { top = Math.max(0, Math.min(1200, v)); },
  });
  await flushPaint();
}

beforeEach(() => {
  localStorage.clear();
  frames = [];
  seenActiveKeys = [];
  locateState = null;
  rerenderLocate = null;
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => frames.push(cb));
  vi.stubGlobal("cancelAnimationFrame", () => {});
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", { configurable: true, get: () => 32 });
  host = document.createElement("div");
  popoverAnchor = document.createElement("button");
  document.body.append(host, popoverAnchor);
  root = createRoot(host);
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    const row = this.dataset.row;
    if (row && row in ROW_TOPS) {
      return new DOMRect(0, ROW_TOPS[row]! - (host.querySelector("[data-list]")?.scrollTop ?? 0), 260, 32);
    }
    if (this.hasAttribute("data-list") || this.hasAttribute("data-sidebar-root")) {
      return new DOMRect(0, 0, 260, 300);
    }
    return new DOMRect(0, 120, 260, 32);
  });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  popoverAnchor.remove();
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", origOffsetHeight);
  holdSidebarScroll("", 0);
  clearSidebarLocate();
  resetModulesForTest();
  resetRoster();
  resetManagerChoice();
  resetNavHistory();
  reset();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function stubHubFetch(options: {
  personalItem?: (id: string) => Promise<Response> | Response;
  legacyTodo?: (id: string) => Response;
} = {}) {
  const fetcher = vi.fn((input: RequestInfo | URL) => {
    const url = String(input);
    if (url === "/api/v1/managers") {
      return Promise.resolve(Response.json(currentRoster() ?? { default: SPLIT_MANAGER.id, managers: [SPLIT_MANAGER] }));
    }
    if (url.includes("/api/v1/modules/personal-todos/items/")) {
      const id = decodeURIComponent(url.split("/items/")[1]!.split("?")[0]!);
      if (options.personalItem) return Promise.resolve(options.personalItem(id));
      return Promise.resolve(new Response(JSON.stringify({ code: "not_found" }), { status: 404 }));
    }
    if (url === "/api/v1/tasks/revision") {
      return Promise.resolve(Response.json({ code: "tasks_contracts_unavailable" }, { status: 409 }));
    }
    if (url.startsWith("/api/v1/todos/")) {
      const id = decodeURIComponent(url.split("/todos/")[1]!.split("?")[0]!);
      return Promise.resolve(options.legacyTodo ? options.legacyTodo(id) : Response.json({ todo: { id, title: "Legacy item" } }));
    }
    return Promise.resolve(Response.json({}));
  });
  vi.stubGlobal("fetch", fetcher);
  return fetcher;
}

describe("sidebar todo/task clicks keep scroll position", () => {
  it("keeps scrollTop and active key stable when clicking a Dispatched task from /tasks/<id> without highlight flicker", async () => {
    stubHubFetch();
    await mountApp("/tasks/todo-a");
    await scrollListByUser(320);
    seenActiveKeys = [];

    const row = host.querySelector<HTMLAnchorElement>('[data-task-row="task-b"]')!;
    await act(async () => { row.click(); });
    await flushPaint();

    expect(location.pathname).toBe("/tasks/todo-b");
    expect(scrollTop()).toBe(320);
    expect(new Set(seenActiveKeys)).toEqual(new Set(["tasks"]));
  });

  it("keeps scrollTop when opening a Dispatched task or View all from the main conversation", async () => {
    stubHubFetch();
    await mountApp("/");
    await scrollListByUser(320);

    const row = host.querySelector<HTMLAnchorElement>('[data-task-row="task-b"]')!;
    await act(async () => { row.click(); });
    await flushPaint();

    expect(location.pathname).toBe("/tasks/todo-b");
    expect(scrollTop()).toBe(320);

    // Switch to Done tab (>20 items) and click "View all".
    const doneTab = host.querySelector<HTMLButtonElement>('[data-task-status-tab="done"]')!;
    await act(async () => { doneTab.click(); });
    await scrollListByUser(420);

    const viewAll = host.querySelector<HTMLAnchorElement>('a[href="/todos"]')!;
    await act(async () => { viewAll.click(); });
    await flushPaint();

    expect(location.pathname).toBe("/tasks");
    expect(scrollTop()).toBe(420);
  });

  it("keeps scrollTop across a Personal To-do redirect that takes longer than the 2s hold window", async () => {
    let resolvePersonal!: (res: Response) => void;
    let fakeNow = 100_000;
    vi.spyOn(Date, "now").mockImplementation(() => fakeNow);

    stubHubFetch({
      personalItem: (id) => id === "todo-personal"
        ? new Promise<Response>((resolve) => { resolvePersonal = resolve; })
        : new Response(JSON.stringify({ code: "not_found" }), { status: 404 }),
    });

    await mountApp("/");
    await scrollListByUser(320);

    const row = host.querySelector<HTMLAnchorElement>('[data-task-row="task-personal"]')!;
    await act(async () => { row.click(); });
    await flushPaint();
    expect(location.pathname).toBe("/todos");
    expect(scrollTop()).toBe(320);

    // Exceed the 2s hold TTL before the server confirms the item is a Personal To-do.
    fakeNow += 3_500;
    await act(async () => {
      resolvePersonal(Response.json({ item: { id: "todo-personal", schedule_only: false } }));
    });
    await flushPaint();

    expect(location.pathname).toBe("/personal-todos/items/todo-personal");
    expect(scrollTop()).toBe(320);
  });

  it("keeps scrollTop on a legacy hub without task split when opening a todo via openTodoFromTag", async () => {
    stubHubFetch();
    await mountApp("/", { legacy: true });
    await scrollListByUser(320);

    const trigger = host.querySelector<HTMLButtonElement>("[data-open-from-tag]")!;
    await act(async () => { trigger.click(); });
    await flushPaint();

    expect(location.pathname + location.search).toBe("/todos?id=todo-legacy");
    expect(scrollTop()).toBe(320);
  });

  it("keeps scrollTop when clicking the todo footer in DerivedChatsPopover", async () => {
    stubHubFetch();
    await mountApp("/", { showPopover: true });
    await scrollListByUser(320);

    const footer = document.body.querySelector<HTMLAnchorElement>('[data-derived-chats] a[href*="/todos?id=todo-b"]')!;
    expect(footer).not.toBeNull();
    await act(async () => { footer.click(); });
    await flushPaint();

    expect(location.pathname).toBe("/tasks/todo-b");
    expect(scrollTop()).toBe(320);
  });
});

describe("non-regressions: direct navigation, Locate, Agent rows, and Labs keep-place", () => {
  it("still scrolls the Tasks or Personal To-dos nav row into view on direct navigate (links, notifications, ⌘K)", async () => {
    stubHubFetch({
      personalItem: (id) => id === "todo-personal"
        ? Response.json({ item: { id, schedule_only: false } })
        : new Response(JSON.stringify({ code: "not_found" }), { status: 404 }),
    });

    await mountApp("/");
    await scrollListByUser(320);

    await act(async () => { navigate({ name: "todos", id: "todo-b", manager: "current" }); });
    await flushPaint();
    expect(location.pathname).toBe("/tasks/todo-b");
    expect(scrollTop()).toBe(0);

    // Direct navigation to a Personal To-do also reveals Personal To-dos.
    await act(async () => { navigate("/"); });
    await flushPaint();
    await scrollListByUser(320);

    await act(async () => { navigate({ name: "todos", id: "todo-personal", manager: "current" }); });
    await flushPaint();
    expect(location.pathname).toBe("/personal-todos/items/todo-personal");
    expect(scrollTop()).toBe(0);
  });

  it("does not leak a pending sidebar redirect hold onto a later direct navigation after leaving /todos", async () => {
    let firstDeferred = true;
    stubHubFetch({
      personalItem: (id) => {
        if (id === "todo-personal" && firstDeferred) {
          firstDeferred = false;
          return new Promise<Response>(() => {});
        }
        return Response.json({ item: { id, schedule_only: false } });
      },
    });

    await mountApp("/");
    await scrollListByUser(320);

    // Start a sidebar todo click whose redirect stays pending, then navigate away immediately.
    await act(async () => { host.querySelector<HTMLAnchorElement>('[data-task-row="task-personal"]')!.click(); });
    await flushPaint(2);
    await act(async () => { navigate("/overview"); });
    await flushPaint(2);

    // A later direct open of the same /todos link must still reveal Personal To-dos.
    await scrollListByUser(320);
    await act(async () => { navigate({ name: "todos", id: "todo-personal", manager: "current" }); });
    await flushPaint();
    expect(location.pathname).toBe("/personal-todos/items/todo-personal");
    expect(scrollTop()).toBe(0);
  });

  it("clears the carried hold as soon as a direct navigation starts after a sidebar redirect completes", async () => {
    let resolvePersonal!: (res: Response) => void;
    let fakeNow = 200_000;
    vi.spyOn(Date, "now").mockImplementation(() => fakeNow);

    stubHubFetch({
      personalItem: (id) => id === "todo-personal"
        ? new Promise<Response>((resolve) => { resolvePersonal = resolve; })
        : new Response(JSON.stringify({ code: "not_found" }), { status: 404 }),
    });

    await mountApp("/");
    await scrollListByUser(320);

    // 1. Sidebar click redirects /todos -> /tasks/todo-b; scroll stays put.
    await act(async () => { host.querySelector<HTMLAnchorElement>('[data-task-row="task-b"]')!.click(); });
    await flushPaint();
    expect(location.pathname).toBe("/tasks/todo-b");
    expect(scrollTop()).toBe(320);

    // Within the 2s TTL, an unrelated direct/⌘K navigation to Personal To-dos must reveal its row.
    fakeNow += 100;
    await act(async () => { navigate("/personal-todos"); });
    await flushPaint();
    expect(location.pathname).toBe("/personal-todos");
    expect(scrollTop()).toBe(0);

    // 2. Slow (>2s) sidebar click redirects /todos -> /personal-todos/items/todo-personal; scroll stays put.
    await act(async () => { navigate("/"); });
    await flushPaint();
    await scrollListByUser(320);

    await act(async () => { host.querySelector<HTMLAnchorElement>('[data-task-row="task-personal"]')!.click(); });
    await flushPaint();
    fakeNow += 3_500;
    await act(async () => {
      resolvePersonal(Response.json({ item: { id: "todo-personal", schedule_only: false } }));
    });
    await flushPaint();
    expect(location.pathname).toBe("/personal-todos/items/todo-personal");
    expect(scrollTop()).toBe(320);

    // Immediately afterward (within 2s of carry), direct/⌘K navigation to Tasks must reveal Tasks.
    fakeNow += 100;
    await act(async () => { navigate("/tasks"); });
    await flushPaint();
    expect(location.pathname).toBe("/tasks");
    expect(scrollTop()).toBe(0);
  });

  it("binds a direct sidebar tasks hold to its entry and clears it on any subsequent direct navigation", async () => {
    let fakeNow = 300_000;
    vi.spyOn(Date, "now").mockImplementation(() => fakeNow);
    stubHubFetch();

    await mountApp("/");
    await scrollListByUser(320);

    // Direct open of /tasks/todo-b from sidebar holds scroll.
    await act(async () => { host.querySelector<HTMLButtonElement>("[data-open-direct-task]")!.click(); });
    await flushPaint();
    expect(location.pathname).toBe("/tasks/todo-b");
    expect(scrollTop()).toBe(320);

    // Within 2s, navigating directly to Personal To-dos must clear the hold and reveal its row.
    fakeNow += 100;
    await act(async () => { navigate("/personal-todos"); });
    await flushPaint();
    expect(location.pathname).toBe("/personal-todos");
    expect(scrollTop()).toBe(0);

    // Same when leaving a direct tasks open to another page and immediately opening Tasks via ⌘K/direct link.
    await act(async () => { navigate("/"); });
    await flushPaint();
    await scrollListByUser(320);
    await act(async () => { host.querySelector<HTMLButtonElement>("[data-open-direct-task]")!.click(); });
    await flushPaint();
    expect(scrollTop()).toBe(320);

    fakeNow += 100;
    await act(async () => { navigate("/overview"); });
    await flushPaint();
    await scrollListByUser(320);
    fakeNow += 100;
    await act(async () => { navigate("/tasks"); });
    await flushPaint();
    expect(location.pathname).toBe("/tasks");
    expect(scrollTop()).toBe(0);
  });

  it("still scrolls on Locate in sidebar and on clicking a fallback Agent row in DispatchedTasksPanel", async () => {
    stubHubFetch();
    await mountApp("/");
    await scrollListByUser(320);

    // Click a sidebar task first, then immediately run Locate on an Agent row far below.
    await act(async () => { host.querySelector<HTMLAnchorElement>('[data-task-row="task-b"]')!.click(); });
    await flushPaint();
    expect(scrollTop()).toBe(320);

    await act(async () => {
      locateState = locateInSidebar({ key: "s:mac/agent-1" });
      rerenderLocate!();
    });
    await flushPaint();
    expect(scrollTop()).toBeGreaterThan(320);

    // Reset back to top and click the fallback Agent row (no item.todo): it still scrolls Agent 1 into view.
    await act(async () => { navigate("/"); });
    await flushPaint();
    await scrollListByUser(0);
    await act(async () => { host.querySelector<HTMLAnchorElement>('[data-task-row="fallback-agent"]')!.click(); });
    await flushPaint();
    expect(location.pathname).toBe("/s/mac/agent-1");
    expect(scrollTop()).toBeGreaterThan(0);
  });

  it("leaves Labs 'Keep the sidebar in place' default and toggle behavior unchanged", () => {
    expect(sidebarKeepPlace()).toBe(false);
    localStorage.setItem(SIDEBAR_KEEP_PLACE_KEY, "1");
    expect(sidebarKeepPlace()).toBe(true);
    localStorage.setItem(SIDEBAR_KEEP_PLACE_KEY, "0");
    expect(sidebarKeepPlace()).toBe(false);
  });
});
