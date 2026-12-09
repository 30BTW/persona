// @vitest-environment jsdom
import { todoBlockerID } from "../lib/todo-wait-wire";
import { conversationID, todoID } from "../lib/ids-wire";
// Integration tests for #18345 Sub-PR 4/4: left-list parity & metadata search, keyboard triage & row menu,
// collapsible SharedBlockersStrip, 640-1279px responsive guardrails & cross-view alignment, and WAI-ARIA.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../i18n";
import type { Todo, TodoBoardProjection } from "../lib/todos";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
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

const apiMock = vi.fn(async (_path: string, _init?: unknown): Promise<unknown> => ({}));
vi.mock("../lib/api", async (orig) => ({
  ...(await orig<typeof import("../lib/api")>()),
  api: (path: string, init?: unknown) => apiMock(path, init),
}));

const { getState } = await import("../lib/store");
const { DIRECTION_TREE_PATH, resetDirectionTree } = await import("../lib/direction-tree");
const { TodosView } = await import("./Todos");
const { NewTodoDialog } = await import("../features/todos/dialogs/lazy-dialogs");
await NewTodoDialog.preload();
const { SharedBlockersStrip } = await import("../components/SharedBlockersStrip");
const { DirectionDetail } = await import("../features/external-sources/DirectionDetail");
const { Toasts } = await import("../ui/atoms");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const HOUR = 3_600_000;
const DAY = 24 * HOUR;
const iso = (agoMs: number) => new Date(Date.now() - agoMs).toISOString();

const makeTodo = (id: string, title: string, patch: Partial<Todo> = {}): Todo => ({
  id,
  title,
  created_at: iso(10 * HOUR),
  updated_at: iso(2 * HOUR),
  agents: [],
  ...patch,
});

const seed = (patch: Record<string, unknown>) =>
  Object.assign(getState() as unknown as Record<string, unknown>, patch);

const initialState = { ...getState() };

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

// #18023: the to-do type choice sits in the filter menu's first section, between its heading and the next heading.
const kindRow = (label: string) => {
  const menu = document.querySelector<HTMLElement>("[data-menu]");
  const heading = menu && [...menu.querySelectorAll<HTMLElement>('[role="presentation"]')]
    .find((el) => el.textContent?.trim() === t("todos.kind_filter_label"));
  let node: Element | null = heading ? heading.nextElementSibling : null;
  while (node && node.getAttribute("role") !== "presentation") {
    if (node.matches("button") && node.textContent?.trim() === label) return node as HTMLButtonElement;
    node = node.nextElementSibling;
  }
  return null;
};

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  apiMock.mockReset();
  apiMock.mockImplementation(async (path, init) => {
    const method = (init as { method?: string } | undefined)?.method;
    if (path === "/todos" && method === "POST") {
      const body = (init as { json?: Record<string, unknown> } | undefined)?.json ?? {};
      return {
        todo: makeTodo("created_v2", String(body.title ?? "New"), {
          item_type: body.item_type as Todo["item_type"],
          direction_id: body.direction_id as string | undefined,
          priority: body.priority as string | undefined,
          due_date: body.due_date as string | undefined,
        }),
      };
    }
    if (path === "/assistant/leaders") {
      return { leaders: [{ id: "dir_core", name: "Core Platform" }] };
    }
    if (path === "/assistant/directions" || path.includes("/external-sources/directions")) {
      return { directions: [{ id: "dir_core", name: "Core Platform" }] };
    }
    if (path === "/todos") return { todos: getState().todos };
    return {};
  });
  seed({
    ...initialState,
    todos: [],
    todosLoaded: true,
    todosSupported: true,
    todosError: null,
    assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true },
    todoBoard: null,
    boardsByManager: null,
    scopedTodoBoard: null,
    sharedBlockers: [],
    features: ["todo_seen", "todo_view"],
    sessions: {},
    interactions: [],
    answered: {},
    machines: [],
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  localStorage.clear();
  history.replaceState(null, "", "/");
  seed(initialState);
  resetDirectionTree();
  vi.restoreAllMocks();
});

describe("Sub-PR 4/4: Left list fixes, parity & metadata search (#18345)", () => {
  it("prevents single-repo repo_gate + wait duplicate cues, fixes DOT_STATE.failed, keeps overdue due on line 1, and removes overflow-hidden", async () => {
    const dupGateTodo = makeTodo("t_ci", "Fix release build", {
      item_type: "task",
      due_date: "2020-01-01",
      pr_url: "https://github.com/nwverse/persona/pull/18409",
      wait: { kind: "pr_merge", waiting_on: "PR #18409", pr_blockers: ["conflicts", "checks_failing"] },
      repo_gate: { state: "blocked_ci", target_count: 1, ready_count: 0, reference_count: 0, blocking_repo: "nwverse/persona", blocking_pr: "https://github.com/nwverse/persona/pull/18409" },
    });
    const failedTodo = makeTodo("t_failed", "Broken agent start", {
      item_type: "task",
      start_error: "node offline",
      done_at: iso(HOUR),
    });
    const personalLongProj = makeTodo("t_personal", "Buy coffee beans", {
      item_type: "personal",
      project: "very-long-project-name-for-truncation-check",
    });

    seed({ todos: [dupGateTodo, failedTodo, personalLongProj], todosV2: true });
    await act(async () => root.render(<TodosView selectedId="t_ci" />));
    await flush();

    // 1. Single-repo PR blocker appears ONCE (CI > conflict) with no duplicate badge and no overflow-hidden clipping
    const ciRow = host.querySelector<HTMLElement>('[data-todo="t_ci"]')!;
    const line2 = ciRow.querySelector<HTMLElement>('[data-testid="todo-slim-line2"]')!;
    expect(line2.className).not.toContain("overflow-hidden");
    expect(line2.querySelector('[data-testid="todo-row-repo-gate"]')).toBeNull();
    expect(line2.textContent?.match(/CI failed/g)?.length).toBe(1);

    // 2. Overdue red due date stays visible on line 1 right side even when a wait cue is present
    const line1 = ciRow.querySelector<HTMLElement>('[data-testid="todo-slim-line1"]')!;
    const dueEl = line1.querySelector<HTMLElement>('[data-testid="todo-due-compact"]')!;
    expect(dueEl).toBeTruthy();
    expect(dueEl.className).toContain("text-red");
    expect(ciRow.querySelector<HTMLElement>('[data-testid="todo-title"]')?.getAttribute("title")).toBe("Fix release build");

    // 3. Failed task renders visible error alert StatusMark (not offline hollow ring)
    const failedRow = host.querySelector<HTMLElement>('[data-todo="t_failed"]')!;
    const mark = failedRow.querySelector<HTMLElement>(".status-mark")!;
    expect(mark.dataset.state).toBe("error");
    expect(mark.dataset.shape).toBe("alert");

    // 4. personal-slim project tag carries max-w-24 truncation
    const personalProj = host.querySelector<HTMLElement>('[data-todo="t_personal"] [data-testid="todo-project-tag"]')!;
    expect(personalProj.className).toContain("max-w-24");
  });

  it("supports metadata search (PR#, direction, repo, blocker), auto-expands folded groups, and offers one-click Clear search & filters", async () => {
    const parkedPr = makeTodo("t_parked_pr", "Ship API", {
      item_type: "task",
      pr_url: "https://github.com/nwverse/persona/pull/18409",
      effective_direction_id: "dir_api",
      effective_direction_name: "API Platform",
      repo_gate: { state: "checks_pending", target_count: 1, ready_count: 0, reference_count: 0, blocking_repo: "nwverse/persona-core" },
      active_blockers: [{ id: todoBlockerID("b1"), kind: "external_pr", target_ref: "staging-gate", target_title: "Staging Release Gate", state: "active" }],
      view: { phase: "waiting", section: "waiting", reason: "parked", rank: 0 } as unknown as Todo["view"],
    });
    const doneItem = makeTodo("t_done", "Old archive task", {
      done_at: iso(5 * DAY),
      effective_direction_id: "dir_archive",
      effective_direction_name: "Legacy Archive",
    });

    const board: TodoBoardProjection = {
      status_groups: [
        { key: "waiting", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("t_parked_pr") }] },
        { key: "done", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("t_done") }] },
      ],
      direction_groups: [],
      sidebar_tree: [],
      counts: { can_wait: 0, todo: 0, cancelled: 0, needs_you: 0, in_progress: 0, pending_review: 0, waiting: 1, someday: 0, done: 1, open_total: 1 },
    };

    seed({ todos: [parkedPr, doneItem], todoBoard: board });
    await act(async () => root.render(<TodosView />));
    await flush();

    // Parked and Done start folded under todos_v2
    expect(host.querySelector('[data-todo="t_parked_pr"]')).toBeNull();
    expect(host.querySelector('[data-todo="t_done"]')).toBeNull();

    const searchInput = host.querySelector<HTMLInputElement>('input[type="search"], input[placeholder*="Search"]')!;
    const setSearch = async (value: string) => {
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(searchInput, value);
        searchInput.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await flush();
    };

    // Match by PR number (#18409) auto-expands parked section
    await setSearch("#18409");
    expect(host.querySelector('[data-todo="t_parked_pr"]')).toBeTruthy();

    // Match by direction name auto-expands done section
    await setSearch("Legacy Archive");
    expect(host.querySelector('[data-todo="t_done"]')).toBeTruthy();

    // Match by repo name and blocker title
    await setSearch("persona-core");
    expect(host.querySelector('[data-todo="t_parked_pr"]')).toBeTruthy();
    await setSearch("Staging Release Gate");
    expect(host.querySelector('[data-todo="t_parked_pr"]')).toBeTruthy();

    // Live count region announces matches
    expect(host.querySelector('[data-testid="todos-live-count"]')?.textContent).toContain("1");

    // Non-matching query with active kind filter offers one-click Clear search & filters (#18023: kind lives in the filter menu)
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="todos-filter"] button')!.click());
    await flush();
    await act(async () => kindRow(t("todos.kind_filter_todos"))!.click());
    await flush();
    await setSearch("nothing-matches-this");
    const clearBtn = host.querySelector<HTMLButtonElement>('[data-testid="todos-clear-search-filters"]')!;
    expect(clearBtn).toBeTruthy();
    expect(clearBtn.textContent).toBe(t("todos.v2_clear_search_and_filters"));
    await act(async () => clearBtn.click());
    await flush();
    expect(searchInput.value).toBe("");
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="todos-filter"] button')!.click());
    await flush();
    expect(kindRow(t("todos.kind_filter_all"))?.getAttribute("aria-checked")).toBe("true");
  });

  it("shows Smart order label, sorts By direction/project, lifts HiddenWaitingLine, and passes onSeen in direction view", async () => {
    localStorage.setItem("persona.todos.grouping", "direction");
    localStorage.setItem("persona.todos.sort", "priority");
    const lowNeedsYou = makeTodo("t_low", "Low needs decision", {
      item_type: "task",
      priority: "low",
      direction_id: "dir_a",
      ask: { outcome: "decide", verdict: "Pick one", asked_at: iso(HOUR) },
    });
    const highPersonal = makeTodo("t_high", "High personal item", {
      item_type: "personal",
      priority: "high",
      direction_id: "dir_a",
    });
    const justDone = makeTodo("t_just_done", "Delivered item", {
      item_type: "task",
      direction_id: "dir_a",
      done_at: iso(10 * 60_000),
      view: { phase: "review", section: "just_finished", reason: "finished", seen: false, rank: 0 } as unknown as Todo["view"],
    });
    const board: TodoBoardProjection = {
      status_groups: [
        { key: "needs_you", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("t_low") }] },
        { key: "todo", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("t_high") }] },
        { key: "pending_review", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("t_just_done") }] },
      ],
      direction_groups: [
        {
          direction_id: conversationID("dir_a"),
          label: "Core",
          counts: { needs_you: 1, in_progress: 0, pending_review: 1, waiting: 0, done: 2, total: 5 },
          todo_ids: [todoID("t_low"), todoID("t_high"), todoID("t_just_done")],
        },
      ],
      sidebar_tree: [],
      counts: { can_wait: 0, todo: 0, cancelled: 0, needs_you: 1, in_progress: 0, pending_review: 1, waiting: 0, someday: 0, done: 2, open_total: 3 },
    };

    seed({ todos: [lowNeedsYou, highPersonal, justDone], todoBoard: board });
    await act(async () => root.render(<TodosView />));
    await flush();

    // Priority sort places t_high before t_low in direction view
    const rows = [...host.querySelectorAll<HTMLElement>('[data-group="direction:dir_a"] [data-todo]')].map((el) => el.dataset.todo);
    expect(rows.indexOf("t_high")).toBeLessThan(rows.indexOf("t_low"));

    // Direction header shows open count alongside completed review button
    expect(host.querySelector('[data-testid="todo-direction-open-count"]')?.textContent).toBe("3");
    // SeenButton is rendered in By-direction view because onSeen is forwarded
    expect(host.querySelector('[data-todo="t_just_done"] [data-testid="todo-seen"]')).toBeTruthy();

    // Smart order label in filter/sort menu under todos_v2
    const filterBtn = host.querySelector<HTMLButtonElement>('[data-testid="todos-filter"] button')!;
    await act(async () => filterBtn.click());
    await flush();
    expect(document.body.textContent).toContain(t("todos.v2_sort_smart"));

    // Filtering to personal-only hides t_low (needs_you) -> HiddenWaitingLine shows in By-direction view
    await act(async () => kindRow(t("todos.kind_filter_todos"))!.click());
    await flush();
    expect(host.querySelector('[data-testid="todos-hidden-waiting"]')).toBeTruthy();
  });
});

describe("Sub-PR 4/4: Keyboard triage, visible row ⋯ menu & SharedBlockersStrip (#18345)", () => {
  it("supports ArrowDown/ArrowUp/j/k + Enter keyboard triage with input/dialog guards", async () => {
    const t1 = makeTodo("t1", "First item", { item_type: "personal", updated_at: iso(HOUR) });
    const t2 = makeTodo("t2", "Second item", { item_type: "personal", updated_at: iso(2 * HOUR) });
    const t3 = makeTodo("t3", "Third item", { item_type: "personal", updated_at: iso(3 * HOUR) });
    seed({ todos: [t1, t2, t3], todosV2: true });
    await act(async () => root.render(<TodosView selectedId="t1" />));
    await flush();

    const openBtn = (id: string) => host.querySelector<HTMLButtonElement>(`[data-todo="${id}"] [data-testid="todo-row-open"]`)!;
    openBtn("t1").focus();

    await act(async () => {
      openBtn("t1").dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(document.activeElement).toBe(openBtn("t2"));

    await act(async () => {
      openBtn("t2").dispatchEvent(new KeyboardEvent("keydown", { key: "j", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(document.activeElement).toBe(openBtn("t3"));

    await act(async () => {
      openBtn("t3").dispatchEvent(new KeyboardEvent("keydown", { key: "k", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(document.activeElement).toBe(openBtn("t2"));

    // Guarded when focus is inside an input
    const searchInput = host.querySelector<HTMLInputElement>('input[type="search"], input[placeholder*="Search"]')!;
    searchInput.focus();
    await act(async () => {
      searchInput.dispatchEvent(new KeyboardEvent("keydown", { key: "j", bubbles: true, cancelable: true }));
    });
    expect(document.activeElement).toBe(searchInput);

    // Visible ⋯ button opens row menu with v2 quick actions and Delete last
    const menuBtn = host.querySelector<HTMLButtonElement>('[data-todo="t2"] [data-testid="todo-row-menu-btn"]')!;
    expect(menuBtn).toBeTruthy();
    await act(async () => menuBtn.click());
    await flush();
    const menuLabels = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((m) => m.textContent?.trim());
    expect(menuLabels).toContain(t("todos.detail_change_parent"));
    expect(menuLabels[menuLabels.length - 1]).toBe(t("todos.delete_menu"));
  });

  it("caps SharedBlockersStrip to 2 with expand toggle, renders target_status dot, and clears filter on prerequisite jump", async () => {
    const onSelect = vi.fn();
    const onOpenTodo = vi.fn();
    const blockers = [
      { key: "todo:p1", kind: "todo" as const, todo_id: "p1", target_status: "needs_you" as const, label: "Prereq A", todo_ids: ["a", "b", "c"], count: 3 },
      { key: "pr:2", kind: "pull_request" as const, label: "org/repo#2", url: "https://github.com/org/repo/pull/2", todo_ids: ["a", "b"], count: 2 },
      { key: "pr:3", kind: "pull_request" as const, label: "org/repo#3", url: "https://github.com/org/repo/pull/3", todo_ids: ["c", "d"], count: 2 },
    ];
    await act(async () =>
      root.render(<SharedBlockersStrip blockers={blockers} selectedKey={null} onSelect={onSelect} onOpenTodo={onOpenTodo} />),
    );
    expect(host.querySelectorAll('[data-testid="shared-blocker-chip"]')).toHaveLength(2);
    const dot = host.querySelector<HTMLElement>('[data-testid="shared-blocker-status-dot"]')!;
    expect(dot.dataset.targetStatus).toBe("needs_you");
    expect(dot.className).toContain("bg-status-needs");

    const toggle = host.querySelector<HTMLButtonElement>('[data-testid="shared-blockers-toggle"]')!;
    expect(toggle.textContent).toContain("+1");
    await act(async () => toggle.click());
    expect(host.querySelectorAll('[data-testid="shared-blocker-chip"]')).toHaveLength(3);

    // Clicking prerequisite open button inside TodosView clears an excluding blocker filter with toast
    const p1 = makeTodo("p1", "Prereq A", { item_type: "task" });
    const a = makeTodo("a", "Blocked A", { item_type: "task" });
    const b = makeTodo("b", "Blocked B", { item_type: "task" });
    seed({
      todos: [p1, a, b],
      todosV2: true,
      sharedBlockers: [
        { key: "todo:p1", kind: "todo", todo_id: "p1", target_status: "open", label: "Prereq A", todo_ids: ["a", "b"], count: 2 },
      ],
    });
    await act(async () => root.render(<><TodosView selectedId="a" /><Toasts /></>));
    await flush();

    // Activate blocker filter (hides p1)
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="shared-blocker-chip"]')!.click());
    await flush();
    expect(host.querySelector('[data-todo="p1"]')).toBeNull();

    // Jump to prerequisite p1 -> auto-clears blocker filter and shows p1
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="shared-blocker-open-todo"]')!.click());
    await flush();
    expect(host.querySelector('[data-todo="p1"]')).toBeTruthy();
  });
});

describe("Sub-PR 4/4: Responsive guardrails, cross-view alignment & WAI-ARIA (#18345)", () => {
  it("sanitizes raw todo_... parent IDs on Board, highlights selected card, and supports radiogroup Arrow navigation", async () => {
    const child = makeTodo("t_child", "Child card", { part_of: "todo_e8acf635da201b7a", item_type: "task" });
    seed({ todos: [child], todosV2: true });
    await act(async () => root.render(<TodosView view="board" selectedId="t_child" />));
    await flush();

    const parentBadge = host.querySelector('[data-testid="board-parent-goal"]')!;
    expect(parentBadge.textContent).not.toContain("todo_e8acf635da201b7a");
    expect(parentBadge.textContent).toContain(t("todos.v2_parent_goal_fallback"));

    const selectedCard = host.querySelector<HTMLElement>('[data-testid="todos-board"] [data-todo="t_child"]')!;
    expect(selectedCard.getAttribute("aria-current")).toBe("true");
    expect(selectedCard.className).toContain("bg-accent-tint/70");

    // Board grouping radiogroup supports ArrowRight + roving tabIndex
    const projectRadio = host.querySelector<HTMLButtonElement>('[data-board-grouping="project"]')!;
    const dirRadio = host.querySelector<HTMLButtonElement>('[data-board-grouping="direction"]')!;
    expect(projectRadio.tabIndex).toBe(0);
    expect(dirRadio.tabIndex).toBe(-1);
    projectRadio.focus();
    await act(async () => {
      projectRadio.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(dirRadio.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector('[data-testid="todos-board"]')?.textContent).toContain(t("todos.v2_board_direction_explanation"));
  });

  it("enforces responsive header classes, @container detail padding, section landmarks, and NewTodoDialog v2 quick-field strip", async () => {
    const t1 = makeTodo("t1", "Main work goal", {
      item_type: "task",
      effective_direction_id: "dir_core",
      effective_direction_name: "Core Platform",
    });
    seed({ todos: [t1], todosV2: true });
    await act(async () => root.render(<TodosView selectedId="t1" />));
    await flush();

    // Responsive header guardrails: the width-sensitive Labs pill is gone; an icon-only overflow works at every width (#18023)
    expect(host.querySelector('[data-testid="todos-v2-labs-link"]')).toBeNull();
    const overflow = host.querySelector<HTMLElement>('[data-testid="todos-v2-overflow"]')!;
    expect(overflow).toBeTruthy();
    expect(overflow.querySelector("button")).toBeTruthy();
    expect(overflow.textContent).toBe("");

    // @container detail padding & landmark <section> semantics & Notes aria-label
    const detail = host.querySelector<HTMLElement>('[data-testid="todo-detail"]')!;
    expect(detail.className).toContain("@container");
    expect(host.querySelector('[data-testid="todo-detail-sticky-bar"]')?.className).toContain("@min-[36rem]:px-7");
    expect(host.querySelector('[data-testid="todo-detail-ownership"]')?.tagName).toBe("SECTION");
    expect(host.querySelector('[data-testid="todo-detail-audit-group"]')?.tagName).toBe("SECTION");
    expect(host.querySelector('[data-testid="todo-detail-notes-input"]')?.getAttribute("aria-label")).toBe(t("todos.notes_label"));

    // NewTodoDialog v2 quick-field strip submits item_type, priority, and due_date
    const newBtn = [...host.querySelectorAll<HTMLButtonElement>("header button")].find((b) =>
      b.textContent?.includes(t("todos.new_todo")),
    )!;
    await act(async () => newBtn.click());
    await flush();
    const strip = document.querySelector('[data-testid="todo-new-v2-strip"]')!;
    expect(strip).toBeTruthy();
    const titleInput = document.querySelector<HTMLInputElement>('[role="dialog"] input[type="text"]')!;
    const typeSelect = document.querySelector<HTMLSelectElement>('[data-testid="todo-new-item-type"]')!;
    const prioSelect = document.querySelector<HTMLSelectElement>('[data-testid="todo-new-priority"]')!;
    const dueInput = document.querySelector<HTMLInputElement>('[data-testid="todo-new-due-day"]')!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(titleInput, "Ship v2 quick item");
      titleInput.dispatchEvent(new Event("input", { bubbles: true }));
      typeSelect.value = "task";
      typeSelect.dispatchEvent(new Event("change", { bubbles: true }));
      prioSelect.value = "high";
      prioSelect.dispatchEvent(new Event("change", { bubbles: true }));
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(dueInput, "2026-12-15");
      dueInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const submitBtn = document.querySelector<HTMLButtonElement>('[role="dialog"] button[type="submit"]')!;
    await act(async () => submitBtn.click());
    await flush();

    const postCall = apiMock.mock.calls.find(([path, init]) => path === "/todos" && (init as { method?: string })?.method === "POST");
    expect(postCall).toBeTruthy();
    expect((postCall![1] as { json: Record<string, unknown> }).json).toMatchObject({
      title: "Ship v2 quick item",
      item_type: "task",
      priority: "high",
      due_date: "2026-12-15",
    });
  });

  it("shows the direction's projected tasks and linked sessions under todos_v2 and returns to the To-dos history entry", async () => {
    const tasks = Array.from({ length: 6 }, (_, index) => ({
      id: `projected-${index}`,
      title: `Projected task ${index + 1}`,
      state: index === 0 ? "needs_you" : "planned",
    }));
    const read = apiMock.getMockImplementation()!;
    apiMock.mockImplementation((path, init) => {
      if (path === DIRECTION_TREE_PATH) {
        return Promise.resolve({ directions: [{ id: "dir_core", name: "Core Platform", counts: { needs_you: 1 }, tasks }] });
      }
      if (path === "/assistant/directions/dir_core") {
        return Promise.resolve({ id: "dir_core", name: "Core Platform", sessions: [
          { machine_id: "m1", session_id: "linked-review", title: "Linked review", source: "owner", state: "idle" },
        ] });
      }
      return read(path, init);
    });
    seed({ features: ["direction_sessions"], todos: [], assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true } });
    history.pushState({ fromTodos: true }, "", "/todos?direction=dir_core");
    const backSpy = vi.spyOn(history, "back").mockImplementation(() => {});

    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    const summary = host.querySelector('[data-testid="direction-detail-todos-summary"]')!;
    expect([...summary.querySelectorAll("li > button > span:first-child")].map((row) => row.textContent)).toEqual(tasks.map((task) => task.title));
    expect(summary.querySelectorAll('[data-task-state="planned"]')).toHaveLength(5);
    expect(summary.textContent).toContain(t("todos.v2_header_needs_you", { count: 1 }));
    expect(host.querySelector("h1")?.textContent).toBe("Core Platform");
    expect(host.querySelector('[data-testid="direction-filed-session-row"]')?.textContent).toContain("Linked review");

    const backBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes(t("todos.back_to_list")),
    )!;
    await act(async () => backBtn.click());
    expect(backSpy).toHaveBeenCalledTimes(1);
  });

  it.each([false, true])("shows the scoped active preview with no direction tree (todos_v2=%s)", async (todosV2) => {
    const active = makeTodo("t_dir_1", "Build sync engine", { effective_direction_id: "dir_core" });
    const completed = makeTodo("t_dir_2", "Completed task", { direction_id: "dir_core", done_at: iso(HOUR) });
    const other = makeTodo("t_dir_3", "Another direction", { direction_id: "dir_other" });
    seed({ todos: [active, completed, other], assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: todosV2 } });
    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await flush();
    const summary = host.querySelector('[data-testid="direction-detail-todos-summary"]')!;
    expect([...summary.querySelectorAll("li")].map((row) => row.textContent)).toEqual([active.title]);
  });
});
