// @vitest-environment jsdom
// A 常驻 row's disclosure (#4352): each leader row (#4610's, with "Doing N · Needs you N") folds open to the tasks the
// hub's direction tree lists under it, each task to its agents and theirs; folded by default, kept per leader. The
// secretary's group has no row of its own (the main chat's row is it). A hub without the tree keeps the plain rows.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
const screen = vi.hoisted(() => ({ narrow: false }));
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ get matches() { return query === "(max-width: 1023px)" && screen.narrow; }, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { t } from "../i18n";
import { resetDirectionNames } from "../lib/direction-names";
import { DIRECTION_SESSIONS_FEATURE, resetDirectionSessions } from "../lib/direction-sessions";
import { refreshDirectionTree, resetDirectionTree, type DirectionTree } from "../lib/direction-tree";
import { SIDEBAR_MAIN_TASKS_KEY, writeSidebarMainTasks } from "../lib/labs";
import { SIDEBAR_KEEP_PLACE_KEY } from "../lib/labs-sidebar-keep-place";
import { holdSidebarScroll, sidebarScrollHeld } from "../lib/sidebar-api";
import { refresh, reset } from "../lib/store";
import type { Session } from "../lib/types";
import { Sidebar } from "./Sidebar";
import { SidebarDirectionsSection } from "./SidebarDirections";
import { SessionRow } from "./SidebarRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const conversation = (session_id: string, title: string): Session => ({
  machine_id: "hub", session_id, title, cwd: "/persona", status: "idle", state: "idle", assistant: true, origin: "user", updated_at: "2026-11-10T09:00:00Z",
});
const counts = (working: number, needs_you: number) => ({ working, needs_you, stuck: 0, review: 0 });
const SECRETARY = {
  id: "main", name: "", secretary: true, counts: counts(1, 0), running: false,
  tasks: [{ id: "t-own", title: "Own task", state: "stuck", agents: [{ machine_id: "mac", session_id: "main-worker", title: "Own task Agent", state: "idle" }] }],
} satisfies DirectionTree["directions"][number];
const TREE: DirectionTree = {
  directions: [
    {
      id: "lead-a",
      name: "Product",
      counts: counts(1, 1),
      running: true,
      tasks: [
        { id: "t-ask", title: "Pick the icon", state: "needs_you", agents: [{ machine_id: "mac", session_id: "s1", title: "Icon work", state: "needs_you", children: [{ machine_id: "mac", session_id: "s2", title: "Sub agent", state: "working" }] }] },
        { id: "t-run", title: "Write tests", state: "working", agents: [] },
      ],
    },
    { id: "lead-b", name: "Infrastructure", counts: counts(0, 0), running: false, tasks: [] },
    SECRETARY,
  ],
};
let leaders: string[] | undefined;
let tree: DirectionTree | undefined;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const direction = (id: string) => host.querySelector<HTMLElement>(`[data-direction="${id}"]`);
const disclosure = (id: string) => direction(id)!.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
const taskLinks = () => [...host.querySelectorAll<HTMLAnchorElement>('a[href^="/todos?id="]')].map((a) => a.textContent);
const mainChatRow = () => host.querySelector<HTMLAnchorElement>("[data-main-chat-row]")!;

beforeEach(() => {
  localStorage.clear();
  screen.narrow = false;
  leaders = ["lead-a", "lead-b"];
  tree = TREE;
  vi.stubGlobal("fetch", vi.fn((url: string) => {
    const path = new URL(url, "http://x").pathname;
    if (path === "/api/v1/assistant/directions/tree" && !tree) return Promise.resolve(new Response(JSON.stringify({ error: "not found" }), { status: 404, headers: { "Content-Type": "application/json" } }));
    const body = path === "/api/v1/assistant"
      ? { machine_id: "hub", main: "main", leaders, conversations: [conversation("main", "Persona"), conversation("lead-a", "Growth"), conversation("lead-b", "Payments"), conversation("other", "Trip plan")] }
      : path === "/api/v1/assistant/directions/tree" ? tree
      : path === "/api/v1/assistant/leaders" ? { leaders: [{ id: "lead-a", name: "Product" }, { id: "lead-b", name: "Infrastructure" }] }
      : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }] } : {};
    return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
  }));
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
  resetDirectionSessions();
  vi.unstubAllGlobals();
});

async function drawSidebar() {
  act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
  await flush();
}

async function renderSidebar() {
  await act(() => refresh());
  await drawSidebar();
}

describe("the 常驻 rows' disclosure", () => {
  it("starts folded on #4610's row, with its name and what it has going, and no row for the secretary", async () => {
    await renderSidebar();
    const rows = [...host.querySelectorAll<HTMLElement>("[data-direction]")].map((el) => el.dataset.direction);
    expect(rows).toEqual(["lead-a", "lead-b"]);
    const lead = direction("lead-a")!;
    expect(lead.querySelector('a[href="/persona/lead-a"]')!.textContent).toContain("Product");
    // its tasks waiting on you in words, what runs under it as the arc alone (#6626)
    expect(lead.querySelector('a[href="/persona/lead-a"]')!.textContent).toContain("待处理 1");
    expect(lead.querySelector('a[href="/persona/lead-a"]')!.textContent).not.toContain("进行中");
    expect(lead.querySelector('a[href="/persona/lead-a"] [data-shape="arc"][data-state="working"]')).not.toBeNull();
    expect(host.textContent).not.toContain("书记官");
    expect(disclosure("lead-a").getAttribute("aria-expanded")).toBe("false");
    // #6214: the fold says the action in words, and flips to "collapse" once open
    expect(disclosure("lead-a").getAttribute("aria-label")).toBe(t("sidebar.direction_tasks_expand", { name: "Product" }));
    expect(disclosure("lead-a").getAttribute("title")).toBe(t("sidebar.direction_tasks_expand", { name: "Product" }));
    // a direction with no task has nothing to open, and says nothing of a fold: an invisible spacer keeps the column
    expect(direction("lead-b")!.querySelector("button[aria-expanded]")).toBeNull();
    expect(direction("lead-b")!.querySelector("span[aria-hidden].invisible")).not.toBeNull();
    // folded, its tasks are not drawn at all (a folded group mounts no rows)
    expect(host.querySelector("[data-direction] a[href^='/todos']")).toBeNull();
  });

  it("opens to the tasks with their state words, each task to its agents and theirs; the fold is kept", async () => {
    await renderSidebar();
    act(() => disclosure("lead-a").click());
    await flush();
    expect(disclosure("lead-a").getAttribute("aria-expanded")).toBe("true");
    expect(disclosure("lead-a").getAttribute("aria-label")).toBe(t("sidebar.direction_tasks_collapse", { name: "Product" }));
    expect(localStorage.getItem("fold:direction:lead-a")).toBe("0");
    const open = direction("lead-a")!;
    await act(async () => { await vi.dynamicImportSettled(); });
    expect([...open.querySelectorAll('a[href^="/todos?id="]')].map((a) => a.getAttribute("href"))).toEqual(["/todos?id=t-ask", "/todos?id=t-run"]);
    expect([...open.querySelectorAll("[data-task-state]")].map((el) => el.textContent)).toEqual(["需要你", "进行中"]);
    // the task's fold says it opens the agents, apart from the link to the to-do of the same name
    const task = open.querySelector<HTMLButtonElement>(`button[aria-label="${t("sidebar.task_agents", { name: "Pick the icon" })}"]`)!;
    expect(task.getAttribute("aria-expanded")).toBe("false");
    act(() => task.click());
    await flush();
    expect(open.querySelector('a[href="/s/mac/s1"]')!.textContent).toContain("Icon work");
    const sub = open.querySelector<HTMLButtonElement>(`button[aria-label="${t("lib-todo-tree.spawned_agents", { count: 1 })}"]`)!;
    expect(sub.getAttribute("aria-expanded")).not.toBeNull();
    expect(open.querySelector('a[href="/s/mac/s2"]')).not.toBeNull();
  });

  it("stays folded while one of its agents is open, and leaves that agent's row, its highlight and its fold to the Agents list", async () => {
    history.replaceState(null, "", "/s/mac/s1");
    await act(() => refresh());
    act(() => root.render(<Sidebar route={{ name: "session", mid: "mac", sid: "s1" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(disclosure("lead-a").getAttribute("aria-expanded")).toBe("false");
    expect(localStorage.getItem("fold:direction:lead-a")).toBeNull();
    act(() => disclosure("lead-a").click());
    await flush();
    const open = direction("lead-a")!;
    const task = open.querySelector<HTMLButtonElement>(`button[aria-label="${t("sidebar.task_agents", { name: "Pick the icon" })}"]`)!;
    expect(task.getAttribute("aria-expanded")).toBe("false");
    // the copy inside is never the open row
    expect(open.querySelector('[aria-current="page"]')).toBeNull();
    // and its sub-agents' fold is its own key, not the Agents list's
    act(() => task.click());
    await flush();
    act(() => open.querySelector<HTMLButtonElement>(`button[aria-label="${t("lib-todo-tree.spawned_agents", { count: 1 })}"]`)!.click());
    await flush();
    expect(Object.keys(localStorage).filter((k) => k.endsWith(":children"))).toEqual(["fold:d:lead-a:s:mac/s1:children"]);
  });

  it("is not there on a hub without the tree: the plain rows of #4610", async () => {
    tree = undefined;
    await renderSidebar();
    expect(host.querySelector("[data-direction]")).toBeNull();
    expect(host.querySelector('a[href="/persona/lead-a"]')!.textContent).toContain("Product");
    expect(taskLinks()).toEqual([]);
  });

  it("leaves the sidebar as it was with no leader, the secretary's tasks and all", async () => {
    leaders = undefined;
    tree = { directions: [TREE.directions[2]] };
    await renderSidebar();
    expect(host.querySelector("[data-direction]")).toBeNull();
    expect(host.textContent).not.toContain("书记官");
    expect(taskLinks()).toEqual([]);
  });
});

describe("opening an Agent under a to-do (#21604)", () => {
  beforeEach(() => {
    // Expire any scroll hold on this row from a previous test.
    holdSidebarScroll("s:mac/s1", 0);
  });

  const openIcon = async () => {
    await renderSidebar();
    act(() => disclosure("lead-a").click());
    await flush();
    act(() => direction("lead-a")!.querySelector<HTMLButtonElement>(`button[aria-label="${t("sidebar.task_agents", { name: "Pick the icon" })}"]`)!.click());
    await flush();
    const row = direction("lead-a")!.querySelector<HTMLAnchorElement>('a[href="/s/mac/s1"]');
    expect(row).not.toBeNull();
    act(() => row!.click());
  };

  it("keeps the sidebar's scroll where it is when the lab is on", async () => {
    localStorage.setItem(SIDEBAR_KEEP_PLACE_KEY, "1");
    await openIcon();
    expect(sidebarScrollHeld("s:mac/s1")).toBe(true);
  });

  it("changes nothing when the lab is off (the default)", async () => {
    await openIcon();
    expect(sidebarScrollHeld("s:mac/s1")).toBe(false);
  });
});

describe("direction_sessions filed rows and details link (#24314)", () => {
  it("opens directions with tasks or live filed sessions and leaves an empty direction without a disclosure", async () => {
    const withSessions: DirectionTree = {
      directions: [
        {
          ...TREE.directions[0],
          sessions: [
            { machine_id: "mac", session_id: "ext-1", title: "External audit", source: "owner", at: "2026-12-04T08:00:00Z", state: "working" },
            { machine_id: "mac", session_id: "ext-2", title: "Urgent check", source: "leader", at: "2026-12-04T07:00:00Z", state: "needs_you" },
          ],
        },
        TREE.directions[1],
        { ...TREE.directions[0], id: "tasks-only" },
        { ...TREE.directions[1], id: "sessions-only", sessions: [
          { machine_id: "mac", session_id: "linked", title: "Linked session", source: "owner", state: "working" },
        ] },
      ],
    };
    act(() => {
      root.render(
        <SidebarDirectionsSection
          directions={withSessions.directions.map(({ id, name }) => ({ id, conversation: conversation(id, name) }))}
          nameOf={(d) => d.conversation?.title ?? d.id}
          renderRow={(d) => <span>{d.conversation?.title}</span>}
          reg={() => () => {}}
          hover={() => {}}
          go={() => (e) => e.preventDefault()}
          directionTree={withSessions}
          agentSessions={[]}
          features={[DIRECTION_SESSIONS_FEATURE]}
        />,
      );
    });
    await flush();

    expect(disclosure("lead-a").getAttribute("aria-expanded")).toBe("false");
    expect(disclosure("lead-b")).toBeNull();
    expect(direction("lead-b")!.querySelector("[data-direction-view-all]")).toBeNull();

    // Tasks remain separate above the filed sessions, followed by the detail link.
    act(() => disclosure("lead-a").click());
    await vi.waitFor(() => expect(direction("lead-a")!.querySelector("[data-direction-view-all]")).not.toBeNull());
    const leadA = direction("lead-a")!;
    const todoLinks = [...leadA.querySelectorAll<HTMLAnchorElement>('a[href^="/todos?id="]')];
    expect(todoLinks).toHaveLength(2);
    const filedLinks = [...leadA.querySelectorAll<HTMLAnchorElement>("[data-direction-filed]")];
    expect(filedLinks.map((a) => a.getAttribute("href"))).toEqual(["/s/mac/ext-2", "/s/mac/ext-1"]);
    expect(filedLinks[0].textContent).toContain("Urgent check");
    expect(filedLinks[1].textContent).toContain("External audit");
    const viewAll = leadA.querySelector<HTMLAnchorElement>('[data-direction-view-all="lead-a"]')!;
    expect(viewAll.getAttribute("href")).toBe("/todos?direction=lead-a");
    expect(viewAll.textContent).toBe(t("external-sources.direction_details"));

    for (const id of ["tasks-only", "sessions-only"]) {
      act(() => disclosure(id).click());
      await vi.waitFor(() => expect(direction(id)!.querySelector("[data-direction-view-all]")?.getAttribute("href")).toBe(`/todos?direction=${id}`));
    }
    expect(direction("tasks-only")!.querySelector("[data-task-state]")).not.toBeNull();
    expect(direction("sessions-only")!.querySelector("[data-direction-filed]")?.textContent).toContain("Linked session");

    // Filed rows and the direction details footer share TreeBranch's leading disclosure offset (#24436).
    for (const filed of filedLinks) {
      expect(filed.className.split(/\s+/)).toContain("sidebar-branch-start");
      expect(filed.className.split(/\s+/)).not.toContain("pl-2");
    }
    expect(viewAll.className.split(/\s+/)).toEqual(expect.arrayContaining(["sidebar-branch-start", "pr-2"]));
    expect(viewAll.className.split(/\s+/)).not.toContain("px-2");
  });
});

describe("the main chat's task disclosure in Labs (#22401)", () => {
  const expectPlainMainChat = () => {
    const pinned = mainChatRow().parentElement!;
    expect(pinned.className).toBe("mb-1");
    expect([...pinned.children]).toEqual([mainChatRow()]);
    expect(pinned.querySelector("button[aria-expanded]")).toBeNull();
    expect(direction("main")).toBeNull();
  };
  const mainChatMarkup = () => {
    const pinned = mainChatRow().parentElement!.cloneNode(true) as HTMLElement;
    // The avatar's SVG definitions have mount-specific IDs.
    pinned.querySelector("svg")?.replaceChildren();
    return pinned.outerHTML;
  };

  it("keeps the original pinned markup when the lab is off even with a saved open fold", async () => {
    localStorage.setItem("fold:direction:main", "0");
    await renderSidebar();
    expectPlainMainChat();
    const original = mainChatMarkup();

    act(() => {
      localStorage.setItem(SIDEBAR_MAIN_TASKS_KEY, "1");
      window.dispatchEvent(new StorageEvent("storage", { key: SIDEBAR_MAIN_TASKS_KEY }));
    });
    expect(direction("main")?.querySelector("button[aria-expanded]")?.getAttribute("aria-expanded")).toBe("true");
    act(() => { writeSidebarMainTasks(false); });
    expectPlainMainChat();
    expect(mainChatMarkup()).toBe(original);
  });

  it("opens the secretary's single Agent directly without a second fold", async () => {
    localStorage.setItem(SIDEBAR_MAIN_TASKS_KEY, "1");
    leaders = undefined;
    tree = { directions: [SECRETARY] };
    await renderSidebar();
    const expand = t("sidebar.direction_tasks_expand", { name: t("sidebar.main_chat") });
    const toggle = direction("main")?.querySelector<HTMLButtonElement>("button[aria-expanded]");
    expect(toggle?.getAttribute("aria-expanded")).toBe("false");
    expect(toggle?.getAttribute("aria-label")).toBe(expand);
    expect(toggle?.title).toBe(expand);
    expect(taskLinks()).toEqual([]);

    act(() => toggle!.click());
    await flush();
    expect(toggle!.getAttribute("aria-expanded")).toBe("true");
    expect(toggle!.getAttribute("aria-label")).toBe(t("sidebar.direction_tasks_collapse", { name: t("sidebar.main_chat") }));
    expect(localStorage.getItem("fold:direction:main")).toBe("0");
    const main = direction("main")!;
    expect(main.querySelector('a[href="/todos?id=t-own"]')?.textContent).toContain("Own task");
    expect(main.querySelector("[data-task-state]")?.textContent).toBe(t("lib-state-labels.direction_stuck"));
    const agent = main.querySelector<HTMLAnchorElement>('a[href="/s/mac/main-worker"]');
    expect(agent?.getAttribute("aria-label")).toBe(t("sidebar.open_task_agent", { name: "Own task" }));
    expect(main.querySelector(`[aria-label="${t("sidebar.task_agents", { name: "Own task" })}"]`)).toBeNull();
    act(() => agent!.click());
    expect(location.pathname).toBe("/s/mac/main-worker");
  });

  it("uses the plain row when the enabled lab has an empty or unavailable tree", async () => {
    localStorage.setItem(SIDEBAR_MAIN_TASKS_KEY, "1");
    await renderSidebar();
    expect(direction("main")?.contains(mainChatRow())).toBe(true);
    tree = { directions: [TREE.directions[0], TREE.directions[1], { ...SECRETARY, tasks: [] }] };
    await act(() => refreshDirectionTree());
    expectPlainMainChat();
    tree = undefined;
    await act(() => refreshDirectionTree());
    expectPlainMainChat();
  });

  it("keeps the secretary's tasks under the main chat while pinned rows still expand", async () => {
    localStorage.setItem(SIDEBAR_MAIN_TASKS_KEY, "1");
    await renderSidebar();
    const main = direction("main");
    expect(main?.contains(mainChatRow())).toBe(true);
    act(() => disclosure("lead-a").click());
    await flush();
    expect(direction("lead-a")?.querySelector('a[href="/todos?id=t-ask"]')?.textContent).toContain("Pick the icon");
    expect(host.querySelector('a[href="/todos?id=t-own"]')).toBeNull();

    act(() => disclosure("main").click());
    await flush();
    const ownTask = host.querySelector('a[href="/todos?id=t-own"]');
    expect(ownTask?.closest("[data-direction]")).toBe(main);
    expect(direction("lead-b")?.querySelector("span[aria-hidden].invisible")).not.toBeNull();
  });

  it("keeps the main chat in the drawer's header at narrow widths even with the lab on", async () => {
    localStorage.setItem(SIDEBAR_MAIN_TASKS_KEY, "1");
    await renderSidebar();
    expect(direction("main")?.contains(mainChatRow())).toBe(true);

    screen.narrow = true;
    await drawSidebar();
    expect(mainChatRow()).toBeNull();
    expect(direction("main")).toBeNull();
    expect(host.querySelector(`a[aria-description="${t("sidebar.persona_main")}"]`)).not.toBeNull();
  });

  it("applies a same-tab setting change without remounting the sidebar or reading the tree again", async () => {
    await renderSidebar();
    expectPlainMainChat();
    const sidebar = host.querySelector("[data-sidebar-root]");
    const treeReads = () => vi.mocked(fetch).mock.calls.filter(([url]) => new URL(String(url), "http://x").pathname === "/api/v1/assistant/directions/tree").length;
    const reads = treeReads();
    expect(reads).toBe(1);
    act(() => { writeSidebarMainTasks(true); });
    expect(direction("main")?.contains(mainChatRow())).toBe(true);
    expect(host.querySelector("[data-sidebar-root]")).toBe(sidebar);
    await flush();
    expect(treeReads()).toBe(reads);
    act(() => { writeSidebarMainTasks(false); });
    expectPlainMainChat();
  });
});

describe("pinned direction trailing-edge alignment (#25978)", () => {
  const stylesCss = readFileSync(join(__dirname, "../styles.css"), "utf8");
  const ruleSelector = (trailing: "plain" | "menu") => {
    const match = stylesCss.match(
      new RegExp(`(\\.sidebar-direction:has\\([^)]*\\[data-sidebar-trailing="${trailing}"\\][^)]*\\))\\s*\\{([^}]*)\\}`),
    );
    expect(match, `missing .sidebar-direction:has rule for ${trailing}`).not.toBeNull();
    return { selector: match![1]!, body: match![2]! };
  };

  it("matches .sidebar-direction:has(...) for both unwrapped and drag-wrapped pinned directions without matching Collapse descendants", async () => {
    const plainRule = ruleSelector("plain");
    const menuRule = ruleSelector("menu");
    expect(plainRule.body).toContain("--sidebar-direction-end: --spacing(3);");
    expect(menuRule.body).toContain("--sidebar-direction-end: calc(--spacing(2.5) + var(--sidebar-inline-menu-size));");

    const extLeader = { id: "ext-dir", name: "External", external: true, machine_id: "mac", session_id: "ext-sess" };
    const extTree: DirectionTree = {
      directions: [
        TREE.directions[0],
        { id: "ext-dir", name: "External", external: true, machine_id: "mac", session_id: "ext-sess", counts: counts(1, 0), running: true, tasks: [{ id: "t-ext", title: "Ext task", state: "working", agents: [] }] },
      ],
    };
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const path = new URL(url, "http://x").pathname;
      const body = path === "/api/v1/assistant"
        ? { machine_id: "hub", main: "main", leaders, conversations: [conversation("main", "Persona"), conversation("lead-a", "Growth")] }
        : path === "/api/v1/assistant/directions/tree" ? extTree
        : path === "/api/v1/assistant/leaders" ? { leaders: [{ id: "lead-a", name: "Product" }, extLeader] }
        : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }] } : {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }));

    // 1. Single pinned conversation direction: direct child [data-sidebar-trailing="menu"], no drag handle.
    leaders = ["lead-a"];
    await renderSidebar();
    const singleMenu = direction("lead-a")!;
    expect(singleMenu.querySelector(":scope > [data-direction-drag-handle]")).toBeNull();
    expect(singleMenu.querySelector(':scope > [data-sidebar-trailing="menu"]')).not.toBeNull();
    expect(singleMenu.matches(menuRule.selector)).toBe(true);
    expect(singleMenu.matches(plainRule.selector)).toBe(false);

    // 2. Single pinned external direction: direct child [data-sidebar-trailing="plain"], no drag handle.
    reset();
    resetDirectionNames();
    resetDirectionTree();
    leaders = ["ext-dir"];
    await renderSidebar();
    const singlePlain = direction("ext-dir")!;
    expect(singlePlain.querySelector(":scope > [data-direction-drag-handle]")).toBeNull();
    expect(singlePlain.querySelector(':scope > [data-sidebar-trailing="plain"]')).not.toBeNull();
    expect(singlePlain.matches(plainRule.selector)).toBe(true);
    expect(singlePlain.matches(menuRule.selector)).toBe(false);

    // 3. Multiple pinned directions (reorderable): wrapped in [data-direction-drag-handle], still matches identically.
    reset();
    resetDirectionNames();
    resetDirectionTree();
    leaders = ["lead-a", "ext-dir"];
    await renderSidebar();
    const wrappedMenu = direction("lead-a")!;
    const wrappedPlain = direction("ext-dir")!;
    expect(wrappedMenu.querySelector(':scope > [data-direction-drag-handle="lead-a"] > [data-sidebar-trailing="menu"]')).not.toBeNull();
    expect(wrappedPlain.querySelector(':scope > [data-direction-drag-handle="ext-dir"] > [data-sidebar-trailing="plain"]')).not.toBeNull();
    expect(wrappedMenu.matches(menuRule.selector)).toBe(true);
    expect(wrappedMenu.matches(plainRule.selector)).toBe(false);
    expect(wrappedPlain.matches(plainRule.selector)).toBe(true);
    expect(wrappedPlain.matches(menuRule.selector)).toBe(false);

    // Expanded task rows carry sidebar-direction-end so they align with the parent row's trailing edge.
    act(() => disclosure("lead-a").click());
    await flush();
    await act(async () => { await vi.dynamicImportSettled(); });
    const taskRow = wrappedMenu.querySelector<HTMLElement>("[data-tree-branch-row]")!;
    expect(taskRow.className.split(/\s+/)).toContain("sidebar-direction-end");
  });

  it("aligns filed session rows on drag-wrapped directions and ignores nested trailing markers inside Collapse", async () => {
    const plainRule = ruleSelector("plain");
    const menuRule = ruleSelector("menu");
    const treeWithFiled: DirectionTree = {
      directions: [
        {
          ...TREE.directions[0],
          sessions: [{ machine_id: "mac", session_id: "ext-1", title: "Filed check", source: "owner", at: "2026-12-04T08:00:00Z", state: "working" }],
        },
        { ...TREE.directions[1], id: "plain-header", name: "Plain header", tasks: [{ id: "t-p", title: "Nested task", state: "working", agents: [] }] },
      ],
    };
    const convs = [conversation("lead-a", "Product"), conversation("plain-header", "Plain header")];

    act(() => {
      root.render(
        <SidebarDirectionsSection
          directions={convs.map((c) => ({ id: c.session_id, conversation: c }))}
          nameOf={(d) => d.conversation?.title ?? d.id}
          renderRow={(d) => (leading) => (
            d.id === "lead-a" ? (
              <SessionRow
                s={d.conversation!}
                k={`j:${d.id}`}
                reg={() => () => {}}
                hover={() => {}}
                active={false}
                to={{ name: "persona", sid: d.id }}
                go={() => () => {}}
                keepTrailing
                leading={leading}
                onMenu={() => {}}
              />
            ) : (
              // Header without [data-sidebar-trailing]; nested child tasks must not trigger header trailing rules.
              <div className="flex items-center">
                {leading}
                <span>{d.conversation?.title}</span>
              </div>
            )
          )}
          reg={() => () => {}}
          hover={() => {}}
          go={() => (e) => e.preventDefault()}
          directionTree={treeWithFiled}
          agentSessions={[]}
          features={[DIRECTION_SESSIONS_FEATURE]}
          onReorder={vi.fn()}
        />,
      );
    });
    await flush();

    const dirA = direction("lead-a")!;
    expect(dirA.querySelector(':scope > [data-direction-drag-handle="lead-a"] > [data-sidebar-trailing="menu"]')).not.toBeNull();
    expect(dirA.matches(menuRule.selector)).toBe(true);

    act(() => disclosure("lead-a").click());
    await vi.waitFor(() => expect(dirA.querySelector("[data-direction-filed]")).not.toBeNull());
    expect(dirA.querySelector("[data-tree-branch-row]")!.className.split(/\s+/)).toContain("sidebar-direction-end");
    expect(dirA.querySelector("[data-direction-filed]")!.className.split(/\s+/)).toContain("sidebar-direction-end");

    const plainHeaderDir = direction("plain-header")!;
    act(() => disclosure("plain-header").click());
    await vi.waitFor(() => expect(plainHeaderDir.querySelector("[data-tree-branch-row]")).not.toBeNull());
    // Simulate a nested descendant inside <Collapse> carrying [data-sidebar-trailing="menu"] (must never match).
    const nestedSlot = document.createElement("div");
    nestedSlot.setAttribute("data-sidebar-trailing", "menu");
    plainHeaderDir.querySelector("[data-tree-branch-row]")!.append(nestedSlot);
    expect(plainHeaderDir.matches(menuRule.selector)).toBe(false);
    expect(plainHeaderDir.matches(plainRule.selector)).toBe(false);
  });
});
