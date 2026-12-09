// @vitest-environment jsdom
import { conversationID, todoID } from "../lib/ids-wire";
import { act } from "react";
import { describe, expect, it } from "vitest";
import type { Todo, TodoBoardProjection } from "../lib/todos";
import { flush, host, HOUR, iso, openFilterMenu, patchAssistant, render, remountRoot, root, t, view, visibleTodoIds } from "../features/todos/testdata/render-todos-v2";

describe("TodosView under todos_v2 Labs toggle (#14642)", () => {
  it("renders identically to legacy when todos_v2 is false or omitted by an older Hub", async () => {
    await render({ todosV2: undefined, selectedId: "personal_plain" });
    expect(host.querySelector("[data-testid=todos-kind-filter]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-project-tag]")).toBeNull();
    const legacyHtml = host.querySelector("[data-testid=todos-list-column]")?.innerHTML;
    const legacySelectOption = host.querySelector<HTMLOptionElement>("[data-testid=todo-plan-project] option[value='']")?.textContent;
    expect(legacySelectOption).toBe(t("todos.project_none"));

    await act(async () => root.unmount());
    remountRoot();
    await render({ todosV2: false, selectedId: "personal_plain" });
    expect(host.querySelector("[data-testid=todos-kind-filter]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-project-tag]")).toBeNull();
    expect(host.querySelector("[data-testid=todos-list-column]")?.innerHTML).toBe(legacyHtml);
  });

  it("shows both kinds despite a saved type filter and offers due filtering and ordering", async () => {
    localStorage.setItem("persona.todos.kindFilter", "tasks");
    await render({ todosV2: true });
    expect(visibleTodoIds()).toEqual(["task_supervised", "task_agent", "personal_plain", "personal_proj"]);
    expect(host.querySelector("[data-testid=todos-summary]")).toBeNull();
    expect(host.querySelector("[data-testid=todos-header-attention]")?.getAttribute("data-count")).toBe("1");
    await openFilterMenu();
    expect(document.querySelector("[data-menu]")?.textContent).toContain(t("todos.filter_today"));
    expect(document.querySelector("[data-menu]")?.textContent).toContain(t("todos.sort_by"));
    expect(document.querySelectorAll('[data-menu] [role="presentation"]')).toHaveLength(2);
  });

  it("shows assigned project tags while omitting empty Uncategorized placeholders under todos_v2=true", async () => {
    await render({ todosV2: true, selectedId: "personal_plain" });
    // Assigned projects render their tag
    expect(host.querySelector('[data-todo="personal_proj"] [data-testid="todo-project-tag"]')?.textContent).toBe("Operations");
    expect(host.querySelector('[data-todo="task_agent"] [data-testid="todo-project-tag"]')?.textContent).toBe("Persona Core");
    // Unassigned rows have no project tag and no Uncategorized / None placeholder
    expect(host.querySelector('[data-todo="personal_plain"] [data-testid="todo-project-tag"]')).toBeNull();
    expect(host.querySelector('[data-todo="task_supervised"] [data-testid="todo-project-tag"]')).toBeNull();
    expect(host.querySelector('[data-todo="personal_plain"]')?.textContent).not.toContain(t("todos.project_none"));
    expect(host.querySelector('[data-todo="personal_plain"]')?.textContent).not.toContain(t("lib-todo-tree.unsorted"));
    // Detail project select keeps a visible localized None option label (#17696)
    const emptyOption = host.querySelector<HTMLOptionElement>("[data-testid=todo-plan-project] option[value='']");
    expect(emptyOption?.textContent).toBe(t("todos.project_none"));

    // Folder grouping: named project headers remain, while Unsorted header is omitted
    await act(async () => root.unmount());
    remountRoot();
    await render({ todosV2: true, grouping: "folder" });
    const groups = [...host.querySelectorAll<HTMLElement>('[data-testid="todo-group"]')];
    const unsortedGroup = groups.find((el) => el.dataset.group === "todos-project:\u0000");
    expect(unsortedGroup).toBeTruthy();
    expect(unsortedGroup?.querySelector("button[aria-expanded]")).toBeNull();
    expect(unsortedGroup?.textContent).not.toContain(t("lib-todo-tree.unsorted"));
    const namedGroup = groups.find((el) => el.dataset.group === "todos-kb:persona");
    expect(namedGroup?.querySelector("button[aria-expanded]")?.textContent).toContain("Persona Core");
  });

  it("immediately reverts to standard view when todos_v2 is switched off", async () => {
    await render({ todosV2: true });
    expect(host.querySelector('[data-todo="personal_proj"] [data-testid="todo-project-tag"]')).toBeTruthy();

    // Disable todos_v2 in store -> immediate rollback without reload or migration
    await act(async () => patchAssistant({ todos_v2: false }));
    await flush();
    expect(host.querySelector("[data-testid=todo-project-tag]")).toBeNull();
    expect(visibleTodoIds()).toEqual(["task_supervised", "task_agent", "personal_plain", "personal_proj", "task_done"]);
  });

  it("stays off when assistant payload belongs to a different manager", async () => {
    await render({ todosV2: true, assistantManager: "other-manager" });
    expect(host.querySelector("[data-testid=todo-project-tag]")).toBeNull();
  });
});

describe("TodosView server-owned board projection consumption (#15800)", () => {
  const boardTodos: Todo[] = [
    {
      id: "order_second",
      title: "Second by client timestamp",
      created_at: iso(20 * HOUR),
      updated_at: iso(20 * HOUR),
      view: view("needs_you", "owner_decides", "needs_you", 2),
    },
    {
      id: "order_first",
      title: "First by client timestamp",
      created_at: iso(1 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("needs_you", "owner_decides", "needs_you", 0),
    },
    {
      id: "goal_parent",
      title: "Launch Q4 Milestone",
      direction_id: "dir-platform",
      created_at: iso(5 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("working", "agent_running", "working", 0),
    },
    {
      id: "goal_child_folded",
      title: "Hidden folded subtask",
      part_of: "goal_parent",
      direction_id: "dir-platform",
      created_at: iso(4 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("working", "agent_running", "working", 1),
    },
    {
      id: "goal_child_surfaced",
      title: "Blocked child needing approval",
      part_of: "goal_parent",
      direction_id: "dir-platform",
      created_at: iso(3 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("needs_you", "owner_decides", "needs_you", 1),
    },
  ];

  // Deliberately order `order_second` before `order_first` and give `counts.needs_you = 9`
  // so the test proves TodosView renders directly from server `board` instead of re-deriving locally.
  const serverBoard: TodoBoardProjection = {
    status_groups: [
      {
        key: "needs_you",
        total_count: 3,
        visible_count: 3,
        entries: [
          { todo_id: todoID("order_second") },
          { todo_id: todoID("goal_child_surfaced") },
          { todo_id: todoID("order_first") },
        ],
      },
      {
        key: "in_progress",
        total_count: 2,
        visible_count: 1,
        entries: [
          {
            todo_id: todoID("goal_parent"),
            folded_child_ids: [todoID("goal_child_folded")],
            surfaced_child_ids: [todoID("goal_child_surfaced")],
            folded_count: 1,
          },
        ],
      },
    ],
    direction_groups: [
      {
        direction_id: conversationID("dir-platform"),
        label: "Platform Server Label",
        counts: { needs_you: 1, in_progress: 2, pending_review: 0, waiting: 0, done: 0, total: 3 },
        todo_ids: [todoID("goal_child_surfaced"), todoID("goal_parent"), todoID("goal_child_folded")],
      },
      {
        direction_id: conversationID(""),
        counts: { needs_you: 2, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 2 },
        todo_ids: [todoID("order_second"), todoID("order_first")],
      },
    ],
    sidebar_tree: [],
    counts: { can_wait: 0, todo: 0, cancelled: 0,
      needs_you: 9,
      in_progress: 2,
      pending_review: 0,
      waiting: 0,
      someday: 0,
      done: 0,
      open_total: 11,
    },
  };

  it("strictly renders status sections, goal folding, surfaced blockers, and header count from server board under todos_v2=true", async () => {
    await render({ todos: boardTodos, todoBoard: serverBoard, todosV2: true, grouping: "status" });

    const sections = host.querySelector("[data-testid=todos-sections]")!;
    expect(sections.getAttribute("data-todo-source")).toBe("board");

    // Header attention count reads directly from board.counts.needs_you (9)
    expect(host.querySelector("[data-testid=todos-header-attention]")?.getAttribute("data-count")).toBe("9");

    // Waiting (needs_you) section renders in exact server order: order_second, goal_child_surfaced, order_first
    const waitingSection = host.querySelector('[data-testid=todo-section][data-section="waiting"]')!;
    const waitingIds = [...waitingSection.querySelectorAll("[data-todo]")].map((el) => el.getAttribute("data-todo"));
    expect(waitingIds).toEqual(["order_second", "goal_child_surfaced", "order_first"]);

    // Working (in_progress) section keeps goal_parent visible and folds goal_child_folded
    const workingSection = host.querySelector('[data-testid=todo-section][data-section="working"]')!;
    const workingIds = [...workingSection.querySelectorAll("[data-todo]")].map((el) => el.getAttribute("data-todo"));
    expect(workingIds).toEqual(["goal_parent"]);
    expect(workingSection.textContent).not.toContain("Hidden folded subtask");
  });

  it("renders direction grouping directly from server board.direction_groups under todos_v2=true", async () => {
    await render({ todos: boardTodos, todoBoard: serverBoard, todosV2: true, grouping: "direction" });

    const groups = [...host.querySelectorAll("[data-testid=todo-group]")];
    expect(groups.map((el) => el.getAttribute("data-group"))).toEqual([
      "direction:dir-platform",
      "direction:secretary",
    ]);
    expect(groups[0]!.textContent).toContain("Platform Server Label");
    // Under #16939, same-direction children nest under their parent goal (expanded by default),
    // preserving the children's relative server order.
    const platformIds = [...groups[0]!.querySelectorAll("[data-todo]")].map((el) => el.getAttribute("data-todo"));
    expect(platformIds).toEqual(["goal_parent", "goal_child_surfaced", "goal_child_folded"]);
    const nestedChildren = groups[0]!.querySelector('[data-testid="todo-goal-children"][data-parent="goal_parent"]')!;
    expect(nestedChildren).toBeTruthy();
    expect([...nestedChildren.querySelectorAll("[data-todo]")].map((el) => el.getAttribute("data-todo"))).toEqual([
      "goal_child_surfaced",
      "goal_child_folded",
    ]);
  });

  it("ignores server board completely when todos_v2 is false (100% legacy behavior)", async () => {
    await render({ todos: boardTodos, todoBoard: serverBoard, todosV2: false, grouping: "status" });

    const sections = host.querySelector("[data-testid=todos-sections]")!;
    expect(sections.getAttribute("data-todo-source")).not.toBe("board");
    expect(host.querySelector("[data-testid=todos-header-attention]")?.getAttribute("data-count")).not.toBe("9");
    expect(host.querySelector("[data-testid=todos-summary]")).toBeNull();
    // Legacy path keeps folded child unfolded at top level in working
    const workingSection = host.querySelector('[data-testid=todo-section][data-section="working"]')!;
    expect(workingSection.textContent).toContain("Hidden folded subtask");
  });

  it("falls back cleanly to client goal folding when todos_v2=true and server omits board (older Hub)", async () => {
    await render({ todos: boardTodos, todoBoard: null, todosV2: true, grouping: "status" });

    const sections = host.querySelector("[data-testid=todos-sections]")!;
    expect(sections.getAttribute("data-todo-source")).toBe("view");
    // Client fallback still folds goal_child_folded under goal_parent
    const workingSection = host.querySelector('[data-testid=todo-section][data-section="working"]')!;
    expect(workingSection.textContent).not.toContain("Hidden folded subtask");
  });
});
