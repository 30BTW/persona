import { afterEach, describe, expect, it, vi } from "vitest";
import { prepareNavPush, prepareNavReplace, resetNavHistory, setCurrentNavTitle } from "./nav-stack";
import {
  AGENTS_FOLD,
  agentsFoldAction,
  carrySidebarTodoScrollHold,
  cycleGrouping,
  GROUPING_KEY,
  groupingLabel,
  holdSidebarScroll,
  locateInSidebar,
  nextGrouping,
  onFoldAll,
  onGrouping,
  openSidebarTodoRoute,
  PREVIOUS_GROUPING_KEY,
  setAgentsFolded,
  setAllFolded,
  sidebarScrollHeld,
  stepIndex,
  TODO_SIDEBAR_KEYS,
} from "./sidebar-api";

afterEach(() => {
  resetNavHistory();
  vi.unstubAllGlobals();
});

describe("folding every group", () => {
  it("tells every listener, until it is taken back", () => {
    const seen: boolean[] = [];
    const off = onFoldAll((f) => seen.push(f));
    setAllFolded(true);
    setAllFolded(false);
    off();
    setAllFolded(true);
    expect(seen).toEqual([true, false]);
  });

  it("moves only one block's groups when asked for its scope, every group otherwise (#3027)", () => {
    const agents: boolean[] = [];
    const other: boolean[] = [];
    const offA = onFoldAll((f) => agents.push(f), AGENTS_FOLD);
    const offB = onFoldAll((f) => other.push(f));
    setAllFolded(true, AGENTS_FOLD);
    setAllFolded(false);
    offA();
    offB();
    expect(agents).toEqual([true, false]);
    expect(other).toEqual([false]);
  });

  it("opens the spaces and tab groups folded by hand that are not drawn when the Agents list opens all", () => {
    const kept = new Map<string, string>([["fold:space:mac/a", "1"], ["fold:tree:mac/ws/1", "1"], ["fold:tree:mac", "0"], ["fold:persona", "1"], ["fold:term:m:mac", "1"], ["other", "1"]]);
    const store = { get length() { return kept.size; }, key: (i: number) => [...kept.keys()][i] ?? null, getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v) };
    const seen: boolean[] = [];
    const off = onFoldAll((f) => seen.push(f), AGENTS_FOLD);
    setAgentsFolded(true, store);
    expect(kept.get("fold:space:mac/a")).toBe("1"); // folding leaves what isn't drawn as it is
    setAgentsFolded(false, store);
    off();
    expect(seen).toEqual([true, false]);
    expect(Object.fromEntries(kept)).toEqual({ "fold:space:mac/a": "0", "fold:tree:mac/ws/1": "0", "fold:tree:mac": "0", "fold:persona": "1", "fold:term:m:mac": "1", other: "1" });
  });
});

describe("the sidebar's grouping", () => {
  it("goes round the groupings", () => {
    expect(nextGrouping("todo")).toBe("machine");
    expect(nextGrouping("machine")).toBe("repo");
    expect(nextGrouping("state")).toBe("todo");
  });
  it("skips the ones a hub does not offer", () => {
    expect(nextGrouping("state", ["machine", "repo", "space", "state"])).toBe("machine");
    expect(nextGrouping("todo", ["machine", "repo"])).toBe("repo");
  });
  it("keeps the choice in this browser, as the menu does, and tells the sidebar", () => {
    const store = new Map<string, string>([[GROUPING_KEY, "repo"]]);
    vi.stubGlobal("localStorage", { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => void store.set(k, v) });
    const seen: string[] = [];
    const off = onGrouping((g) => seen.push(g));
    expect(cycleGrouping()).toBe("space");
    expect(store.get(GROUPING_KEY)).toBe("space");
    expect(seen).toEqual(["space"]);
    off();
    expect(groupingLabel("space")).toBe("按项目");
  });
  it("starts from by todo when nothing was chosen", () => {
    vi.stubGlobal("localStorage", { getItem: () => null, setItem: () => {} });
    expect(cycleGrouping()).toBe("machine");
  });
  it("cycles through highlights when offered without overwriting the previous ordinary grouping", () => {
    const store = new Map<string, string>([[GROUPING_KEY, "state"], [PREVIOUS_GROUPING_KEY, "state"]]);
    vi.stubGlobal("localStorage", { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => void store.set(k, v) });
    const offered = ["highlights", "todo", "machine", "repo", "space", "state"] as const;
    expect(cycleGrouping(offered)).toBe("highlights");
    expect(store.get(GROUPING_KEY)).toBe("highlights");
    expect(store.get(PREVIOUS_GROUPING_KEY)).toBe("state");
    expect(groupingLabel("highlights")).toBeTruthy();
    expect(cycleGrouping(offered)).toBe("todo");
    expect(store.get(PREVIOUS_GROUPING_KEY)).toBe("todo");
  });
});

describe("walking the rows", () => {
  it("steps to the next and previous, wrapping round", () => {
    expect(stepIndex(5, 1, 1)).toBe(2);
    expect(stepIndex(5, 1, -1)).toBe(0);
    expect(stepIndex(5, 4, 1)).toBe(0);
    expect(stepIndex(5, 0, -1)).toBe(4);
  });
  it("starts at the first going down and the last going up when no row is open", () => {
    expect(stepIndex(5, -1, 1)).toBe(0);
    expect(stepIndex(5, -1, -1)).toBe(4);
  });
  it("has no row to step to in an empty list", () => {
    expect(stepIndex(0, -1, 1)).toBe(-1);
  });
});

describe("the Agents title row's fold-all button (#6447)", () => {
  const at = (p: Partial<Parameters<typeof agentsFoldAction>[0]>) => agentsFoldAction({ blockFolded: false, groups: 3, open: true, ...p });

  it("folds the groups while any is open, and opens them when none is", () => {
    expect(at({})).toBe("fold-groups");
    expect(at({ open: false })).toBe("open-groups");
  });

  it("opens the list and its groups when the list is folded under its title, whatever the groups are", () => {
    expect(at({ blockFolded: true })).toBe("open-block");
    expect(at({ blockFolded: true, groups: 0, open: false })).toBe("open-block");
    expect(at({ blockFolded: true, flat: true })).toBe("open-block");
  });

  it("never folds the list under its title: it has nothing to do in the chat-list view, whose only groups are its end sections", () => {
    // the first fix folded the whole block here, the grouping tabs, quick filters and search with it
    expect(at({ flat: true })).toBeNull();
    expect(at({ flat: true, open: false })).toBeNull();
  });

  it("has nothing to do in a list with no groups (a grouping still loading, nothing listed)", () => {
    expect(at({ groups: 0, open: false })).toBeNull();
  });
});

describe("sidebar todo scroll hold and async redirect carry", () => {
  it("holds one key or multiple keys until expiry and clears on Locate", () => {
    holdSidebarScroll("s:mac/a", 1_000);
    expect(sidebarScrollHeld("s:mac/a", 1_500)).toBe(true);
    expect(sidebarScrollHeld("s:mac/b", 1_500)).toBe(false);
    expect(sidebarScrollHeld("s:mac/a", 3_000)).toBe(false);

    holdSidebarScroll(TODO_SIDEBAR_KEYS, 5_000);
    for (const key of TODO_SIDEBAR_KEYS) {
      expect(sidebarScrollHeld(key, 6_000)).toBe(true);
      expect(sidebarScrollHeld(key, 7_000)).toBe(false);
    }
    expect(sidebarScrollHeld("persona", 6_000)).toBe(false);

    holdSidebarScroll(TODO_SIDEBAR_KEYS, 10_000);
    locateInSidebar({ key: "tasks" });
    expect(sidebarScrollHeld("tasks", 10_500)).toBe(false);
  });

  it("carries a sidebar-opened /todos scroll hold across a >2s async redirect and binds it to the destination entry", () => {
    const route = { name: "todos", id: "todo_slow", manager: "assistant" } as const;
    const onNavigate = vi.fn();
    openSidebarTodoRoute(
      route,
      () => { prepareNavPush("/todos?id=todo_slow&manager=assistant", null); },
      onNavigate,
    );
    expect(onNavigate).toHaveBeenCalledTimes(1);
    // Title updates on the same nav entry do not invalidate the pending redirect carry.
    setCurrentNavTitle("Loading task");

    const later = Date.now() + 5_000;
    expect(sidebarScrollHeld("personal-todos", later)).toBe(false);
    const replace = vi.fn(() => { prepareNavReplace("/personal-todos/items/todo_slow", null); });
    expect(carrySidebarTodoScrollHold(route, replace, later)).toBe(true);
    expect(replace).toHaveBeenCalledTimes(1);
    // Title updates on the destination entry keep the carried hold alive.
    setCurrentNavTitle("Personal item");
    expect(sidebarScrollHeld("personal-todos", later + 500)).toBe(true);
    expect(sidebarScrollHeld("tasks", later + 500)).toBe(true);
    // Any subsequent navigation clears the carried hold immediately within the 2s TTL.
    prepareNavPush("/tasks", null);
    expect(sidebarScrollHeld("tasks", later + 600)).toBe(false);
    expect(sidebarScrollHeld("personal-todos", later + 600)).toBe(false);
    // One-shot: a second carry on the same route returns false while still running replace.
    const secondReplace = vi.fn();
    expect(carrySidebarTodoScrollHold(route, secondReplace, later + 600)).toBe(false);
    expect(secondReplace).toHaveBeenCalledTimes(1);
  });

  it("binds a direct sidebar tasks hold to its nav entry and clears it on later navigation", () => {
    const route = { name: "tasks", id: "todo_direct", manager: "assistant" } as const;
    const now = Date.now();
    openSidebarTodoRoute(route, () => { prepareNavPush("/tasks/todo_direct?manager=assistant", null); });
    setCurrentNavTitle("Direct task");
    expect(sidebarScrollHeld("tasks", now + 100)).toBe(true);
    expect(sidebarScrollHeld("personal-todos", now + 100)).toBe(true);

    // A later push clears the hold immediately instead of leaking for 2s.
    prepareNavPush("/personal-todos", null);
    expect(sidebarScrollHeld("personal-todos", now + 200)).toBe(false);
    expect(sidebarScrollHeld("tasks", now + 200)).toBe(false);

    // A later replace away from the direct tasks entry also clears the hold immediately.
    openSidebarTodoRoute(route, () => { prepareNavPush("/tasks/todo_direct?manager=assistant", null); });
    expect(sidebarScrollHeld("tasks", now + 300)).toBe(true);
    prepareNavReplace("/tasks/other", null);
    expect(sidebarScrollHeld("tasks", now + 400)).toBe(false);
  });

  it("rejects redirect carry when the route differs, when navigating away before redirect, or without a sidebar open", () => {
    const route = { name: "todos", id: "todo_a" } as const;
    const noop = vi.fn();
    expect(carrySidebarTodoScrollHold(route, noop)).toBe(false);
    expect(noop).toHaveBeenCalledTimes(1);

    // Mismatched route does not carry and drops the stale bound hold.
    openSidebarTodoRoute(route, () => { prepareNavPush("/todos?id=todo_a", null); });
    expect(carrySidebarTodoScrollHold({ name: "todos", id: "todo_b" }, () => {})).toBe(false);
    expect(sidebarScrollHeld("tasks")).toBe(false);

    // Navigating away (another push) clears both the pending redirect and the active hold immediately.
    openSidebarTodoRoute(route, () => { prepareNavPush("/todos?id=todo_a", null); });
    expect(sidebarScrollHeld("tasks")).toBe(true);
    prepareNavPush("/overview", null);
    expect(sidebarScrollHeld("tasks")).toBe(false);
    expect(carrySidebarTodoScrollHold(route, () => {})).toBe(false);

    // Replacing the current entry away from /todos also clears the pending carry and hold.
    openSidebarTodoRoute(route, () => { prepareNavPush("/todos?id=todo_a", null); });
    prepareNavReplace("/tasks/other", null);
    expect(sidebarScrollHeld("tasks")).toBe(false);
    expect(carrySidebarTodoScrollHold(route, () => {})).toBe(false);

    // Replacing the destination entry after a carried redirect also clears the carried hold.
    const later = Date.now() + 5_000;
    openSidebarTodoRoute(route, () => { prepareNavPush("/todos?id=todo_a", null); });
    expect(carrySidebarTodoScrollHold(route, () => { prepareNavReplace("/tasks/todo_a", null); }, later)).toBe(true);
    expect(sidebarScrollHeld("tasks", later + 100)).toBe(true);
    prepareNavReplace("/personal-todos", null);
    expect(sidebarScrollHeld("personal-todos", later + 200)).toBe(false);
  });
});
