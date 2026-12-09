// @vitest-environment jsdom
import { act } from "react";
import { describe, expect, it } from "vitest";
import type { Todo } from "../../../lib/todos";
import { api, flush, host, HOUR, iso, kbProjects, patchAssistant, render, remountRoot, root, sampleTodos, t, view } from "../testdata/render-todos-v2";

describe("TodosView batch reorganize mode under todos_v2 (#14758)", () => {
  const toggleBtn = () => host.querySelector<HTMLButtonElement>("[data-testid=todos-reorganize-toggle]");
  const barEl = () => host.querySelector<HTMLElement>("[data-testid=batch-reorganize-bar]");
  const checkboxes = () => [...host.querySelectorAll<HTMLInputElement>("[data-testid=todo-reorganize-checkbox]")];
  const checkboxFor = (id: string) =>
    host.querySelector<HTMLInputElement>(`[data-testid=todo-reorganize-checkbox][data-todo-id="${id}"]`);

  it("renders no batch reorganize controls when todos_v2 is false or omitted by an older Hub", async () => {
    await render({ todosV2: undefined, selectedId: "personal_plain" });
    expect(toggleBtn()).toBeNull();
    expect(barEl()).toBeNull();
    expect(checkboxes()).toHaveLength(0);
    const legacyHeader = host.querySelector("header")?.innerHTML;
    const legacyList = host.querySelector("[data-testid=todos-list-column]")?.innerHTML;

    await act(async () => root.unmount());
    remountRoot();
    await render({ todosV2: false, selectedId: "personal_plain" });
    expect(toggleBtn()).toBeNull();
    expect(barEl()).toBeNull();
    expect(checkboxes()).toHaveLength(0);
    expect(host.querySelector("header")?.innerHTML).toBe(legacyHeader);
    expect(host.querySelector("[data-testid=todos-list-column]")?.innerHTML).toBe(legacyList);
  });

  it("supports multi-select across states without opening detail, excludes cycle parent targets, and submits exact payload", async () => {
    const hierarchyTodos: Todo[] = [
      ...sampleTodos,
      {
        id: "child_of_plain",
        title: "Grind beans",
        part_of: "personal_plain",
        created_at: iso(3 * HOUR),
        updated_at: iso(2 * HOUR),
        view: view("todo", "rest", "todo", 2),
      },
    ];
    api.mockImplementation(async (path: string) => {
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos/reorganize") return { updated: [hierarchyTodos[0], hierarchyTodos[2]] };
      if (path === "/todos") return { todos: hierarchyTodos };
      return {};
    });

    await render({
      todos: hierarchyTodos,
      todosV2: true,
      selectedId: "task_supervised",
      leaders: ["dir-platform"],
      conversations: [{ machine_id: "m1", session_id: "dir-platform", title: "Platform Direction" }],
    });

    expect(toggleBtn()?.getAttribute("aria-pressed")).toBe("false");
    expect(barEl()).toBeNull();

    // Enter organize mode
    await act(async () => toggleBtn()!.click());
    await flush();
    expect(toggleBtn()?.getAttribute("aria-pressed")).toBe("true");
    expect(barEl()).toBeTruthy();

    // Select a personal to-do and a working agent task; detail selection stays on task_supervised
    await act(async () => checkboxFor("personal_plain")!.click());
    await act(async () => checkboxFor("task_agent")!.click());
    await flush();
    expect(host.querySelector('[data-todo="task_supervised"] [data-testid="todo-row-open"]')?.getAttribute("aria-current")).toBe("true");
    expect(host.querySelector("[data-testid=reorganize-selected-count]")?.textContent).toBe(
      t("todos.reorganize_selected_count", { count: 2 }),
    );

    // Parent dropdown excludes selected items AND their descendants (child_of_plain) to prevent cycles
    const parentSelect = host.querySelector<HTMLSelectElement>("[data-testid=reorganize-part-of]")!;
    const parentValues = [...parentSelect.options].map((o) => o.value);
    expect(parentValues).not.toContain("personal_plain");
    expect(parentValues).not.toContain("task_agent");
    expect(parentValues).not.toContain("child_of_plain");
    expect(parentValues).toContain("personal_proj");

    // transfer_supervision is disabled and unchecked by default until an active direction is chosen
    const transferBox = host.querySelector<HTMLInputElement>("[data-testid=reorganize-transfer-supervision]")!;
    expect(transferBox.checked).toBe(false);
    expect(transferBox.disabled).toBe(true);

    // Choose target parent and active direction
    await act(async () => {
      parentSelect.value = "personal_proj";
      parentSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    const dirSelect = host.querySelector<HTMLSelectElement>("[data-testid=reorganize-direction]")!;
    await act(async () => {
      dirSelect.value = "dir-platform";
      dirSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(transferBox.disabled).toBe(false);
    expect(transferBox.checked).toBe(false);

    // Submit without checking transfer_supervision -> defaults to false
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=reorganize-apply]")!.click());
    await flush();

    expect(api).toHaveBeenCalledWith(
      "/todos/reorganize",
      expect.objectContaining({
        method: "POST",
        json: {
          ids: ["personal_plain", "task_agent"],
          part_of: "personal_proj",
          direction_id: "dir-platform",
          include_children: false,
          transfer_supervision: false,
        },
      }),
    );
    // Refreshes list, clears selection, and shows feedback
    expect(api).toHaveBeenCalledWith("/todos", expect.anything());
    expect(host.querySelector("[data-testid=reorganize-selected-count]")?.textContent).toBe(
      t("todos.reorganize_selected_count", { count: 0 }),
    );
    expect(host.querySelector("[data-testid=reorganize-feedback]")?.textContent).toBe(
      t("todos.reorganize_success", { count: 2 }),
    );
  });

  it("shows inline error without losing selection on API failure, and resets immediately when todos_v2 turns off", async () => {
    api.mockImplementation(async (path: string) => {
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos/reorganize") throw new Error("read-only role cannot modify todos");
      return {};
    });

    await render({ todosV2: true });
    await act(async () => toggleBtn()!.click());
    await flush();

    await act(async () => checkboxFor("personal_plain")!.click());
    await flush();

    const parentSelect = host.querySelector<HTMLSelectElement>("[data-testid=reorganize-part-of]")!;
    await act(async () => {
      parentSelect.value = "__clear__";
      parentSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=reorganize-apply]")!.click());
    await flush();

    expect(host.querySelector("[data-testid=reorganize-error]")?.textContent).toContain("read-only role cannot modify todos");
    // Selection preserved on error
    expect(checkboxFor("personal_plain")?.checked).toBe(true);
    expect(host.querySelector("[data-testid=reorganize-selected-count]")?.textContent).toBe(
      t("todos.reorganize_selected_count", { count: 1 }),
    );

    // Turning todos_v2 off exits organize mode and removes all controls immediately
    await act(async () => patchAssistant({ todos_v2: false }));
    await flush();
    expect(toggleBtn()).toBeNull();
    expect(barEl()).toBeNull();
    expect(checkboxes()).toHaveLength(0);
  });

  it("Select all only selects currently expanded visible rows and excludes folded sections & collapsed subtasks (#17696)", async () => {
    const foldTodos: Todo[] = [
      {
        id: "open_goal",
        title: "Open parent goal",
        created_at: iso(5 * HOUR),
        updated_at: iso(1 * HOUR),
        view: view("working", "agent_running", "working", 0),
      },
      {
        id: "folded_child",
        title: "Collapsed subtask under open goal",
        part_of: "open_goal",
        created_at: iso(4 * HOUR),
        updated_at: iso(1 * HOUR),
        view: view("working", "agent_running", "working", 1),
      },
      {
        id: "open_personal",
        title: "Visible personal item",
        created_at: iso(3 * HOUR),
        updated_at: iso(1 * HOUR),
        view: view("todo", "rest", "todo", 0),
      },
      {
        id: "folded_done",
        title: "Hidden in folded Done section",
        done_at: iso(1 * HOUR),
        created_at: iso(6 * HOUR),
        updated_at: iso(1 * HOUR),
        view: view("done", "closed", "done", 0),
      },
    ];

    await render({ todos: foldTodos, todosV2: true });
    await act(async () => toggleBtn()!.click());
    await flush();

    // Only open_goal and open_personal are mounted; folded_child and folded_done are collapsed
    const selectAllBtn = host.querySelector<HTMLButtonElement>("[data-testid=reorganize-select-all]")!;
    expect(selectAllBtn.disabled).toBe(false);
    await act(async () => selectAllBtn.click());
    await flush();

    expect(host.querySelector("[data-testid=reorganize-selected-count]")?.textContent).toBe(
      t("todos.reorganize_selected_count", { count: 2 }),
    );
    expect(checkboxFor("open_goal")?.checked).toBe(true);
    expect(checkboxFor("open_personal")?.checked).toBe(true);
    expect(checkboxFor("folded_child")).toBeNull();
    expect(checkboxFor("folded_done")).toBeNull();

    // Expanding open_goal makes folded_child visible -> Select all re-enables and selects it too (still excluding folded_done)
    await act(async () => host.querySelector<HTMLButtonElement>('[data-todo="open_goal"] [data-testid="todo-goal-toggle"]')!.click());
    await flush();
    expect(selectAllBtn.disabled).toBe(false);
    await act(async () => selectAllBtn.click());
    await flush();
    expect(host.querySelector("[data-testid=reorganize-selected-count]")?.textContent).toBe(
      t("todos.reorganize_selected_count", { count: 3 }),
    );
    expect(checkboxFor("folded_child")?.checked).toBe(true);
  });
});

describe("TodoDetail single-item Change direction control under todos_v2 (#15653)", () => {
  const dirTodos: Todo[] = [
    {
      id: "goal_main",
      title: "Ship direction wiring",
      direction_id: "dir-platform",
      created_at: iso(6 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("working", "agent_running", "working", 0),
    },
    {
      id: "sub_task",
      title: "Update direction picker tests",
      part_of: "goal_main",
      direction_id: "dir-platform",
      agents: [{ machine_id: "m1", session_id: "s-run", linked_at: iso(2 * HOUR) }],
      created_at: iso(4 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("working", "agent_running", "working", 1),
    },
  ];

  const leaders = ["dir-platform", "dir-growth"];
  const conversations = [
    { machine_id: "m1", session_id: "dir-platform", title: "Platform" },
    { machine_id: "m1", session_id: "dir-growth", title: "Growth" },
  ];

  it("renders no Change direction button when todos_v2 is false or omitted", async () => {
    await render({ todos: dirTodos, todosV2: undefined, selectedId: "goal_main", leaders, conversations });
    expect(host.querySelector("[data-testid=todo-detail-change-direction]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-direction-panel]")).toBeNull();
    const legacyDetail = host.querySelector("[data-testid=todo-detail]")?.innerHTML;

    await act(async () => root.unmount());
    remountRoot();
    await render({ todos: dirTodos, todosV2: false, selectedId: "goal_main", leaders, conversations });
    expect(host.querySelector("[data-testid=todo-detail-change-direction]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail]")?.innerHTML).toBe(legacyDetail);
  });

  it("submits POST /api/v1/todos/reorganize with transfer_supervision=false by default, optional include_children, and refreshes immediately", async () => {
    let currentTodos = dirTodos;
    api.mockImplementation(async (path: string, init?: unknown) => {
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos/reorganize") {
        const body = (init as { json?: { direction_id?: string; include_children?: boolean } })?.json;
        currentTodos = currentTodos.map((td) =>
          td.id === "goal_main" || (body?.include_children && td.part_of === "goal_main")
            ? { ...td, direction_id: body?.direction_id || undefined }
            : td,
        );
        return { updated: currentTodos };
      }
      if (path === "/todos") return { todos: currentTodos };
      return {};
    });

    const openDetailMenuAndClick = async (label: string) => {
      await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-more-menu] button")!.click());
      await flush();
      const item = [...document.querySelectorAll<HTMLElement>("[role=menuitem]")].find((el) =>
        el.textContent?.includes(label),
      )!;
      expect(item, `menu item "${label}"`).toBeTruthy();
      await act(async () => item.click());
      await flush();
    };

    await render({ todos: dirTodos, todosV2: true, selectedId: "goal_main", leaders, conversations });

    expect(host.querySelector("[data-testid=todo-detail-direction-panel]")).toBeNull();

    // Open picker panel via sticky bar ⋯ menu
    await openDetailMenuAndClick(t("todos.detail_change_direction"));
    expect(host.querySelector("[data-testid=todo-detail-direction-panel]")).toBeTruthy();

    // Parent goal has 1 child -> include_children checkbox is shown and defaults to true (#16138)
    const includeBox = host.querySelector<HTMLInputElement>("[data-testid=todo-direction-include-children]")!;
    expect(includeBox).toBeTruthy();
    expect(includeBox.checked).toBe(true);
    expect(includeBox.closest("label")?.textContent).toContain(t("todos.direction_include_children", { count: 1 }));

    // Apply disabled while selection equals current direction
    const applyBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!;
    expect(applyBtn.disabled).toBe(true);

    // Select another active direction -> transfer_supervision appears and defaults to false
    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
    await act(async () => {
      select.value = "dir-growth";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const transferBox = host.querySelector<HTMLInputElement>("[data-testid=todo-detail-direction-transfer-supervision]")!;
    expect(transferBox).toBeTruthy();
    expect(transferBox.checked).toBe(false);
    expect(applyBtn.disabled).toBe(false);

    // Submit with default include_children=true and transfer_supervision=false
    await act(async () => applyBtn.click());
    await flush();

    expect(api).toHaveBeenCalledWith(
      "/todos/reorganize",
      expect.objectContaining({
        method: "POST",
        json: {
          ids: ["goal_main"],
          direction_id: "dir-growth",
          include_children: true,
          transfer_supervision: false,
        },
      }),
    );
    expect(api).toHaveBeenCalledWith("/todos", expect.anything());
    // Panel closes and updated direction name renders immediately
    expect(host.querySelector("[data-testid=todo-detail-direction-panel]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-direction]")?.textContent).toContain("Growth");

    // Re-open via ⋯ menu and uncheck include_children -> sends include_children=false to move only the parent
    await openDetailMenuAndClick(t("todos.detail_change_direction"));
    const includeBox2 = host.querySelector<HTMLInputElement>("[data-testid=todo-direction-include-children]")!;
    expect(includeBox2.checked).toBe(true);
    await act(async () => includeBox2.click());
    await flush();
    expect(includeBox2.checked).toBe(false);

    const select2 = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
    await act(async () => {
      select2.value = "dir-platform";
      select2.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!.click());
    await flush();

    expect(api).toHaveBeenCalledWith(
      "/todos/reorganize",
      expect.objectContaining({
        method: "POST",
        json: {
          ids: ["goal_main"],
          direction_id: "dir-platform",
          include_children: false,
          transfer_supervision: false,
        },
      }),
    );
  });

  it("hides include_children on leaf tasks, shows inline error on failure, and unmounts immediately when todos_v2 turns off", async () => {
    api.mockImplementation(async (path: string) => {
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos/reorganize") throw new Error("reorganize denied");
      return {};
    });

    await render({ todos: dirTodos, todosV2: true, selectedId: "sub_task", leaders, conversations });

    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-more-menu] button")!.click());
    await flush();
    const dirMenuItem = [...document.querySelectorAll<HTMLElement>("[role=menuitem]")].find((el) =>
      el.textContent?.includes(t("todos.detail_change_direction")),
    )!;
    await act(async () => dirMenuItem.click());
    await flush();

    // Leaf task has no children -> include_children is omitted
    expect(host.querySelector("[data-testid=todo-direction-include-children]")).toBeNull();

    // Choose "Remove from direction" -> transfer_supervision hides
    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-direction-select]")!;
    await act(async () => {
      select.value = "";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(host.querySelector("[data-testid=todo-detail-direction-transfer-supervision]")).toBeNull();

    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-direction-apply]")!.click());
    await flush();

    // Inline error shown, panel stays open
    expect(host.querySelector("[data-testid=todo-detail-direction-error]")?.textContent).toContain("reorganize denied");
    expect(host.querySelector("[data-testid=todo-detail-direction-panel]")).toBeTruthy();

    // Switching todos_v2 off removes both sticky bar and panel immediately
    await act(async () => patchAssistant({ todos_v2: false }));
    await flush();
    expect(host.querySelector("[data-testid=todo-detail-sticky-bar]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-direction-panel]")).toBeNull();
  });
});

describe("TodosView detail parent picker, item_type filter & toggle, and undo auto-seen (#16100)", () => {
  const uxTodos: Todo[] = [
    {
      id: "top_goal",
      title: "Launch v2 architecture",
      item_type: "task",
      origin: "conv-main",
      created_at: iso(6 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("working", "agent_running", "working", 0),
    },
    {
      id: "other_goal",
      title: "Q4 roadmap",
      item_type: "task",
      origin: "conv-main",
      created_at: iso(5 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("todo", "rest", "todo", 1),
    },
    {
      id: "nested_sub",
      title: "Wire parent picker",
      item_type: "task",
      part_of: "top_goal",
      origin: "conv-main",
      created_at: iso(4 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("working", "agent_running", "working", 1),
    },
    {
      id: "personal_note",
      title: "Renew passport",
      item_type: "personal",
      created_at: iso(3 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("todo", "rest", "todo", 2),
    },
    {
      id: "auto_seen_task",
      title: "Nightly docs sync",
      item_type: "task",
      audience: "autonomous",
      done_at: iso(2 * HOUR),
      done_by: "auto",
      seen_at: iso(2 * HOUR),
      created_at: iso(8 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("done", "closed", "done", 0),
    },
  ];

  it("renders none of the #16100 controls when todos_v2 is false or omitted", async () => {
    await render({ todos: uxTodos, todosV2: false, selectedId: "auto_seen_task" });
    expect(host.querySelector("[data-testid=todo-detail-change-parent]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-parent-panel]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-item-type]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-unsee-btn]")).toBeNull();
  });

  it("re-parents and promotes a single todo via TodoParentPicker without interrupting running Agents", async () => {
    let currentTodos = uxTodos;
    api.mockImplementation(async (path: string, init?: unknown) => {
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos/reorganize") {
        const body = (init as { json?: { ids: string[]; part_of?: string } })?.json;
        currentTodos = currentTodos.map((td) =>
          body?.ids.includes(td.id) ? { ...td, part_of: body.part_of || undefined } : td,
        );
        return { updated: currentTodos.filter((td) => body?.ids.includes(td.id)) };
      }
      if (path === "/todos") return { todos: currentTodos };
      return {};
    });

    const openMoreMenuItem = async (label: string) => {
      await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-more-menu] button")!.click());
      await flush();
      const item = [...document.querySelectorAll<HTMLElement>("[role=menuitem]")].find((el) =>
        el.textContent?.includes(label),
      )!;
      expect(item, `menu item "${label}"`).toBeTruthy();
      await act(async () => item.click());
      await flush();
    };

    await render({ todos: uxTodos, todosV2: true, selectedId: "top_goal" });

    // Open parent picker via sticky bar ⋯ menu: excludes self (top_goal), descendant (nested_sub), and done (auto_seen_task)
    await openMoreMenuItem(t("todos.detail_change_parent"));

    const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-detail-parent-select]")!;
    const optionValues = [...select.options].map((o) => o.value);
    expect(optionValues).toEqual(["", "other_goal", "personal_note"]);

    // Re-parent top_goal under other_goal
    await act(async () => {
      select.value = "other_goal";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-apply]")!.click());
    await flush();

    expect(api).toHaveBeenCalledWith(
      "/todos/reorganize",
      expect.objectContaining({
        method: "POST",
        json: {
          ids: ["top_goal"],
          part_of: "other_goal",
          include_children: false,
          transfer_supervision: false,
        },
      }),
    );
    expect(api).toHaveBeenCalledWith("/todos", expect.anything());
    expect(host.querySelector("[data-testid=todo-detail-parent-panel]")).toBeNull();

    // Now open parent picker again via ⋯ menu and promote top_goal back to top-level in one click
    await openMoreMenuItem(t("todos.detail_change_parent"));
    const promoteBtn = host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-promote]")!;
    expect(promoteBtn).toBeTruthy();
    await act(async () => promoteBtn.click());
    await flush();

    expect(api).toHaveBeenCalledWith(
      "/todos/reorganize",
      expect.objectContaining({
        method: "POST",
        json: {
          ids: ["top_goal"],
          part_of: "",
          include_children: false,
          transfer_supervision: false,
        },
      }),
    );

    // Turning todos_v2 off removes the sticky bar immediately
    await act(async () => patchAssistant({ todos_v2: false }));
    await flush();
    expect(host.querySelector("[data-testid=todo-detail-sticky-bar]")).toBeNull();
  });

  it("toggles personal/task in detail via PATCH /todos/{id}", async () => {
    let currentTodos = uxTodos;
    api.mockImplementation(async (path: string, init?: unknown) => {
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos/personal_note" && (init as { method?: string })?.method === "PATCH") {
        const body = (init as { json?: { item_type?: "personal" | "task" } })?.json;
        currentTodos = currentTodos.map((td) =>
          td.id === "personal_note" ? { ...td, item_type: body?.item_type } : td,
        );
        return { todo: currentTodos.find((td) => td.id === "personal_note") };
      }
      if (path === "/todos") return { todos: currentTodos };
      return {};
    });

    await render({ todos: uxTodos, todosV2: true, selectedId: "personal_note" });

    // Detail item_type switcher starts on "personal"
    const typeGroup = host.querySelector("[data-testid=todo-detail-item-type]")!;
    expect(typeGroup).toBeTruthy();
    const personalBtn = typeGroup.querySelector<HTMLButtonElement>('[data-item-type="personal"]')!;
    const taskBtn = typeGroup.querySelector<HTMLButtonElement>('[data-item-type="task"]')!;
    expect(personalBtn.getAttribute("aria-checked")).toBe("true");
    expect(taskBtn.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector("[data-testid=todo-detail-template-badge]")).toBeNull();

    // Toggle to "task" -> calls PATCH /todos/personal_note with { item_type: "task" } and refreshes
    await act(async () => taskBtn.click());
    await flush();

    expect(api).toHaveBeenCalledWith(
      "/todos/personal_note",
      expect.objectContaining({
        method: "PATCH",
        json: { item_type: "task" },
      }),
    );
    expect(api).toHaveBeenCalledWith("/todos", expect.anything());
    expect(host.querySelector('[data-testid=todo-detail-item-type] [data-item-type="task"]')?.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector("[data-testid=todo-detail-template-badge]")).toBeNull();
  });

  it("exposes Mark unread button on seen/auto-seen todos under todos_v2 and calls DELETE /todos/{id}/seen", async () => {
    let currentTodos = uxTodos;
    api.mockImplementation(async (path: string, init?: unknown) => {
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos/auto_seen_task/seen" && (init as { method?: string })?.method === "DELETE") {
        currentTodos = currentTodos.map((td) =>
          td.id === "auto_seen_task" ? { ...td, seen_at: null } : td,
        );
        return { todo: currentTodos.find((td) => td.id === "auto_seen_task") };
      }
      if (path === "/todos") return { todos: currentTodos };
      return {};
    });

    // Unseen open todo does not show Mark unread in ⋯ menu
    await render({ todos: uxTodos, todosV2: true, selectedId: "personal_note" });
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-more-menu] button")!.click());
    await flush();
    expect([...document.querySelectorAll<HTMLElement>("[role=menuitem]")].some((el) => el.textContent?.includes(t("todos.detail_mark_unread")))).toBe(false);
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();

    // Auto-seen completed autonomous task shows Mark unread inside sticky bar ⋯ menu
    await act(async () => root.unmount());
    remountRoot();
    await render({ todos: uxTodos, todosV2: true, selectedId: "auto_seen_task" });

    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-more-menu] button")!.click());
    await flush();
    const unseeItem = [...document.querySelectorAll<HTMLElement>("[role=menuitem]")].find((el) =>
      el.textContent?.includes(t("todos.detail_mark_unread")),
    )!;
    expect(unseeItem).toBeTruthy();

    await act(async () => unseeItem.click());
    await flush();

    expect(api).toHaveBeenCalledWith(
      "/todos/auto_seen_task/seen",
      expect.objectContaining({ method: "DELETE" }),
    );
    expect(api).toHaveBeenCalledWith("/todos", expect.anything());

    // Turning todos_v2 off hides the sticky bar immediately
    await act(async () => patchAssistant({ todos_v2: false }));
    await flush();
    expect(host.querySelector("[data-testid=todo-detail-sticky-bar]")).toBeNull();
  });
});
