// @vitest-environment jsdom
import { conversationID, todoID } from "../../../lib/ids-wire";
import { todoRepositoryID } from "../../../lib/todo-wait-wire";
import { act } from "react";
import { describe, expect, it } from "vitest";
import type { Todo, TodoBoardProjection } from "../../../lib/todos";
import { api, clickKind, flush, host, HOUR, iso, kbProjects, kindMenuRows, menuRowByText, NOW, openFilterMenu, patchAssistant, render, remountRoot, root, sampleTodos, seed, t, testBoard, TodosView, view, visibleTodoIds } from "../testdata/render-todos-v2";

describe("TodosView goal folding and blocker surfacing under todos_v2 (#14661)", () => {
  const goalTodos: Todo[] = [
    // Top-level personal goal
    {
      id: "goal_ship",
      title: "Launch Q4 release",
      audience: "human",
      created_at: iso(8 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("working", "agent_running", "working", 0),
    },
    // Non-urgent child task: working
    {
      id: "child_work",
      title: "Build release artifacts",
      part_of: "goal_ship",
      audience: "autonomous",
      agents: [{ machine_id: "m1", session_id: "s-work", linked_at: iso(2 * HOUR) }],
      created_at: iso(6 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("working", "agent_running", "working", 1),
    },
    // Non-urgent child task: completed
    {
      id: "child_done",
      title: "Freeze release branch",
      part_of: "goal_ship",
      audience: "autonomous",
      created_at: iso(7 * HOUR),
      updated_at: iso(3 * HOUR),
      done_at: iso(3 * HOUR),
      view: view("done", "closed", "done", 0),
    },
    // Urgent child task: needs_you (blocker)
    {
      id: "child_blocker",
      title: "Approve production cutover",
      part_of: "goal_ship",
      audience: "autonomous",
      supervision: { supervisor: "main", state: "needs_user" },
      ask: { verdict: "Ready to cut over?", asked_at: iso(1 * HOUR), outcome: "decide", recommend: "Proceed" },
      created_at: iso(5 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("needs_you", "owner_decides", "needs_you", 0),
    },
    // Standalone top-level personal to-do
    {
      id: "solo_todo",
      title: "Send release announcement",
      audience: "human",
      created_at: iso(4 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("todo", "rest", "todo", 0),
    },
  ];

  it("keeps legacy flat DOM and counts pixel-identical when todos_v2 is false or omitted", async () => {
    await render({ todos: goalTodos, todosV2: undefined, selectedId: "goal_ship" });
    expect(host.querySelector("[data-testid=todo-goal-toggle]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-parent-goal]")).toBeNull();
    const legacyHtml = host.querySelector("[data-testid=todos-list-column]")?.innerHTML;
    const legacyIds = visibleTodoIds();
    expect(legacyIds).toEqual(["child_blocker", "goal_ship", "child_work", "solo_todo", "child_done"]);

    await act(async () => root.unmount());
    remountRoot();
    await render({ todos: goalTodos, todosV2: false, selectedId: "goal_ship" });
    expect(host.querySelector("[data-testid=todo-goal-toggle]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-parent-goal]")).toBeNull();
    expect(host.querySelector("[data-testid=todos-list-column]")?.innerHTML).toBe(legacyHtml);
  });

  it("folds non-urgent children, shows done/total progress & inline expand without opening detail, and surfaces needs_you blocker at top", async () => {
    await render({ todos: goalTodos, todosV2: true, selectedId: "solo_todo" });

    // Non-urgent children (child_work, child_done) are folded; blocker surfaces in waiting (`needs_you`)
    expect(visibleTodoIds()).toEqual(["child_blocker", "goal_ship", "solo_todo"]);

    // Waiting section holds the surfaced blocker with parent goal hint
    const waitingSec = host.querySelector<HTMLElement>('[data-testid="todo-section"][data-section="waiting"]');
    expect(waitingSec?.querySelector('[data-todo="child_blocker"]')).toBeTruthy();
    expect(waitingSec?.querySelector('[data-todo="child_blocker"] [data-testid="todo-parent-goal"]')?.textContent).toContain("Launch Q4 release");

    // Parent goal row shows compact 1/3 progress, blocked indicator, and accessible toggle
    const parentRow = host.querySelector<HTMLElement>('[data-todo="goal_ship"]')!;
    const toggle = parentRow.querySelector<HTMLButtonElement>('[data-testid="todo-goal-toggle"]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(toggle.className).toContain("touch-hit");
    expect(parentRow.querySelector('[data-testid="todo-goal-progress"]')?.textContent).toBe("1/3");
    expect(parentRow.querySelector('[data-testid="todo-goal-blocked"]')?.textContent).toBe(t("todos.goal_blocked", { count: 1 }));
    expect(host.querySelector('[data-testid="todo-goal-children"]')).toBeNull();

    // Clicking toggle expands inline children WITHOUT changing the selected detail (solo_todo stays selected)
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector('[data-todo="solo_todo"] [data-testid="todo-row-open"]')?.getAttribute("aria-current")).toBe("true");
    expect(parentRow.querySelector('[data-testid="todo-row-open"]')?.getAttribute("aria-current")).toBeNull();

    const childrenBox = host.querySelector<HTMLElement>('[data-testid="todo-goal-children"][data-parent="goal_ship"]')!;
    expect(childrenBox).toBeTruthy();
    const childIds = [...childrenBox.querySelectorAll<HTMLElement>("[data-todo]")].map((el) => el.dataset.todo);
    expect(childIds).toEqual(["child_blocker", "child_work", "child_done"]);

    // Clicking toggle again collapses children
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-testid="todo-goal-children"]')).toBeNull();
  });

  it.each(["status", "folder", "direction"] as const)("selects the same visible rows from the %s header and keyboard", async (grouping) => {
    const parent: Todo = { id: "parent", title: "Release plan", project: "ops", created_at: iso(3 * HOUR), updated_at: iso(HOUR) };
    const child: Todo = { ...parent, id: "child", title: "Release notes", part_of: parent.id };
    const board = testBoard([parent, child]);
    board.direction_groups = [{
      direction_id: conversationID("dir-release"), label: "Release", todo_ids: [todoID(parent.id), todoID(child.id)],
      counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 2 },
    }];
    await render({ todos: [parent, child], grouping, todosV2: true, todoBoard: grouping === "direction" ? board : null });
    const q = (testId: string) => host.querySelector<HTMLButtonElement>(`[data-testid="${testId}"]`)!;
    const click = async (testId: string) => {
      await act(async () => q(testId).click());
      await flush();
    };
    const selected = () => host.querySelector('[data-testid="todos-bulk-status"]')?.textContent;
    await click("todos-bulk-toggle");
    const goal = q("todo-goal-toggle");
    if (goal.getAttribute("aria-expanded") === "true") await click("todo-goal-toggle");
    expect(visibleTodoIds()).toEqual([parent.id]);
    await click("todo-bulk-section");
    expect(selected()).toBe(t("todos.bulk_selected", { count: 1 }));
    await click("todo-bulk-section");
    await act(async () => window.dispatchEvent(new KeyboardEvent("keydown", { key: "a", ctrlKey: true, bubbles: true })));
    expect(selected()).toBe(t("todos.bulk_selected", { count: 1 }));

    await click("todo-goal-toggle");
    expect(visibleTodoIds()).toEqual([parent.id, child.id]);
    expect(q("todo-bulk-section").dataset.state).toBe("some");
    await click("todo-bulk-section");
    expect(selected()).toBe(t("todos.bulk_selected", { count: 2 }));
  });

  it("does not echo a direction's one Needs you item as an unlabeled total", async () => {
    const todo: Todo = { id: "check", title: "Check the release", created_at: iso(3 * HOUR), updated_at: iso(HOUR) };
    const board = testBoard([todo]);
    board.direction_groups = [{
      direction_id: conversationID("dir-release"), label: "Release", todo_ids: [todoID(todo.id)],
      counts: { needs_you: 1, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 1 },
    }];
    await render({ todos: [todo], grouping: "direction", todosV2: true, todoBoard: board });
    const header = host.querySelector('[data-group="direction:dir-release"] button[aria-expanded]');
    expect(header?.querySelector("[data-direction-counts]")?.textContent).toContain("1");
    expect(header?.querySelector("[data-testid=todo-direction-open-count]")).toBeNull();
  });

  it("lets a user temporarily fold a search-expanded section and restores the saved fold afterward", async () => {
    const parent: Todo = { id: "parent", title: "Release plan", project: "ops", created_at: iso(3 * HOUR), updated_at: iso(HOUR) };
    const child: Todo = { ...parent, id: "child", title: "Release notes", part_of: parent.id };
    await render({ todos: [parent, child], todosV2: true, grouping: "folder" });
    const header = () => host.querySelector<HTMLButtonElement>('[data-testid=todo-group] button[aria-expanded]')!;
    const search = host.querySelector<HTMLInputElement>(`input[placeholder="${t("todos.search_placeholder")}"]`)!;
    const query = async (value: string) => {
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, value);
        search.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await flush();
    };
    expect(visibleTodoIds()).toEqual([parent.id, child.id]);
    await act(async () => header().click());
    expect(visibleTodoIds()).toEqual([]);
    await query("Release");
    expect(visibleTodoIds()).toEqual([parent.id, child.id]);
    await act(async () => header().click());
    expect(visibleTodoIds()).toEqual([]);
    await act(async () => header().click());
    expect(visibleTodoIds()).toEqual([parent.id, child.id]);
    await query("");
    expect(visibleTodoIds()).toEqual([]);
    await query("Release");
    expect(visibleTodoIds()).toEqual([parent.id, child.id]);
  });

  it("interoperates with All / To-dos / Tasks filter and reverts immediately when todos_v2 is switched off", async () => {
    await render({ todos: goalTodos, todosV2: true });
    expect(visibleTodoIds()).toEqual(["child_blocker", "goal_ship", "solo_todo"]);

    // Under Tasks filter, personal parent goal_ship is excluded -> its task children stay visible as top-level rows (child_done is inside folded Done)
    // and retain their parent goal hint (#16939) so parent context is never lost when filtered.
    await clickKind(t("todos.kind_filter_tasks"));
    expect(visibleTodoIds()).toEqual(["child_blocker", "child_work"]);
    expect(host.querySelector('[data-testid="todo-section"][data-section="done"]')?.getAttribute("data-todos")).toBe("1");
    expect(host.querySelector('[data-todo="child_blocker"] [data-testid="todo-parent-goal"]')?.textContent).toContain("Launch Q4 release");
    expect(host.querySelector('[data-todo="child_work"] [data-testid="todo-parent-goal"]')?.textContent).toContain("Launch Q4 release");
    expect(host.querySelector('[data-testid="todo-goal-toggle"]')).toBeNull();

    // Under To-dos filter, task children are excluded -> personal parent renders without a fold toggle
    await clickKind(t("todos.kind_filter_todos"));
    expect(visibleTodoIds()).toEqual(["goal_ship", "solo_todo"]);
    expect(host.querySelector('[data-testid="todo-goal-toggle"]')).toBeNull();

    // Back to All -> goal folding resumes
    await clickKind(t("todos.kind_filter_all"));
    expect(visibleTodoIds()).toEqual(["child_blocker", "goal_ship", "solo_todo"]);

    // Switching todos_v2 off reverts immediately to flat list with zero migration
    await act(async () => patchAssistant({ todos_v2: false }));
    await flush();
    expect(host.querySelector('[data-testid="todo-goal-toggle"]')).toBeNull();
    expect(host.querySelector('[data-testid="todo-parent-goal"]')).toBeNull();
    expect(visibleTodoIds()).toEqual(["child_blocker", "goal_ship", "child_work", "solo_todo", "child_done"]);
  });

  it("gates the detail view Target Repo / Reference Repo matrix on todos_v2 and reverts immediately when switched off", async () => {
    const repoSet = {
      schema_version: 1,
      manager: "assistant",
      todo_id: "task_agent",
      revision: 1,
      repositories: [
        {
          repo_id: "docs",
          requested_ref: { kind: "branch", value: "docs/v2" },
          source_snapshot: {
            identity: { provider: "github", instance_url: "https://github.com", path: "example/docs", canonical_url: "https://github.com/example/docs" },
            clone_url: "https://github.com/example/docs",
            transport_origin: "canonical_default",
            catalog_revision: 1,
          },
          links: [{ kind: "issue", number: "5", canonical_url: "https://github.com/example/docs/issues/5", role: "reference" }],
        },
        {
          repo_id: "web",
          requested_ref: { kind: "default" },
          source_snapshot: {
            identity: { provider: "github", instance_url: "https://github.com", path: "example/web", canonical_url: "https://github.com/example/web" },
            clone_url: "https://github.com/example/web",
            transport_origin: "canonical_default",
            catalog_revision: 1,
          },
          links: [{ kind: "pull_request", number: "12", canonical_url: "https://github.com/example/web/pull/12", role: "delivery" }],
        },
      ],
    };
    api.mockImplementation(async (path: string) => {
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos/task_agent/repositories") return repoSet;
      return {};
    });

    await render({ todos: sampleTodos, todosV2: true, selectedId: "task_agent" });
    const matrix = host.querySelector("[data-repo-matrix]");
    expect(matrix).toBeTruthy();
    const rows = [...matrix!.querySelectorAll<HTMLElement>("[data-repository-row]")];
    expect(rows.map((r) => r.dataset.repoRole)).toEqual(["target", "reference"]);
    expect(matrix!.querySelector('[data-repo-role-badge="target"]')?.textContent).toBe(t("task-repositories.role_target"));
    expect(matrix!.querySelector('[data-repo-role-badge="reference"]')?.textContent).toBe(t("task-repositories.role_reference"));

    await act(async () => patchAssistant({ todos_v2: false }));
    await flush();
    expect(host.querySelector("[data-repo-matrix]")).toBeNull();
    expect(host.querySelector("[data-repo-role-badge]")).toBeNull();
  });
});

describe("TodosView shared external blockers strip under todos_v2 (#14728)", () => {
  const sampleBlockers = [
    {
      key: "pull_request:https://github.com/example/core/pull/42",
      kind: "pull_request",
      label: "example/core#42",
      url: "https://github.com/example/core/pull/42",
      todo_ids: ["task_agent", "task_supervised"],
      count: 2,
    },
    {
      key: "target:staging deploy",
      kind: "external_target",
      label: "staging deploy",
      todo_ids: ["personal_proj", "task_agent"],
      count: 2,
    },
  ];

  const stripEl = () => host.querySelector<HTMLElement>("[data-testid=todos-shared-blockers]");
  const chips = () => [...host.querySelectorAll<HTMLButtonElement>("[data-testid=shared-blocker-chip]")];

  it("renders no shared blockers DOM when todos_v2 is false or omitted, even if shared_blockers exists", async () => {
    await render({ todosV2: undefined, sharedBlockers: sampleBlockers });
    expect(stripEl()).toBeNull();
    const legacyHtml = host.querySelector("[data-testid=todos-list-column]")?.innerHTML;

    await act(async () => root.unmount());
    remountRoot();
    await render({ todosV2: false, sharedBlockers: sampleBlockers });
    expect(stripEl()).toBeNull();
    expect(host.querySelector("[data-testid=todos-list-column]")?.innerHTML).toBe(legacyHtml);
  });

  it("renders nothing under todos_v2=true when shared_blockers is empty or absent", async () => {
    await render({ todosV2: true, sharedBlockers: [] });
    expect(stripEl()).toBeNull();
  });

  it("renders blocker labels, counts, and safe external links, and filters tasks on click with toggle and clear", async () => {
    await render({ todosV2: true, sharedBlockers: sampleBlockers });
    expect(stripEl()).toBeTruthy();

    const list = chips();
    expect(list).toHaveLength(2);
    expect(list[0].textContent).toContain("example/core#42");
    expect(list[0].textContent).toContain(t("todos.shared_blockers_count", { count: 2 }));
    expect(list[0].getAttribute("aria-pressed")).toBe("false");

    // External link renders only for valid http(s) URL, never nested inside the filter button
    const links = [...host.querySelectorAll<HTMLAnchorElement>("[data-testid=shared-blocker-link]")];
    expect(links).toHaveLength(1);
    expect(links[0].getAttribute("href")).toBe("https://github.com/example/core/pull/42");
    expect(links[0].getAttribute("target")).toBe("_blank");
    expect(links[0].getAttribute("rel")).toBe("noopener noreferrer");
    expect(links[0].closest("button")).toBeNull();
    expect(host.querySelector("[data-testid=shared-blockers-clear]")).toBeNull();

    // Click first blocker -> filters list to its todo_ids
    await act(async () => list[0].click());
    await flush();
    expect(list[0].getAttribute("aria-pressed")).toBe("true");
    expect(visibleTodoIds()).toEqual(["task_supervised", "task_agent"]);
    expect(host.querySelector("[data-testid=shared-blockers-clear]")).toBeTruthy();

    // Click same blocker again -> toggles off and restores all rows (Done remains folded under todos_v2)
    await act(async () => list[0].click());
    await flush();
    expect(list[0].getAttribute("aria-pressed")).toBe("false");
    expect(visibleTodoIds()).toEqual(["task_supervised", "task_agent", "personal_plain", "personal_proj"]);

    // Click second blocker, then click Clear filter button -> restores all rows
    await act(async () => chips()[1].click());
    await flush();
    expect(visibleTodoIds()).toEqual(["task_agent", "personal_proj"]);
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=shared-blockers-clear]")!.click());
    await flush();
    expect(visibleTodoIds()).toEqual(["task_supervised", "task_agent", "personal_plain", "personal_proj"]);
  });

  it("auto-clears selection when the selected blocker disappears after refresh, and reverts when todos_v2 is switched off", async () => {
    await render({ todosV2: true, sharedBlockers: sampleBlockers });
    await act(async () => chips()[0].click());
    await flush();
    expect(visibleTodoIds()).toEqual(["task_supervised", "task_agent"]);

    // Refresh drops the selected blocker -> automatically exits filter instead of deadlocking empty
    await act(async () => {
      seed({ sharedBlockers: [sampleBlockers[1]] });
      root.render(<TodosView />);
    });
    await flush();
    expect(visibleTodoIds()).toEqual(["task_supervised", "task_agent", "personal_plain", "personal_proj"]);
    expect(host.querySelector("[data-testid=shared-blockers-clear]")).toBeNull();

    // Re-select remaining blocker, then turn todos_v2 off -> immediate rollback
    await act(async () => chips()[0].click());
    await flush();
    expect(visibleTodoIds()).toEqual(["task_agent", "personal_proj"]);

    await act(async () => patchAssistant({ todos_v2: false }));
    await flush();
    expect(stripEl()).toBeNull();
    expect(visibleTodoIds()).toEqual(["task_supervised", "task_agent", "personal_plain", "personal_proj", "task_done"]);
  });
});

describe("TodosView slim header & left pane under todos_v2 (#14830)", () => {
  const slimTodos: Todo[] = [
    {
      id: "task_decision",
      title: "Approve database cutover",
      priority: "high",
      direction_id: "dir-platform",
      supervision: { supervisor: "main", state: "needs_user" },
      ask: { verdict: "Proceed with blue-green swap?", asked_at: iso(1 * HOUR), outcome: "decide", recommend: "Proceed" },
      created_at: iso(4 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("needs_you", "owner_decides", "needs_you", 0),
    },
    {
      id: "task_pr_working",
      title: "Ship slim left pane",
      priority: "high",
      direction_id: "dir-platform",
      pr_url: "https://github.com/nwverse/persona/pull/14830",
      agents: [{ machine_id: "m1", session_id: "s-run", linked_at: iso(2 * HOUR) }],
      created_at: iso(5 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("working", "agent_running", "working", 0),
    },
    {
      id: "personal_due",
      title: "Renew passport",
      audience: "human",
      priority: "high",
      due_date: "2026-12-10",
      created_at: iso(6 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("todo", "rest", "todo", 0),
    },
    {
      id: "task_parked",
      title: "Wait for upstream review",
      supervision: {
        supervisor: "main",
        state: "parked",
        parked: { reason: "Waiting on CI mirror", until: new Date(NOW + 24 * HOUR).toISOString(), waiting_on: "external_event", count: 1 },
      },
      created_at: iso(8 * HOUR),
      updated_at: iso(3 * HOUR),
      view: view("parked", "parked", "parked", 0),
    },
    {
      id: "task_recent_done",
      title: "Publish release notes",
      audience: "autonomous",
      created_at: iso(10 * HOUR),
      updated_at: iso(1 * HOUR),
      done_at: iso(1 * HOUR),
      view: view("done", "closed", "done", 0),
    },
  ];

  it("keeps header, list width, toolbar, and rows 100% pixel-identical when todos_v2 is false or omitted", async () => {
    await render({ todos: slimTodos, todosV2: undefined, selectedId: "personal_due" });
    expect(host.querySelector("[data-testid=todos-header-attention]")).toBeNull();
    expect(host.querySelector("[data-testid=todos-v2-overflow]")).toBeNull();
    expect(host.querySelector("[data-testid=todos-v2-labs-link]")).toBeNull();
    expect(host.querySelector("[data-testid=todos-v2-toolbar]")).toBeNull();
    expect(host.querySelector("[data-todo-row-layout]")).toBeNull();
    expect(host.querySelector("[data-testid=todos-list-column]")?.className).toContain("md:w-[380px]");
    const normalizeReactIds = (html: string | undefined) => html?.replace(/_r_[0-9a-z]+_/g, "_r_ID_");
    const legacyHeader = host.querySelector("header")?.innerHTML;
    const legacyList = normalizeReactIds(host.querySelector("[data-testid=todos-list-column]")?.innerHTML);

    await act(async () => root.unmount());
    remountRoot();
    await render({ todos: slimTodos, todosV2: false, selectedId: "personal_due" });
    expect(host.querySelector("header")?.innerHTML).toBe(legacyHeader);
    expect(normalizeReactIds(host.querySelector("[data-testid=todos-list-column]")?.innerHTML)).toBe(legacyList);
  });

  it("renders slim header with needs-you pill & overflow Labs menu, narrow single-row toolbar, 1–2 line rows preserving subtle priority & decisions, and folded parked/done sections", async () => {
    await render({
      todos: slimTodos,
      todosV2: true,
      leaders: ["dir-platform"],
      conversations: [{ machine_id: "m1", session_id: "dir-platform", title: "Platform" }],
    });

    // 1. De-duplicated header: no 5-part summary, concise needs-you pill, Labs · v2 folded into the header's ⋯ menu
    expect(host.querySelector("[data-testid=todos-summary]")).toBeNull();
    const attention = host.querySelector("[data-testid=todos-header-attention]");
    expect(attention?.getAttribute("data-count")).toBe("1");
    expect(attention?.textContent).toContain(t("todos.v2_header_needs_you", { count: 1 }));
    expect(host.querySelector("[data-testid=todos-v2-labs-link]")).toBeNull();
    const overflow = host.querySelector("[data-testid=todos-v2-overflow]")!;
    expect(overflow).toBeTruthy();
    // The badge's permanent pill is gone; the Settings › Labs destination lives in the overflow menu (#18023).
    expect(host.querySelector("header")?.textContent).not.toContain(t("todos.v2_labs_badge"));
    await act(async () => overflow.querySelector("button")!.click());
    await flush();
    const labsItem = menuRowByText(t("todos.v2_labs_badge"))!;
    expect(labsItem).toBeTruthy();
    expect(labsItem.textContent).toContain(t("todos.v2_labs_badge"));
    expect(labsItem.textContent).toContain(t("todos.v2_labs_badge_hint"));
    await act(async () => document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    await flush();
    expect(menuRowByText(t("todos.v2_labs_badge"))).toBeNull();

    // 2. Fluid narrowed left column & single-row compact toolbar (#18023: type filter folded into the filter menu)
    const listCol = host.querySelector<HTMLElement>("[data-testid=todos-list-column]")!;
    expect(listCol.className).toContain("md:w-[clamp(280px,34%,368px)]");
    const toolbar = host.querySelector("[data-testid=todos-v2-toolbar]")!;
    expect(toolbar).toBeTruthy();
    expect(toolbar.querySelector("[data-testid=todos-kind-filter]")).toBeNull();
    await openFilterMenu();
    expect(kindMenuRows().map((b) => b.textContent?.trim())).toEqual([
      t("todos.kind_filter_all"),
      t("todos.kind_filter_todos"),
      t("todos.kind_filter_tasks"),
    ]);
    await clickKind(t("todos.kind_filter_todos"));
    expect(toolbar.querySelector("[data-testid=todos-grouping-menu]")).toBeTruthy();
    expect(toolbar.querySelector("[data-testid=todos-filter]")).toBeTruthy();
    expect(toolbar.querySelector("[data-testid=todos-reorganize-toggle]")).toBeTruthy();
    await clickKind(t("todos.kind_filter_all"));

    // 3. Task rows: max 2 lines, no redundant status line, PR anchor, direction meta, icon-only subtle priority & pending decision preserved
    const workingRow = host.querySelector<HTMLElement>('[data-todo="task_pr_working"]')!;
    expect(workingRow.dataset.todoRowLayout).toBe("task-slim");
    expect(workingRow.querySelector("[data-testid=todo-status-line]")).toBeNull();
    expect(workingRow.querySelector("[data-testid=todo-slim-pr]")?.textContent).toBe("PR #14830");
    expect(workingRow.querySelector("[data-testid=todo-direction-tag]")?.textContent).toBe("Platform");
    const workingPrio = workingRow.querySelector("[data-testid=todo-priority-subtle]")!;
    expect(workingPrio.getAttribute("aria-label")).toBe(t("todos.priority_high"));
    expect(workingPrio.textContent?.trim()).toBe("");

    const decisionRow = host.querySelector<HTMLElement>('[data-todo="task_decision"]')!;
    expect(decisionRow.dataset.todoRowLayout).toBe("task-slim");
    expect(decisionRow.querySelector("[data-testid=todo-ask]")?.textContent).toContain("Proceed with blue-green swap?");
    const decisionPrio = decisionRow.querySelector("[data-testid=todo-priority-subtle]")!;
    expect(decisionPrio.getAttribute("aria-label")).toBe(t("todos.priority_high"));
    expect(decisionPrio.textContent?.trim()).toBe("");

    // 4. Personal to-do: minimal single-line layout with due date & icon-only subtle priority
    const personalRow = host.querySelector<HTMLElement>('[data-todo="personal_due"]')!;
    expect(personalRow.dataset.todoRowLayout).toBe("personal-slim");
    expect(personalRow.querySelector("[data-testid=todo-slim-line2]")).toBeNull();
    expect(personalRow.querySelector("[data-testid=todo-due-compact]")?.textContent).toBeTruthy();
    const personalPrio = personalRow.querySelector("[data-testid=todo-priority-subtle]")!;
    expect(personalPrio.getAttribute("aria-label")).toBe(t("todos.priority_high"));
    expect(personalPrio.textContent?.trim()).toBe("");

    // 5. Parked & Done sections start compactly folded with counts and external wait hint
    const parkedSec = host.querySelector<HTMLElement>('[data-testid="todo-section"][data-section="parked"]')!;
    expect(parkedSec.querySelector("button[aria-expanded]")?.getAttribute("aria-expanded")).toBe("false");
    expect(parkedSec.getAttribute("data-todos")).toBe("1");
    expect(parkedSec.querySelector("[data-testid=todo-section-folded-hint]")?.textContent).toContain(t("todos.parked_folded_hint"));
    expect(parkedSec.querySelector('[data-todo="task_parked"]')).toBeNull();

    const doneSec = host.querySelector<HTMLElement>('[data-testid="todo-section"][data-section="done"]')!;
    expect(doneSec.querySelector("button[aria-expanded]")?.getAttribute("aria-expanded")).toBe("false");
    expect(doneSec.getAttribute("data-todos")).toBe("1");
    expect(doneSec.querySelector('[data-todo="task_recent_done"]')).toBeNull();

    // Expanding Parked reveals its compact row
    await act(async () => parkedSec.querySelector<HTMLButtonElement>("button[aria-expanded]")!.click());
    await flush();
    expect(parkedSec.querySelector('[data-todo="task_parked"]')).toBeTruthy();

    // Turning todos_v2 off immediately restores legacy header, width, and rows
    await act(async () => patchAssistant({ todos_v2: false }));
    await flush();
    expect(host.querySelector("[data-testid=todos-v2-overflow]")).toBeNull();
    expect(host.querySelector("[data-testid=todos-v2-labs-link]")).toBeNull();
    expect(host.querySelector("[data-testid=todos-v2-toolbar]")).toBeNull();
    expect(host.querySelector("[data-testid=todos-summary]")).toBeTruthy();
    expect(host.querySelector("[data-testid=todos-list-column]")?.className).toContain("md:w-[380px]");
  });

  it("routes the overflow menu's Labs · v2 entry to Settings › Labs (#18023)", async () => {
    await render({ todos: slimTodos, todosV2: true });
    const overflow = host.querySelector("[data-testid=todos-v2-overflow]")!;
    expect(overflow).toBeTruthy();
    await act(async () => overflow.querySelector("button")!.click());
    await flush();
    const labsItem = menuRowByText(t("todos.v2_labs_badge"))!;
    expect(labsItem.textContent).toContain(t("todos.v2_labs_badge"));
    await act(async () => labsItem.click());
    await flush();
    expect(`${location.pathname}${location.search}`).toBe("/settings?tab=labs");
  });

  it("enforces a strict slim-row line-2 badge quota so the primary decision/wait cue is never starved (#17696)", async () => {
    const overloaded: Todo[] = [
      {
        id: "overloaded_goal",
        title: "Ship cross-repo release with many badges",
        direction_id: "dir-platform",
        project: "persona",
        pr_url: "https://github.com/nwverse/persona/pull/17696",
        spaces: [
          { machine_id: "m1", space: "core", linked_at: iso(2 * HOUR) },
          { machine_id: "m1", space: "web", linked_at: iso(2 * HOUR) },
        ],
        child_summary: { total: 4, open: 3, needs_you: 2, working: 1, done: 1 },
        repo_gate: {
          state: "blocked_ci",
          target_count: 3,
          ready_count: 2,
          reference_count: 0,
          blocking_repo: "nwverse/persona",
          reason: "ci_failed",
        },
        ask: { verdict: "Approve production rollout window?", asked_at: iso(1 * HOUR), outcome: "decide" },
        created_at: iso(3 * HOUR),
        updated_at: iso(1 * HOUR),
        view: view("needs_you", "owner_decides", "needs_you", 0),
      },
    ];
    api.mockImplementation(async (path: string) => {
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos/mergetrain") {
        return {
          repos: [],
          by_todo: {
            overloaded_goal: { repo_key: "nwverse/persona", position: 1, state: "escalated" },
          },
        };
      }
      return {};
    });

    await render({
      todos: overloaded,
      todosV2: true,
      leaders: ["dir-platform"],
      conversations: [{ machine_id: "m1", session_id: "dir-platform", title: "Platform" }],
    });

    const line2 = host.querySelector<HTMLElement>('[data-todo="overloaded_goal"] [data-testid="todo-slim-line2"]')!;
    expect(line2).toBeTruthy();
    // With a primary decision cue present, at most 1 highest-signal badge renders and lower-priority badges demote to detail
    expect(line2.getAttribute("data-badge-count")).toBe("1");
    expect(Number(line2.getAttribute("data-omitted-badges"))).toBeGreaterThanOrEqual(4);
    expect(line2.querySelector("[data-testid=todo-child-summary-needs-you]")).toBeTruthy();
    expect(line2.querySelector("[data-testid=todo-direction-tag]")).toBeNull();
    expect(line2.querySelector("[data-testid=todo-project-tag]")).toBeNull();
    expect(line2.querySelector("[data-testid=todo-row-repo-gate]")).toBeNull();
    expect(line2.querySelector("[data-testid=todo-ask]")?.textContent).toBe("Approve production rollout window?");
  });
});

describe("TodosView left-list density, direction header & readable shared blockers under todos_v2 (#17938 Sub-PR 1)", () => {
  const densityTodos: Todo[] = [
    {
      id: "todo_e8acf635da201b7a",
      title: "Stabilize Steam extension pipeline",
      direction_id: "dir-steam",
      effective_direction_id: "dir-steam",
      effective_direction_name: "Steam Extension",
      priority: "high",
      agents: [{ machine_id: "m1", session_id: "s-steam", linked_at: iso(2 * HOUR) }],
      created_at: iso(8 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("working", "agent_running", "working", 0),
    },
    {
      id: "todo_child_direct",
      title: "Unstarted placeholder child",
      part_of: "todo_e8acf635da201b7a",
      direction_id: "dir-steam",
      effective_direction_id: "dir-steam",
      effective_direction_name: "Steam Extension",
      origin: "conv-main",
      repo_gate: {
        state: "missing_pr",
        target_count: 1,
        ready_count: 0,
        reference_count: 0,
        blocking_repo: "nwverse/persona",
        reason: "missing_pr",
      },
      created_at: iso(7 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("working", "rest", "working", 1),
    },
    {
      id: "todo_grandchild",
      title: "Grandchild waiting on prerequisite",
      part_of: "todo_child_direct",
      direction_id: "dir-steam",
      effective_direction_id: "dir-steam",
      effective_direction_name: "Steam Extension",
      wait: { kind: "external_event", waiting_on: "todo_e8acf635da201b7a" },
      created_at: iso(6 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("waiting", "external_wait", "waiting", 2),
    },
    {
      id: "todo_pr_dup",
      title: "Land PR #1446 without duplicate line-2 PR number",
      direction_id: "dir-steam",
      effective_direction_id: "dir-steam",
      effective_direction_name: "Steam Extension",
      pr_url: "https://github.com/nwverse/persona/pull/1446",
      primary_wait: { kind: "external_event", target_kind: "pull_request", repo_key: "github.com/nwverse/persona", pr_number: 1446, waiting_on: "PR #1446 (nwverse/persona)" },
      repo_gate: {
        state: "awaiting_review",
        target_count: 1,
        ready_count: 0,
        reference_count: 0,
        blocking_repo: "nwverse/persona",
        reason: "review_required",
      },
      created_at: iso(5 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("waiting", "pr_merge", "waiting", 3),
    },
    {
      id: "todo_delivered_ready",
      title: "Delivered task awaiting owner verification",
      direction_id: "dir-steam",
      effective_direction_id: "dir-steam",
      effective_direction_name: "Steam Extension",
      ask: { verdict: "Done: please verify results", asked_at: iso(1 * HOUR), outcome: "done" },
      repo_gate: {
        state: "ready",
        target_count: 1,
        ready_count: 1,
        reference_count: 0,
        reason: "all_targets_ready",
      },
      created_at: iso(4 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("just_finished", "finished_unseen", "ready", 0),
    },
    {
      id: "todo_steam_done",
      title: "Shipped earlier Steam fix",
      direction_id: "dir-steam",
      effective_direction_id: "dir-steam",
      effective_direction_name: "Steam Extension",
      done_at: iso(3 * HOUR),
      created_at: iso(9 * HOUR),
      updated_at: iso(3 * HOUR),
      view: view("done", "closed", "done", 0),
    },
  ];

  const densityBoard: TodoBoardProjection = {
    status_groups: [
      {
        key: "in_progress",
        total_count: 2,
        visible_count: 2,
        entries: [
          {
            todo_id: todoID("todo_e8acf635da201b7a"),
            folded_child_ids: [todoID("todo_child_direct"), todoID("todo_grandchild")],
            folded_count: 2,
          },
          { todo_id: todoID("todo_pr_dup") },
        ],
      },
      {
        key: "pending_review",
        total_count: 1,
        visible_count: 1,
        entries: [{ todo_id: todoID("todo_delivered_ready") }],
      },
      {
        key: "done",
        total_count: 1,
        visible_count: 1,
        entries: [{ todo_id: todoID("todo_steam_done") }],
      },
    ],
    direction_groups: [
      {
        direction_id: conversationID("dir-steam"),
        label: "Steam Extension",
        counts: { needs_you: 0, in_progress: 3, pending_review: 1, waiting: 1, done: 1, total: 6 },
        todo_ids: [
          todoID("todo_e8acf635da201b7a"),
          todoID("todo_child_direct"),
          todoID("todo_grandchild"),
          todoID("todo_pr_dup"),
          todoID("todo_delivered_ready"),
          todoID("todo_steam_done"),
        ],
      },
    ],
    sidebar_tree: [],
    counts: { can_wait: 0, todo: 0, cancelled: 0,
      needs_you: 0,
      in_progress: 3,
      pending_review: 1,
      waiting: 1,
      someday: 0,
      done: 1,
      open_total: 5,
    },
  };

  it("deduplicates direction & nested parent badges, tones down repo_gate & wait cues, prevents clipped direction arcs, and resolves raw todo_... shared blockers", async () => {
    const rawTodoSharedBlocker = [
      {
        key: "target:todo_e8acf635da201b7a",
        kind: "external_target",
        label: "todo_e8acf635da201b7a",
        todo_ids: ["todo_child_direct", "todo_grandchild"],
        count: 2,
      },
    ];
    api.mockImplementation(async (path: string) => {
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos/mergetrain") {
        return {
          repos: [],
          by_todo: {
            todo_pr_dup: { repo_key: "nwverse/persona", position: 3, state: "queued" },
          },
        };
      }
      return {};
    });

    await render({
      todos: densityTodos,
      todoBoard: densityBoard,
      sharedBlockers: rawTodoSharedBlocker,
      sessions: {
        m1: [
          {
            id: "s-steam",
            machine_id: "m1",
            session_id: "s-steam",
            agent: "claude",
            title: "Steam worker",
            cwd: "/repo",
            state: "working",
            updated_at: iso(1 * 60_000),
          },
        ],
      },
      todosV2: true,
      grouping: "direction",
      leaders: ["dir-steam"],
      conversations: [{ machine_id: "m1", session_id: "dir-steam", title: "Steam Extension" }],
      selectedId: "todo_pr_dup",
    });

    // 1. SharedBlockersStrip resolves raw todo_... ID to readable title and never leaks raw todo_... ID
    const strip = host.querySelector<HTMLElement>("[data-testid=todos-shared-blockers]")!;
    expect(strip).toBeTruthy();
    expect(strip.textContent).toContain("Stabilize Steam extension pipeline");
    expect(strip.textContent).not.toContain("todo_e8acf635da201b7a");
    const openBlockerBtn = strip.querySelector<HTMLButtonElement>("[data-testid=shared-blocker-open-todo]")!;
    expect(openBlockerBtn).toBeTruthy();

    // 2. Direction grouping suppresses redundant inline direction badges on every row
    const dirGroup = host.querySelector<HTMLElement>('[data-testid="todo-group"][data-group="direction:dir-steam"]')!;
    expect(dirGroup).toBeTruthy();
    expect(dirGroup.querySelectorAll("[data-testid=todo-direction-tag]")).toHaveLength(0);

    // 3. Nested children inside TodoHierarchyRow omit redundant parent goal tags
    const nestedBox = dirGroup.querySelector<HTMLElement>('[data-testid="todo-goal-children"][data-parent="todo_e8acf635da201b7a"]')!;
    expect(nestedBox).toBeTruthy();
    expect(nestedBox.querySelectorAll("[data-testid=todo-parent-goal]")).toHaveLength(0);

    // 4. Expanded direction header omits stray running arc next to "✓ Done 1" and avoids overflow-hidden clipping
    const headerRow = dirGroup.firstElementChild as HTMLElement;
    expect(headerRow.className).not.toContain("overflow-hidden");
    expect(headerRow.querySelector("button[aria-expanded]")?.className).not.toContain("overflow-hidden");
    expect(dirGroup.querySelector("[data-direction-counts] [data-shape='arc']")).toBeNull();
    expect(dirGroup.querySelector("[data-testid=todo-direction-review-done]")).toBeTruthy();

    // Folding the direction header shows the working arc inside a non-clipping wrapper since s-steam is working
    await act(async () => headerRow.querySelector<HTMLButtonElement>("button[aria-expanded]")!.click());
    await flush();
    expect(dirGroup.querySelector("[data-direction-counts] [data-shape='arc']")).toBeTruthy();
    await act(async () => headerRow.querySelector<HTMLButtonElement>("button[aria-expanded]")!.click());
    await flush();

    // 5. Unstarted placeholder task omits missing_pr repo_gate alarm
    expect(dirGroup.querySelector('[data-todo="todo_child_direct"] [data-testid="todo-row-repo-gate"]')).toBeNull();

    // 6. Grandchild wait cue resolves raw todo_... ID with concise prerequisite prefix
    const grandchildCue = dirGroup.querySelector('[data-todo="todo_grandchild"] [data-testid="todo-slim-cue"]')?.textContent ?? "";
    expect(grandchildCue).toContain("Stabilize Steam extension pipeline");
    expect(grandchildCue).not.toContain("todo_e8acf635da201b7a");

    // 7. Single-repo PR row keeps PR #1446 on line 1, omits duplicate PR #1446 on line 2, omits redundant repo_gate, and shows concise queued merge-train
    const prRow = dirGroup.querySelector<HTMLElement>('[data-todo="todo_pr_dup"]')!;
    expect(prRow.querySelector("[data-testid=todo-slim-pr]")?.textContent).toBe("PR #1446");
    expect(prRow.querySelector("[data-testid=todo-row-repo-gate]")).toBeNull();
    const prCue = prRow.querySelector("[data-testid=todo-slim-cue]")?.textContent ?? "";
    expect(prCue).not.toContain("1446");
    expect(prRow.querySelector("[data-testid=todo-mergetrain-badge]")?.textContent).toBe(t("todos.slim_mergetrain_queued", { position: 3 }));

    // 8. Delivered / awaiting-review task omits green ready repo_gate badge so the ask cue owns line 2
    const deliveredRow = dirGroup.querySelector<HTMLElement>('[data-todo="todo_delivered_ready"]')!;
    expect(deliveredRow.querySelector("[data-testid=todo-row-repo-gate]")).toBeNull();
    expect(deliveredRow.querySelector("[data-testid=todo-ask]")?.textContent).toBe("Done: please verify results");

    // 9. Clicking the open-todo button in SharedBlockersStrip selects the prerequisite todo
    await act(async () => openBlockerBtn.click());
    await flush();
    expect(host.querySelector<HTMLTextAreaElement>("[data-testid=todo-detail-title]")?.value).toBe(
      "Stabilize Steam extension pipeline",
    );
  });

  it("maintains full en/zh-Hans/ja parity for all #17938 Sub-PR 1 localization keys", async () => {
    const [enTodos, zhTodos, jaTodos] = await Promise.all([
      import("../../../i18n/locales/en/todos.json"),
      import("../../../i18n/locales/zh-Hans/todos.json"),
      import("../../../i18n/locales/ja/todos.json"),
    ]);
    const keys = [
      "shared_blockers_region",
      "shared_blockers_title",
      "shared_blockers_unknown_todo",
      "repo_gate_row_ready",
      "repo_gate_row_blocked",
      "repo_gate_row_pending",
      "slim_wait_prereq",
      "slim_wait_prereq_target",
      "slim_wait_target",
      "slim_wait_reply",
      "slim_wait_reply_target",
      "slim_wait_merge_review",
      "slim_wait_merge_review_target",
      "slim_wait_pr_merge",
      "slim_wait_pr_merge_target",
      "slim_wait_date",
      "slim_wait_date_target",
      "slim_wait_agent_target",
      "slim_pr_ci_failed",
      "slim_pr_conflicts",
      "slim_pr_changes",
      "slim_pr_checks_pending",
      "slim_mergetrain_queued",
    ] as const;
    for (const key of keys) {
      expect(enTodos.default[key], `en.${key}`).toBeTruthy();
      expect(zhTodos.default[key], `zh-Hans.${key}`).toBeTruthy();
      expect(jaTodos.default[key], `ja.${key}`).toBeTruthy();
    }
    expect(zhTodos.default.shared_blockers_title).toBe("公共卡点 · {count}");
    expect(zhTodos.default.shared_blockers_region).toBe("公共卡点");
    expect(jaTodos.default.shared_blockers_title).toBe("共通ブロッカー · {count}");
  });

  it("enforces neutral attention surfaces, AA accent-ink checks, unified entity icons, and item-type order (#18345)", async () => {
    const dir = "dir-core";
    const ask = {
      outcome: "decide",
      verdict: "Ship?",
      question: "Ship now?",
      asked_at: iso(15 * 60_000),
      options: [{ label: "Yes", leads_to: "" }, { label: "Later", leads_to: "" }],
    };
    const makeTodo = (id: string, title: string, patch: Partial<Todo> = {}): Todo => ({
      id,
      title,
      created_at: iso(5 * HOUR),
      updated_at: iso(HOUR),
      ...patch,
    });
    const parent = makeTodo("parent", "Release milestone", {
      direction_id: dir,
      effective_direction_id: dir,
      effective_direction_name: "Core Platform",
    });
    const child = makeTodo("child", "Polish visual baseline", {
      part_of: "parent",
      direction_id: dir,
      effective_direction_id: dir,
      effective_direction_name: "Core Platform",
      origin: "conv-1",
      ask,
      agents: [{ machine_id: "m1", session_id: "s-rel", linked_at: iso(4 * HOUR), released_at: iso(HOUR), title: "Old agent" }],
    });
    const secondDecide = makeTodo("decide-2", "Second pending decision", {
      origin: "conv-1",
      ask,
    });
    const doneItem = makeTodo("done-item", "Already done", { done_at: iso(HOUR) });
    const cancelledItem = makeTodo("cancel-item", "Cancelled work", { done_at: iso(HOUR), cancelled_at: iso(HOUR) });

    await render({
      todosV2: true,
      grouping: "folder",
      todos: [parent, child, secondDecide, doneItem, cancelledItem],
      todoBoard: testBoard([parent, child, secondDecide, doneItem, cancelledItem]),
      selectedId: "child",
      leaders: [dir],
      conversations: [{ machine_id: "m1", session_id: dir, title: "Core Platform" }],
    });

    // Header needs-you pill and Decision Queue strip use neutral bg-field text-status-needs-ink shadow-hairline (never bg-orange-tint)
    const headerPill = host.querySelector<HTMLElement>("[data-testid=todos-header-attention]")!;
    expect(headerPill.className).toContain("bg-field");
    expect(headerPill.className).toContain("text-status-needs-ink");
    expect(headerPill.className).toContain("shadow-hairline");
    expect(headerPill.className).not.toContain("bg-orange-tint");

    const dqBtn = host.querySelector<HTMLElement>("[data-testid=todos-decision-queue-open]")!;
    expect(dqBtn.className).toContain("bg-field");
    expect(dqBtn.className).toContain("text-status-needs-ink");
    expect(dqBtn.className).toContain("shadow-hairline");
    expect(dqBtn.className).not.toContain("bg-orange-tint");

    // Fold buttons carry whitespace-nowrap
    expect(host.querySelector<HTMLElement>("[data-testid=todos-done-fold]")?.className).toContain("whitespace-nowrap");
    expect(host.querySelector<HTMLElement>("[data-testid=todos-cancelled-fold]")?.className).toContain("whitespace-nowrap");

    // Detail item-type switcher matches list order: personal first, then task
    const typeButtons = [...host.querySelectorAll<HTMLButtonElement>("[data-testid=todo-detail-item-type] button")];
    expect(typeButtons.map((b) => b.dataset.itemType)).toEqual(["personal", "task"]);

    // Released agents fold button carries whitespace-nowrap
    const releasedBtn = [...host.querySelectorAll<HTMLButtonElement>("[data-testid=todo-detail] button[aria-expanded]")]
      .find((b) => b.textContent?.includes("1"));
    expect(releasedBtn?.className).toContain("whitespace-nowrap");
  });
});

describe("TodosView badge deduplication across direction, project, status, and completed history (#18706)", () => {
  const dedupeKbProjects = [
    { id: "persona", slug: "persona", name: "Persona Core" },
    { id: "ops", slug: "ops", name: "Operations" },
  ];

  const dedupeTodos: Todo[] = [
    {
      id: "dir_same_task",
      title: "Refine list row density",
      project: "persona",
      direction_id: "dir-persona",
      effective_direction_id: "dir-persona",
      effective_direction_name: "  persona core ",
      wait: { kind: "external_event", waiting_on: "Upstream review" },
      created_at: iso(8 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("waiting", "external_wait", "waiting", 0),
    },
    {
      id: "dir_same_child",
      title: "Trim duplicate child badge",
      part_of: "dir_same_task",
      project: "persona",
      direction_id: "dir-persona",
      effective_direction_id: "dir-persona",
      effective_direction_name: "Persona Core",
      origin: "conv-main",
      created_at: iso(7 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("working", "rest", "working", 1),
    },
    {
      id: "dir_same_personal",
      title: "Draft Persona Core checklist",
      audience: "human",
      project: "persona",
      direction_id: "dir-persona",
      effective_direction_id: "dir-persona",
      effective_direction_name: "Persona Core",
      created_at: iso(6 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("todo", "rest", "todo", 0),
    },
    {
      id: "dir_diff_proj",
      title: "Sync ops runbook",
      project: "ops",
      direction_id: "dir-persona",
      effective_direction_id: "dir-persona",
      effective_direction_name: "Persona Core",
      origin: "conv-main",
      created_at: iso(5 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("working", "rest", "working", 2),
    },
    {
      id: "diff_dir_and_proj",
      title: "Audit growth dashboard",
      audience: "human",
      project: "ops",
      direction_id: "dir-growth",
      effective_direction_id: "dir-growth",
      effective_direction_name: "Growth",
      created_at: iso(5 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("todo", "rest", "todo", 1),
    },
    {
      id: "unsorted_with_dir",
      title: "Follow up on growth notes",
      audience: "human",
      direction_id: "dir-growth",
      effective_direction_id: "dir-growth",
      effective_direction_name: "Growth",
      created_at: iso(4 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("todo", "rest", "todo", 2),
    },
    {
      id: "uncat_dir_with_proj",
      title: "Triage uncategorized ops item",
      audience: "human",
      project: "ops",
      created_at: iso(4 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("todo", "rest", "todo", 3),
    },
    {
      id: "done_same_proj",
      title: "Shipped Persona Core cleanup",
      part_of: "dir_same_task",
      project: "persona",
      direction_id: "dir-persona",
      effective_direction_id: "dir-persona",
      effective_direction_name: "Persona Core",
      done_at: iso(3 * HOUR),
      created_at: iso(10 * HOUR),
      updated_at: iso(3 * HOUR),
      view: view("done", "closed", "done", 0),
    },
    {
      id: "done_diff_proj",
      title: "Shipped ops migration",
      project: "ops",
      direction_id: "dir-persona",
      effective_direction_id: "dir-persona",
      effective_direction_name: "Persona Core",
      done_at: iso(4 * HOUR),
      created_at: iso(11 * HOUR),
      updated_at: iso(4 * HOUR),
      view: view("done", "closed", "done", 1),
    },
    {
      id: "done_uncat_with_proj",
      title: "Shipped uncategorized ops item",
      project: "ops",
      done_at: iso(5 * HOUR),
      created_at: iso(12 * HOUR),
      updated_at: iso(5 * HOUR),
      view: view("done", "closed", "done", 2),
    },
  ];

  const dedupeBoard: TodoBoardProjection = {
    status_groups: [
      {
        key: "in_progress",
        total_count: 3,
        visible_count: 2,
        entries: [
          { todo_id: todoID("dir_same_task"), folded_child_ids: [todoID("dir_same_child")], folded_count: 1 },
          { todo_id: todoID("dir_diff_proj") },
        ],
      },
      {
        key: "todo",
        total_count: 4,
        visible_count: 4,
        entries: [
          { todo_id: todoID("dir_same_personal") },
          { todo_id: todoID("diff_dir_and_proj") },
          { todo_id: todoID("unsorted_with_dir") },
          { todo_id: todoID("uncat_dir_with_proj") },
        ],
      },
      {
        key: "done",
        total_count: 3,
        visible_count: 3,
        entries: [
          { todo_id: todoID("done_same_proj") },
          { todo_id: todoID("done_diff_proj") },
          { todo_id: todoID("done_uncat_with_proj") },
        ],
      },
    ],
    direction_groups: [
      {
        direction_id: conversationID("dir-persona"),
        label: "Persona Core",
        counts: { needs_you: 0, in_progress: 3, pending_review: 0, waiting: 1, done: 2, total: 6 },
        todo_ids: ["dir_same_task", "dir_same_child", "dir_same_personal", "dir_diff_proj", "done_same_proj", "done_diff_proj"].map(todoID),
      },
      {
        direction_id: conversationID("dir-growth"),
        label: "Growth",
        counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 2 },
        todo_ids: ["diff_dir_and_proj", "unsorted_with_dir"].map(todoID),
      },
      {
        direction_id: conversationID(""),
        label: "",
        counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 1, total: 2 },
        todo_ids: ["uncat_dir_with_proj", "done_uncat_with_proj"].map(todoID),
      },
    ],
    sidebar_tree: [],
    counts: {
      needs_you: 0,
      can_wait: 0,
      in_progress: 3,
      pending_review: 0,
      waiting: 1,
      todo: 4,
      someday: 0,
      done: 3,
      cancelled: 0,
      open_total: 7,
    },
  };

  it("hides matching project badges under named direction headers and completed direction buckets/chips while preserving distinct ones", async () => {
    api.mockImplementation(async (path: string) => {
      if (path.includes("/kb")) return { items: dedupeKbProjects };
      return {};
    });

    await render({
      todos: dedupeTodos,
      todoBoard: dedupeBoard,
      todosV2: true,
      grouping: "direction",
      leaders: ["dir-persona", "dir-growth"],
      conversations: [
        { machine_id: "m1", session_id: "dir-persona", title: "Persona Core" },
        { machine_id: "m1", session_id: "dir-growth", title: "Growth" },
      ],
    });

    // 1. Named direction section hides matching project badges on task-slim, nested child, and personal-slim rows
    const personaGroup = host.querySelector<HTMLElement>('[data-testid="todo-group"][data-group="direction:dir-persona"]')!;
    expect(personaGroup).toBeTruthy();
    expect(personaGroup.querySelector('[data-todo="dir_same_task"] [data-testid="todo-direction-tag"]')).toBeNull();
    expect(personaGroup.querySelector('[data-todo="dir_same_task"] [data-testid="todo-project-tag"]')).toBeNull();
    expect(personaGroup.querySelector('[data-todo="dir_same_task"] [data-testid="todo-slim-line2"]')?.getAttribute("data-badge-count")).toBe("0");
    expect(personaGroup.querySelector('[data-todo="dir_same_task"] [data-testid="todo-slim-cue"]')?.textContent).toContain("Upstream review");
    expect(personaGroup.querySelector('[data-todo="dir_same_child"] [data-testid="todo-project-tag"]')).toBeNull();
    expect(personaGroup.querySelector('[data-todo="dir_same_personal"] [data-testid="todo-direction-tag"]')).toBeNull();
    expect(personaGroup.querySelector('[data-todo="dir_same_personal"] [data-testid="todo-project-tag"]')).toBeNull();

    // Distinct project badge under the same direction stays visible
    expect(personaGroup.querySelector('[data-todo="dir_diff_proj"] [data-testid="todo-direction-tag"]')).toBeNull();
    expect(personaGroup.querySelector('[data-todo="dir_diff_proj"] [data-testid="todo-project-tag"]')?.textContent).toBe("Operations");

    // Uncategorized direction keeps its row's project badge
    const uncatGroup = host.querySelector<HTMLElement>('[data-testid="todo-group"][data-group="direction:secretary"]')!;
    expect(uncatGroup.querySelector('[data-todo="uncat_dir_with_proj"] [data-testid="todo-project-tag"]')?.textContent).toBe("Operations");

    // 2. Completed fold grouped by direction (All view: activeDoneDirection === null)
    const doneFold = host.querySelector<HTMLButtonElement>("[data-testid=todos-done-fold]")!;
    await act(async () => doneFold.click());
    await flush();

    const donePersonaGroup = host.querySelector<HTMLElement>('[data-testid="todos-done-direction-group"][data-direction-id="dir-persona"]')!;
    expect(donePersonaGroup).toBeTruthy();
    expect(donePersonaGroup.querySelector('[data-todo="done_same_proj"] [data-testid="todo-direction-tag"]')).toBeNull();
    expect(donePersonaGroup.querySelector('[data-todo="done_same_proj"] [data-testid="todo-project-tag"]')).toBeNull();
    expect(donePersonaGroup.querySelector('[data-todo="done_diff_proj"] [data-testid="todo-direction-tag"]')).toBeNull();
    expect(donePersonaGroup.querySelector('[data-todo="done_diff_proj"] [data-testid="todo-project-tag"]')?.textContent).toBe("Operations");

    const doneUncatGroup = host.querySelector<HTMLElement>('[data-testid="todos-done-direction-group"][data-direction-id="__uncategorized__"]')!;
    expect(doneUncatGroup.querySelector('[data-todo="done_uncat_with_proj"] [data-testid="todo-project-tag"]')?.textContent).toBe("Operations");

    // 3. Selecting a single completed direction filter chip still hides the matching project badge
    const personaChip = host.querySelector<HTMLButtonElement>('[data-testid="todos-done-direction-chip"][data-direction-id="dir-persona"]')!;
    await act(async () => personaChip.click());
    await flush();

    const filteredDoneGroup = host.querySelector<HTMLElement>('[data-testid="todos-done-direction-group"][data-direction-id="dir-persona"]')!;
    expect(filteredDoneGroup.querySelector('[data-todo="done_same_proj"] [data-testid="todo-direction-tag"]')).toBeNull();
    expect(filteredDoneGroup.querySelector('[data-todo="done_same_proj"] [data-testid="todo-project-tag"]')).toBeNull();
    expect(filteredDoneGroup.querySelector('[data-todo="done_diff_proj"] [data-testid="todo-project-tag"]')?.textContent).toBe("Operations");
  });

  it("hides project badges and matching direction badges inside named project groups while keeping distinct directions and unsorted rows", async () => {
    api.mockImplementation(async (path: string) => {
      if (path.includes("/kb")) return { items: dedupeKbProjects };
      return {};
    });

    await render({
      todos: dedupeTodos,
      todoBoard: dedupeBoard,
      todosV2: true,
      grouping: "folder",
      leaders: ["dir-persona", "dir-growth"],
      conversations: [
        { machine_id: "m1", session_id: "dir-persona", title: "Persona Core" },
        { machine_id: "m1", session_id: "dir-growth", title: "Growth" },
      ],
    });

    // Named project group "Persona Core": hides project badges on all rows + hides matching direction badge
    const personaProjGroup = host.querySelector<HTMLElement>('[data-testid="todo-group"][data-group="todos-kb:persona"]')!;
    expect(personaProjGroup).toBeTruthy();
    expect(personaProjGroup.querySelectorAll("[data-testid=todo-project-tag]")).toHaveLength(0);
    expect(personaProjGroup.querySelector('[data-todo="dir_same_task"] [data-testid="todo-direction-tag"]')).toBeNull();
    expect(personaProjGroup.querySelector('[data-todo="dir_same_child"] [data-testid="todo-direction-tag"]')).toBeNull();
    expect(personaProjGroup.querySelector('[data-todo="dir_same_personal"] [data-testid="todo-direction-tag"]')).toBeNull();

    // Named project group "Operations": hides project badge, keeps distinct direction badges ("Persona Core", "Growth")
    const opsProjGroup = host.querySelector<HTMLElement>('[data-testid="todo-group"][data-group="todos-kb:ops"]')!;
    expect(opsProjGroup).toBeTruthy();
    expect(opsProjGroup.querySelectorAll("[data-testid=todo-project-tag]")).toHaveLength(0);
    expect(opsProjGroup.querySelector('[data-todo="dir_diff_proj"] [data-testid="todo-direction-tag"]')?.textContent).toBe("Persona Core");
    expect(opsProjGroup.querySelector('[data-todo="diff_dir_and_proj"] [data-testid="todo-direction-tag"]')?.textContent).toBe("Growth");

    // Unsorted project group keeps direction badges
    const unsortedGroup = [...host.querySelectorAll<HTMLElement>('[data-testid="todo-group"]')].find(
      (el) => el.dataset.group === "todos-project:\u0000",
    )!;
    expect(unsortedGroup).toBeTruthy();
    expect(unsortedGroup.querySelector('[data-todo="unsorted_with_dir"] [data-testid="todo-direction-tag"]')?.textContent).toBe("Growth");

    // The bound repository group hides the matching direction badge even when the Agent cwd names another repo.
    await act(async () => root.unmount());
    remountRoot();
    const repoTodos: Todo[] = [{
      id: "repo_same_dir",
      title: "Repo task matching direction name",
      direction_id: "dir-repo-persona",
      effective_direction_id: "dir-repo-persona",
      effective_direction_name: "Persona",
      agents: [{ machine_id: "m1", session_id: "s-repo", cwd: "/work/unrelated", linked_at: iso(2 * HOUR) }],
      created_at: iso(3 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("working", "agent_running", "working", 0),
    }];
    const projectKey = "direction:dir-repo-persona/repositories/persona";
    const repoBoard = testBoard(repoTodos);
    await render({
      todos: repoTodos,
      todoBoard: { ...repoBoard, project_groups: [{
        key: projectKey, direction_id: conversationID("dir-repo-persona"),
        repositories: [{ repo_id: todoRepositoryID("persona"), label: "persona" }],
        todo_ids: [todoID("repo_same_dir")], counts: { total: 1, open: 1, needs_you: 0 },
      }] },
      todosV2: true,
      grouping: "folder",
      leaders: ["dir-repo-persona"],
      conversations: [{ machine_id: "m1", session_id: "dir-repo-persona", title: "Persona" }],
    });
    const repoProjGroup = host.querySelector<HTMLElement>(`[data-testid="todo-group"][data-group="${projectKey}"]`)!;
    expect(repoProjGroup).toBeTruthy();
    expect(repoProjGroup.querySelector('[data-todo="repo_same_dir"] [data-testid="todo-project-tag"]')).toBeNull();
    expect(repoProjGroup.querySelector('[data-todo="repo_same_dir"] [data-testid="todo-direction-tag"]')).toBeNull();
  });

  it("deduplicates identical directionLabel and projectLabel on the same row in status grouping and keeps legacy mode intact", async () => {
    api.mockImplementation(async (path: string) => {
      if (path.includes("/kb")) return { items: dedupeKbProjects };
      return {};
    });

    const statusTodos: Todo[] = [
      {
        id: "same_pair_task",
        title: "No-cue task with matching direction and project",
        project: "persona",
        direction_id: "dir-persona-lower",
        effective_direction_id: "dir-persona-lower",
        effective_direction_name: "  persona core ",
        origin: "conv-main",
        created_at: iso(4 * HOUR),
        updated_at: iso(1 * HOUR),
        view: view("working", "rest", "working", 0),
      },
      {
        id: "same_pair_personal",
        title: "Personal item with matching direction and project",
        audience: "human",
        project: "persona",
        direction_id: "dir-persona",
        effective_direction_id: "dir-persona",
        effective_direction_name: "Persona Core",
        created_at: iso(3 * HOUR),
        updated_at: iso(1 * HOUR),
        view: view("todo", "rest", "todo", 0),
      },
      {
        id: "diff_pair_task",
        title: "No-cue task with distinct direction and project",
        project: "ops",
        direction_id: "dir-persona",
        effective_direction_id: "dir-persona",
        effective_direction_name: "Persona Core",
        origin: "conv-main",
        created_at: iso(2 * HOUR),
        updated_at: iso(1 * HOUR),
        view: view("working", "rest", "working", 1),
      },
    ];

    await render({
      todos: statusTodos,
      todosV2: true,
      grouping: "status",
      leaders: ["dir-persona", "dir-persona-lower"],
      conversations: [
        { machine_id: "m1", session_id: "dir-persona", title: "Persona Core" },
        { machine_id: "m1", session_id: "dir-persona-lower", title: "  persona core " },
      ],
    });

    // Task row without cue (2 badge slots): renders direction tag once and drops matching project pill
    const sameTask = host.querySelector<HTMLElement>('[data-todo="same_pair_task"]')!;
    expect(sameTask.querySelector('[data-testid="todo-direction-tag"]')?.textContent?.trim()).toBe("persona core");
    expect(sameTask.querySelector('[data-testid="todo-project-tag"]')).toBeNull();
    expect(sameTask.querySelector('[data-testid="todo-slim-line2"]')?.getAttribute("data-badge-count")).toBe("1");

    // Personal-slim row: renders direction tag once and drops matching project pill
    const samePersonal = host.querySelector<HTMLElement>('[data-todo="same_pair_personal"]')!;
    expect(samePersonal.querySelector('[data-testid="todo-direction-tag"]')?.textContent).toBe("Persona Core");
    expect(samePersonal.querySelector('[data-testid="todo-project-tag"]')).toBeNull();

    // Task row with distinct direction & project still renders both when space permits
    const diffTask = host.querySelector<HTMLElement>('[data-todo="diff_pair_task"]')!;
    expect(diffTask.querySelector('[data-testid="todo-direction-tag"]')?.textContent).toBe("Persona Core");
    expect(diffTask.querySelector('[data-testid="todo-project-tag"]')?.textContent).toBe("Operations");

    // Legacy mode (todos_v2=false) remains completely unaffected
    await act(async () => patchAssistant({ todos_v2: false }));
    await flush();
    expect(host.querySelector("[data-todo-row-layout]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-direction-tag]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-project-tag]")).toBeNull();
  });
});
