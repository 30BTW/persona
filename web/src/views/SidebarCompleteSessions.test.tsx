// @vitest-environment jsdom
import { act, StrictMode, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Route } from "../lib/router";
import type { Session } from "../lib/types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

class Socket {
  static OPEN = 1;
  static latest: Socket;
  readyState = 1;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  constructor() { Socket.latest = this; }
  send() {}
  close() { this.readyState = 3; }
  push(msg: object) { this.onmessage?.({ data: JSON.stringify(msg) }); }
}

const row = (session_id: string, title: string): Session => ({
  machine_id: "computer", session_id, title, cwd: "/work", status: "working", state: "working", space_id: "example",
});
const summary = row("first", "First page Agent");
const tail = row("tail", "Beyond the first page");
const baseline = "?summary=0&limit=200";
const cursor = `${baseline}&cursor=next`;
const main: Route = { name: "persona" };
const overview: Route = { name: "home" };
const agents: Route = { name: "agent-list" };
const noop = () => {};
let host: HTMLDivElement;
let root: Root;
let reads: string[];
let store: typeof import("../lib/store");
let gate: typeof import("../lib/first-screen-gate");
let sidebar: typeof import("./Sidebar");
let i18n: typeof import("../i18n");
let answerTail: (() => void) | undefined;
let tailPending: Promise<void> | undefined;

const flush = async () => { await act(async () => { await vi.dynamicImportSettled(); }); };
const advance = async (ms: number) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
const sendHello = (features = ["sessions_list", "sessions_lookup"]) =>
  Socket.latest.push({ type: "hello", features });

async function mount(children: ReactNode) {
  await act(async () => root.render(<StrictMode>{children}</StrictMode>));
  await flush();
}

function sidebarAt(route = main) {
  return <sidebar.Sidebar route={route} onSearch={noop} onNewAgent={noop} />;
}

async function mountSidebar(route = main) {
  gate.openFirstScreenGateForRoute(route);
  await mount(sidebarAt(route));
}

async function hello(features?: string[]) {
  await act(async () => sendHello(features));
  await flush();
}

async function reconnect(features: string[]) {
  await act(async () => {
    store.connect();
    Socket.latest.onopen?.();
    sendHello(features);
  });
  await flush();
}

function hub({ several = false, pinned = false, mainItems }: { several?: boolean; pinned?: boolean; mainItems?: Promise<void> } = {}) {
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, "http://hub.example.com");
    const q = url.searchParams;
    const page = { remove: [], revision: "r1", total: 2 };
    switch (url.pathname) {
      case "/api/v1/sessions": {
        if (q.get("summary") === "0" && !q.has("session_id")) {
          reads.push(url.search);
          if (q.has("since")) return Response.json({ ...page, sessions: [], has_more: false });
          if (q.has("cursor")) {
            await tailPending;
            return Response.json({ ...page, sessions: [tail], has_more: false });
          }
        }
        return Response.json({ ...page, sessions: [summary], has_more: true, next_cursor: "next" });
      }
      case "/api/v1/managers":
        return Response.json({ default: "assistant", managers: [
          { id: "assistant", name: "Assistant", online: true },
          ...(several ? [{ id: "studio", name: "Studio", online: true, inbox_needs_you: 3 }] : []),
        ] });
      case "/api/v1/assistant":
        return Response.json({ machine_id: "computer", main: mainItems ? "main" : undefined, conversations: [] });
      case "/api/v1/sessions/computer/main/items":
        await mainItems;
        return Response.json({ items: [], has_more: false });
      case "/api/v1/machines":
        return Response.json({ machines: [{ id: "computer", name: "Computer", online: true }] });
      case "/api/v1/machines/computer/metrics":
        return Response.json({ metrics: { points: [] } });
      case "/api/v1/pins":
        return Response.json({ sessions: pinned ? ["computer/first", "computer/tail"] : [], spaces: [] });
      case "/api/v1/todos":
        return Response.json({ todos: [] });
      default:
        return Response.json({});
    }
  }));
  act(() => {
    store.connect();
    Socket.latest.onopen?.();
  });
}

beforeEach(async () => {
  vi.resetModules();
  localStorage.clear();
  localStorage.setItem("persona.agentGrouping", "state");
  history.replaceState(null, "", "/persona");
  [store, gate, sidebar, i18n] = await Promise.all([
    import("../lib/store"), import("../lib/first-screen-gate"), import("./Sidebar"), import("../i18n"),
  ]);
  const { seedAgentsDisplay } = await import("../lib/agents-display");
  seedAgentsDisplay({ show_botmux: true, configured: true, show_filter: true });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  reads = [];
  tailPending = undefined;
  answerTail = undefined;
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", Socket);
});

afterEach(async () => {
  await act(async () => {
    root.unmount();
    store.reset();
    answerTail?.();
    gate.openFirstScreenGate();
  });
  host.remove();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("the complete catalog on the main first screen", () => {
  it("waits for the first messages in the App shell on / when paging is known at mount", async () => {
    history.replaceState(null, "", "/");
    const { setToken } = await import("../lib/api");
    setToken("test-credential");
    let answerItems!: () => void;
    const mainItems = new Promise<void>((resolve) => { answerItems = resolve; });
    hub({ mainItems });
    // Mount with paging already known so the sidebar's first effect can start the catalog.
    await hello();
    vi.spyOn(store, "connect").mockImplementation(noop);
    const { App } = await import("../App");
    try {
      await act(async () => root.render(<App />));
      await flush();
      expect(vi.mocked(fetch).mock.calls.some(([url]) => String(url).includes("/sessions/computer/main/items?turns=2"))).toBe(true);
      expect(gate.isMainFirstScreenPending()).toBe(true);
      expect(reads).toEqual([]);
      expect(host.querySelector("[data-sidebar-column] [data-agents-preview]")?.textContent).toContain(summary.title);

      await act(async () => answerItems());
      await flush();
      expect(gate.isFirstScreenGateOpen()).toBe(true);
      expect(reads).toEqual([baseline, cursor]);
    } finally {
      await act(async () => answerItems());
    }
  });

  it.each(["/", "/persona"])("keeps the summary on %s and starts one paged baseline after first messages, even with a waiting hello", async (path) => {
    history.replaceState(null, "", path);
    const { parse } = await import("../lib/router");
    const route = parse(path);
    gate.openFirstScreenGateForRoute(route);
    hub({ several: true });
    const { DesktopIslandSignals, setIslandOn } = await import("../lib/desktop-island");
    const { AttentionSignals } = await import("../lib/attention-signals");
    const features = ["sessions_list", "sessions_lookup", "agent_view"];
    const setIslandState = vi.fn();
    vi.stubGlobal("personaDesktop", { setIslandState, setBadge: vi.fn() });
    setIslandOn(true);
    await mount(<>{sidebarAt(route)}<AttentionSignals label="Persona" pane={undefined} /><DesktopIslandSignals /></>);
    expect(reads).toEqual([]);
    await hello(features);
    expect(gate.isFirstScreenGateOpen()).toBe(false);
    expect(reads).toEqual([]);
    expect(host.querySelector("[data-agents-preview]")?.textContent).toContain(summary.title);
    expect(host.textContent).not.toContain(tail.title);
    expect(host.textContent).toContain(i18n.t("sidebar.loading"));
    expect(host.querySelector("[data-avatar-waiting]")).not.toBeNull(); // the roster's known Inbox count
    expect(setIslandState).toHaveBeenLastCalledWith(expect.objectContaining({ working: 1, rows: [expect.objectContaining({ title: summary.title })] }));

    const heard = vi.fn();
    const off = store.onHubEvent("hello", heard);
    await reconnect(features);
    off();
    expect(heard).toHaveBeenCalledOnce();
    expect(reads).toEqual([]);
    await act(async () => gate.openFirstScreenGate());
    await flush();
    await advance(3_000);
    expect(reads).toEqual([baseline, cursor]);
    expect(host.textContent).toContain(tail.title);
    expect(host.querySelector("[data-agents-preview]")).toBeNull();
    await reconnect(features);
    expect(reads).toEqual([baseline, cursor, `${baseline}&since=r1`]);
  });

  it.each([4_000, 10_000])("starts at the %i ms cap", async (cap) => {
    hub();
    await mountSidebar();
    await hello();
    if (cap === 4_000) gate.startFirstScreenItemsCap();
    await advance(cap - 1);
    expect(reads).toEqual([]);
    await advance(1);
    expect(reads).toEqual([baseline, cursor]);
  });

  it("starts a passive sidebar's catalog immediately on another route", async () => {
    history.replaceState(null, "", "/overview");
    hub();
    await hello();
    gate.openFirstScreenGateForRoute(overview);
    act(() => root.render(<StrictMode>{sidebarAt(overview)}</StrictMode>));
    expect(gate.isFirstScreenGateOpen()).toBe(true);
    expect(reads).toEqual([baseline]);
    await flush();
    expect(reads).toEqual([baseline, cursor]);
  });

  it("gives the Agents page the shared catalog while the main gate is still closed", async () => {
    hub();
    await mountSidebar();
    await hello();
    expect(reads).toEqual([]);
    const { AgentsPage } = await import("./AgentsPage");
    await mount(<>{sidebarAt()}<AgentsPage route={agents} onToggleSidebar={noop} onNewAgent={noop} /></>);
    expect(gate.isFirstScreenGateOpen()).toBe(false);
    expect(reads).toEqual([baseline, cursor]);
    await act(async () => gate.openFirstScreenGate());
    await advance(3_000);
    expect(reads).toEqual([baseline, cursor]);
  });

  const immediateReaders: [string, () => Promise<ReactNode>][] = [
    ["Overview", async () => {
      const { Home } = await import("./Home");
      return <Home onToggleSidebar={noop} />;
    }],
    ["Inbox history", async () => {
      const { InboxHistory } = await import("./inbox/InboxHistory");
      return <InboxHistory />;
    }],
    ["computers", async () => {
      const { Machines } = await import("./Machines");
      return <Machines onToggleSidebar={noop} />;
    }],
    ["computer work", async () => {
      const { MachineDetail } = await import("./machines/MachineDetail");
      return <MachineDetail mid="computer" onToggleSidebar={noop} />;
    }],
    ["space", async () => {
      const { SpacePage } = await import("./SpacePage");
      return <SpacePage mid="computer" space="Example" onToggleSidebar={noop} />;
    }],
    ["Agent history", async () => {
      const { HistoryBrowser } = await import("./agents/HistoryBrowser");
      return <HistoryBrowser />;
    }],
    ["to-do request graph", async () => {
      const { default: TodoRequestGraph } = await import("./TodoRequestGraph");
      return <TodoRequestGraph todos={[]} lookup={() => undefined} machines={[]} onOpenTodo={noop} />;
    }],
    ["to-do handover", async () => {
      const { HandoverDialog } = await import("../features/todos/dialogs/HandoverDialog");
      const at = "2026-01-01T00:00:00Z";
      return <HandoverDialog open todo={{ id: "demo", title: "Example", created_at: at, updated_at: at }} machines={[]} initialMachine="" onClose={noop} />;
    }],
    ["recording handoff", async () => {
      const { useRecordingHandoff } = await import("../modules/recording/RecordingHandoff");
      function RecordingHandoff() {
        useRecordingHandoff(undefined, true);
        return null;
      }
      return <RecordingHandoff />;
    }],
  ];

  it.each(immediateReaders)("starts immediately for %s", async (_label, renderReader) => {
    hub({ several: true });
    await mountSidebar();
    await hello();
    expect(reads).toEqual([]);
    await mount(<>{sidebarAt()}{await renderReader()}</>);
    expect(gate.isFirstScreenGateOpen()).toBe(false);
    expect(reads).toEqual([baseline, cursor]);
  });

  it("reads the selected computer immediately for a close-space preview", async () => {
    hub();
    await mountSidebar();
    await hello();
    expect(reads).toEqual([]);
    const { previewSpaceClose } = await import("../lib/close-space");
    const { spaceCloseScope } = await import("../lib/close-space-request");
    await previewSpaceClose({
      target: { machineId: "computer", manager: "assistant", name: "Example", groupId: "example" },
      scope: spaceCloseScope(),
    }, new AbortController().signal);
    expect(gate.isFirstScreenGateOpen()).toBe(false);
    expect(reads).toEqual([`${baseline}&machine_id=computer`, `${cursor}&machine_id=computer`]);
  });

  it.each(["filter menu", "dimension filter", "search", "pinned Agents", "Agents browser", "Agents section", "chat-list view"] as const)(
    "starts immediately for the sidebar's %s",
    async (intent) => {
      if (intent === "Agents browser") localStorage.setItem("persona.labs.code_projects", "1");
      if (intent === "filter menu") tailPending = new Promise<void>((resolve) => { answerTail = resolve; });
      hub({ pinned: intent === "pinned Agents" });
      await mountSidebar();
      await hello(intent === "Agents browser" ? ["sessions_list", "sessions_lookup", "sessions_dimensions"] : undefined);
      expect(reads).toEqual([]);
      const heading = () => [...host.querySelectorAll<HTMLButtonElement>("[data-sidebar-agents-controls] button")]
        .find((button) => button.textContent?.trim() === "Agents")!;
      if (intent === "search" || intent === "dimension filter") {
        const { filterAgentList, getAgentListFilters, setAgentListFilters } = await import("../lib/agent-list-filters");
        await act(async () => {
          if (intent === "search") filterAgentList("Beyond the first page");
          else setAgentListFilters({ ...getAgentListFilters(), pinnedOnly: true });
        });
      } else if (intent === "chat-list view") {
        const { setChatList } = await import("../lib/agent-chat-list");
        await act(async () => setChatList(true));
      } else if (intent === "Agents section") {
        await act(async () => heading().click());
        expect(reads).toEqual([]);
        await act(async () => heading().click());
      } else if (intent === "filter menu") {
        await act(async () => heading().click());
        await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="agents-list-menu"]')!.click());
        const filter = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
          .find((item) => item.textContent?.trim() === i18n.t("lib-agent-filter.filter"))!;
        await act(async () => filter.click());
      } else {
        const target = intent === "pinned Agents" ? "[data-pinned-quick]" : `[aria-label="${i18n.t("work-entry.all")}"]`;
        await act(async () => host.querySelector<HTMLButtonElement>(target)!.click());
      }
      await flush();
      expect(gate.isFirstScreenGateOpen()).toBe(false);
      expect(reads).toEqual([baseline, cursor]);
      if (intent === "filter menu") {
        const hasFilters = () => [...document.querySelectorAll('[role="menuitem"]')]
          .some((item) => item.textContent?.includes(i18n.t("lib-agent-filter.search_in")));
        expect(hasFilters()).toBe(false);
        await act(async () => answerTail!());
        await flush();
        expect(hasFilters()).toBe(true);
      }
      if (intent === "search") {
        expect(host.textContent).toContain(tail.title);
        expect(host.textContent).not.toContain(summary.title);
      }
    },
  );

  it("starts for a saved status filter and shows loading without a zero count before the last page", async () => {
    localStorage.setItem("persona.agentFilter", "working");
    tailPending = new Promise<void>((resolve) => { answerTail = resolve; });
    hub();
    await mountSidebar();
    await hello();
    expect(gate.isFirstScreenGateOpen()).toBe(false);
    expect(reads).toEqual([baseline, cursor]);
    const working = i18n.t("lib-state-labels.working");
    const selection = () => host.querySelector('[role="radio"][aria-checked="true"]')?.getAttribute("aria-label");
    expect(selection()).toBe(working);
    expect(host.textContent).toContain(i18n.t("sidebar.loading"));
    await act(async () => answerTail!());
    expect(selection()).toBe(`${working} 2`);
    expect(host.textContent).not.toContain(i18n.t("sidebar.loading"));
  });
});
