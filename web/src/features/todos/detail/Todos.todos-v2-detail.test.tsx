// @vitest-environment jsdom
import { todoID } from "../../../lib/ids-wire";
import { todoBlockerID } from "../../../lib/todo-wait-wire";
import { act } from "react";
import { describe, expect, it, vi } from "vitest";
import type { Todo } from "../../../lib/todos";
import { api, flush, host, HOUR, iso, kbProjects, patchAssistant, render, remountRoot, root, sampleTodos, seed, t, testBoard, TodosView, view } from "../testdata/render-todos-v2";

describe("TodosView TodoPlanEditor, ARIA/keyboard a11y, and ja localization polish (#17696)", () => {
  it("renders a non-empty None project option under todos_v2=true with zero React key warnings", async () => {
    const errSpy = vi.spyOn(console, "error").mockImplementation(() => {});
    try {
      await render({ todos: sampleTodos, todosV2: true, selectedId: "personal_plain" });
      const select = host.querySelector<HTMLSelectElement>("[data-testid=todo-plan-project]")!;
      expect(select).toBeTruthy();
      expect(select.options[0]?.value).toBe("");
      expect(select.options[0]?.textContent).toBe(t("todos.project_none"));
      expect(select.options[0]?.textContent?.trim().length).toBeGreaterThan(0);
      const keyWarnings = errSpy.mock.calls.filter((args) =>
        args.some((arg) => typeof arg === "string" && arg.includes('unique "key" prop')),
      );
      expect(keyWarnings).toEqual([]);
    } finally {
      errSpy.mockRestore();
    }
  });

  it("avoids nested interactive controls in list rows and exposes aria-expanded on fold toggles and keyboard-reachable agent cards", async () => {
    const a11yTodos: Todo[] = [
      {
        id: "open_item",
        title: "Active work item",
        agents: [{ machine_id: "m1", session_id: "s-live", linked_at: iso(1 * HOUR), title: "Live worker" }],
        created_at: iso(3 * HOUR),
        updated_at: iso(1 * HOUR),
        view: view("working", "agent_running", "working", 0),
      },
      {
        id: "done_item",
        title: "Finished work item",
        done_at: iso(1 * HOUR),
        created_at: iso(4 * HOUR),
        updated_at: iso(1 * HOUR),
        view: view("done", "closed", "done", 0),
      },
      {
        id: "cancelled_item",
        title: "Cancelled work item",
        cancelled_at: iso(1 * HOUR),
        created_at: iso(5 * HOUR),
        updated_at: iso(1 * HOUR),
        view: view("cancelled", "cancelled", "cancelled", 0),
      },
    ];
    await render({
      todos: a11yTodos,
      sessions: {
        m1: [{ id: "s-live", machine_id: "m1", session_id: "s-live", agent: "claude", title: "Live worker", cwd: "/repo", state: "working", updated_at: iso(5 * 60_000) }],
      },
      todosV2: true,
      grouping: "folder",
      selectedId: "open_item",
    });

    // Zero interactive controls nested inside role="button" or <button> across the entire view
    expect(host.querySelectorAll('[role="button"] button, [role="button"] input, [role="button"] a')).toHaveLength(0);
    expect(host.querySelectorAll("button button, button input, button a")).toHaveLength(0);

    // Done & Cancelled fold toggles carry accurate aria-expanded
    const doneFold = host.querySelector<HTMLButtonElement>("[data-testid=todos-done-fold]")!;
    expect(doneFold.getAttribute("aria-expanded")).toBe("false");
    await act(async () => doneFold.click());
    await flush();
    expect(doneFold.getAttribute("aria-expanded")).toBe("true");

    const cancelledFold = host.querySelector<HTMLButtonElement>("[data-testid=todos-cancelled-fold]")!;
    expect(cancelledFold.getAttribute("aria-expanded")).toBe("false");
    await act(async () => cancelledFold.click());
    await flush();
    expect(cancelledFold.getAttribute("aria-expanded")).toBe("true");

    // Active agent card uses a native keyboard-focusable <button> sibling to Unlink
    const agentOpen = host.querySelector<HTMLButtonElement>("[data-testid=todo-agent-open]")!;
    expect(agentOpen).toBeTruthy();
    expect(agentOpen.tagName).toBe("BUTTON");
    expect(agentOpen.type).toBe("button");
    expect(agentOpen.querySelector("button")).toBeNull();
  });

  it("localizes ja v2_labs_badge and mergetrain_position_badge and keeps en/zh-Hans/ja parity", async () => {
    const [enTodos, zhTodos, jaTodos] = await Promise.all([
      import("../../../i18n/locales/en/todos.json"),
      import("../../../i18n/locales/zh-Hans/todos.json"),
      import("../../../i18n/locales/ja/todos.json"),
    ]);
    expect(jaTodos.default.v2_labs_badge).not.toBe(enTodos.default.v2_labs_badge);
    expect(jaTodos.default.v2_labs_badge).toContain("ラボ");
    expect(jaTodos.default.mergetrain_position_badge).not.toBe(enTodos.default.mergetrain_position_badge);
    expect(jaTodos.default.mergetrain_position_badge).toContain("{position}");
    expect(jaTodos.default.mergetrain_position_badge).toContain("{state}");
    for (const key of ["detail_focus_region", "detail_focus_less", "detail_audit_group"] as const) {
      expect(enTodos.default[key]).toBeTruthy();
      expect(zhTodos.default[key]).toBeTruthy();
      expect(jaTodos.default[key]).toBeTruthy();
    }
  });
});

describe("TodoDetail dual template, default-expanded sections & status summary under todos_v2 (#14777, #14851)", () => {
  const longNotes =
    "Line 1: Context about the migration plan.\nLine 2: Ensure backward compatibility.\nLine 3: Keep first screen bundle within budget.\nLine 4: Verify rollback path.\nLine 5: Validate i18n keys.\nLine 6: Ship clean PR.";

  const dualTodos: Todo[] = [
    {
      id: "personal_note",
      title: "Pick up groceries",
      audience: "human",
      notes: "Milk and eggs",
      created_at: iso(5 * HOUR),
      updated_at: iso(4 * HOUR),
      view: view("todo", "rest", "todo", 0),
    },
    {
      id: "goal_parent",
      title: "Ship Todos V2",
      direction_id: "dir-platform",
      created_at: iso(8 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("working", "agent_running", "working", 0),
    },
    {
      id: "work_goal_active",
      title: "Implement dual-template detail page",
      part_of: "goal_parent",
      direction_id: "dir-platform",
      priority: "high",
      notes: longNotes,
      pr_url: "https://github.com/nwverse/persona/pull/14777",
      agents: [
        { machine_id: "m1", session_id: "s-active", linked_at: iso(2 * HOUR), title: "Frontend worker" },
        { machine_id: "m1", session_id: "s-past", linked_at: iso(4 * HOUR), released_at: iso(3 * HOUR), title: "Earlier planner", cwd: "/repo/web" },
      ],
      created_at: iso(4 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("working", "agent_running", "working", 1),
    },
    {
      id: "work_goal_with_due",
      title: "Prepare launch notes",
      part_of: "goal_parent",
      due_date: "2026-12-01",
      supervision: { supervisor: "main", state: "needs_user" },
      created_at: iso(3 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("working", "agent_running", "working", 2),
    },
  ];

  const activeSessions = {
    m1: [
      {
        id: "s-active",
        machine_id: "m1",
        session_id: "s-active",
        agent: "claude",
        title: "Frontend worker",
        cwd: "/repo/web",
        state: "working",
        updated_at: iso(10 * 60_000),
      },
    ],
  };

  it("keeps TodoDetail DOM 100% identical when todos_v2 is false or omitted by an older Hub", async () => {
    // Compare both detail views once the same sections have answered: on the classic page the empty ones are chips (D-6),
    // the external sources' among them once its lazy list has answered.
    const waitForWorkspaceNaming = () => vi.waitFor(() => {
      for (const chip of ["naming", "decision", "source"]) expect(host.querySelector(`[data-testid=todo-add-chip-${chip}]`)).toBeTruthy();
    });
    await render({
      todos: dualTodos,
      sessions: activeSessions,
      todosV2: undefined,
      selectedId: "work_goal_active",
      leaders: ["dir-platform"],
      conversations: [{ machine_id: "m1", session_id: "dir-platform", title: "Platform Direction" }],
    });
    await waitForWorkspaceNaming();
    expect(host.querySelector("[data-testid=todo-detail-ownership]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-status-summary]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-priority-subtle]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-summary-open-active-agent]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-personal-fields-toggle]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-notes-collapsed]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-open-active-agent]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-open-pr]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-add-agent]")).toBeNull();
    // Released agent history remains collapsed by default in legacy view
    expect(host.querySelector("[data-testid=todo-detail]")?.textContent).not.toContain("Earlier planner");
    const legacyDetailHtml = host.querySelector("[data-testid=todo-detail]")?.innerHTML;

    await act(async () => root.unmount());
    remountRoot();
    await render({
      todos: dualTodos,
      sessions: activeSessions,
      todosV2: false,
      selectedId: "work_goal_active",
      leaders: ["dir-platform"],
      conversations: [{ machine_id: "m1", session_id: "dir-platform", title: "Platform Direction" }],
    });
    await waitForWorkspaceNaming();
    expect(host.querySelector("[data-testid=todo-detail]")?.innerHTML).toBe(legacyDetailHtml);
  });

  it("keeps personal to-dos on the lightweight template under todos_v2=true", async () => {
    await render({ todos: dualTodos, todosV2: true, selectedId: "personal_note" });
    // Personal template keeps sticky top bar with Complete primary CTA & Hand to agent secondary CTA,
    // hides empty engineering panels (external sources, repos, workspace naming, Current Agents (0), causal trace, decisions, thread, wait-on-PR).
    expect(host.querySelector("[data-testid=todo-detail-template-badge]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-sticky-bar]")).toBeTruthy();
    expect(host.querySelector("[data-testid=todo-detail-ownership]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-status-summary]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-personal-fields-toggle]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-subtasks]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-current-agents]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-causal-trace]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-decisions]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-workspace-naming-disclosure]")).toBeNull();
    expect(host.querySelector("[data-todo-repositories]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-add-pr-blocker-btn]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-plan]")).toBeTruthy();
    expect(host.querySelector("[data-testid=todo-plan-priority]")?.className).toContain("text-ink-3");
    expect(host.querySelector("[data-testid=todo-open-active-agent]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-add-agent]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-toggle-done]")?.className).toContain("bg-accent-ink");
    expect(host.querySelector("[data-testid=todo-hand-over]")).toBeTruthy();

    // Parent goal action is available cleanly inside the ⋯ menu when eligible parents exist
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-more-menu] button")!.click());
    await flush();
    const menuTexts = [...document.querySelectorAll<HTMLElement>("[role=menuitem]")].map((el) => el.textContent ?? "");
    expect(menuTexts.some((txt) => txt.includes(t("todos.detail_change_parent")))).toBe(true);
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();

    // A lone personal to-do with no direction, parent, children, or eligible reorganization targets omits the ownership breadcrumb
    await act(async () => root.unmount());
    remountRoot();
    await render({ todos: [dualTodos[0]], todosV2: true, selectedId: "personal_note" });
    expect(host.querySelector("[data-testid=todo-detail-ownership]")).toBeNull();
  });

  it("keeps a stopped task's completion on the full detail's existing action only", async () => {
    const stopped: Todo = {
      id: "stopped_verify",
      title: "Review the release summary",
      created_at: iso(5 * HOUR),
      updated_at: iso(1 * HOUR),
      supervision: { supervisor: "main", state: "user_check" },
      view: view("just_finished", "finished_unseen", "ready", 0),
    };
    await render({ todos: [stopped], todosV2: true, selectedId: stopped.id });
    expect(host.textContent).toContain(stopped.title);
    expect(host.querySelectorAll("[data-testid=verification-complete]")).toHaveLength(0);
    expect(host.querySelectorAll("[data-testid=todo-toggle-done]")).toHaveLength(1);
    expect(host.querySelector("[data-testid=todo-toggle-done]")?.textContent).toBe(t("todos.complete"));
  });

  it("converges sticky top action bar, deduplicates meta row, keeps primary workspace expanded, and default-collapses secondary audit sections under todos_v2=true", async () => {
    let decisionsFetchCount = 0;
    api.mockImplementation(async (path: string) => {
      if (path.includes("/kb")) return { items: kbProjects };
      if (path.startsWith("/todos/work_goal_active/decisions")) {
        decisionsFetchCount++;
        return {
          decisions: [
            {
              id: "d1",
              todo_id: "work_goal_active",
              question: "Keep sections expanded by default?",
              choice: "Yes, expand primary workspace",
              reason: "Keep primary execution open and fold audit sections",
              source: "manual",
              source_machine: "",
              source_session: "",
              source_message: "",
              supersedes_id: "",
              superseded_by: "",
              created_at: iso(1 * HOUR),
            },
          ],
        };
      }
      return {};
    });

    await render({
      todos: dualTodos,
      sessions: activeSessions,
      todosV2: true,
      selectedId: "work_goal_active",
      leaders: ["dir-platform"],
      conversations: [{ machine_id: "m1", session_id: "dir-platform", title: "Platform Direction" }],
    });

    // Sticky top action bar holds breadcrumbs on left and single primary CTA + secondary actions + ⋯ menu on right (#18345)
    const stickyBar = host.querySelector<HTMLElement>("[data-testid=todo-detail-sticky-bar]")!;
    expect(stickyBar).toBeTruthy();
    expect(stickyBar.className).toContain("sticky");
    expect(stickyBar.className).toContain("top-0");
    expect(stickyBar.className).toContain("bg-surface/95");
    expect(stickyBar.className).toContain("border-b");
    const ownership = stickyBar.querySelector<HTMLElement>("[data-testid=todo-detail-ownership]")!;
    expect(ownership).toBeTruthy();
    expect(host.querySelector("[data-testid=todo-detail-status-summary]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-summary-open-active-agent]")).toBeNull();
    expect(ownership.querySelector("[data-testid=todo-detail-direction]")?.textContent).toContain("Platform Direction");
    const parentLink = ownership.querySelector<HTMLButtonElement>("[data-testid=todo-detail-parent-link]")!;
    expect(parentLink.textContent).toContain("Ship Todos V2");

    // Single primary blue CTA in sticky bar (no duplicate bottom action bar or second top blue CTA)
    const openAgentBtns = host.querySelectorAll<HTMLButtonElement>("[data-testid=todo-open-active-agent]");
    expect(openAgentBtns).toHaveLength(1);
    expect(openAgentBtns[0].textContent).toBe(t("todos.detail_open_active_agent"));
    expect(openAgentBtns[0].className).toContain("bg-accent-ink");
    const openPrLink = host.querySelector<HTMLAnchorElement>("[data-testid=todo-open-pr]")!;
    expect(openPrLink.getAttribute("href")).toBe("https://github.com/nwverse/persona/pull/14777");
    expect(openPrLink.getAttribute("target")).toBe("_blank");
    expect(openPrLink.getAttribute("rel")).toBe("noopener noreferrer");

    // Current Agents has no flex-1 blank void under todos_v2
    expect(host.querySelector<HTMLElement>("[data-testid=todo-current-agents]")?.className).not.toContain("flex-1");

    // Meta row beneath title is the single home for status badge & active agent count
    const metaRow = host.querySelector<HTMLElement>("[data-testid=todo-detail-meta]")!;
    expect(metaRow).toBeTruthy();
    expect(metaRow.querySelector("[data-testid=todo-detail-status]")?.textContent).toBeTruthy();
    expect(metaRow.textContent).toContain(t("todos.agent_count", { count: 1 }));

    // Right detail pane relaxes max-w to 880px and elevates Notes directly before plan metadata (#17938)
    const detailPane = host.querySelector<HTMLElement>("[data-testid=todo-detail]")!;
    expect(detailPane.className).toContain("max-w-[880px]");
    const notesEl = host.querySelector<HTMLElement>("[data-testid=todo-detail-notes]")!;
    const planEl = host.querySelector<HTMLElement>("[data-testid=todo-plan]")!;
    expect(notesEl).toBeTruthy();
    expect(planEl).toBeTruthy();
    expect(notesEl.compareDocumentPosition(planEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(host.querySelector("[data-testid=todo-plan-project]")?.className).toContain("max-w-md");
    expect(host.querySelector("[data-testid=todo-plan-project]")?.className).not.toContain("max-w-56");

    // Primary workspace (plan fields with muted priority, auto-grow title & notes, active agents) stays expanded by default
    expect(host.querySelector("[data-testid=todo-detail-personal-fields-toggle]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-plan-priority]")?.className).toContain("text-ink-3");
    expect(host.querySelector("[data-testid=todo-detail-notes-collapsed]")).toBeNull();
    expect(host.querySelector<HTMLTextAreaElement>("[data-testid=todo-detail-notes-input]")?.value).toBe(longNotes);

    // DecisionsSection starts collapsed and lazy-loads /decisions?all=1 ONLY on expand (#18345)
    expect(decisionsFetchCount).toBe(0);
    const decisionsToggle = host.querySelector<HTMLButtonElement>("[data-testid=todo-decisions-toggle]")!;
    expect(decisionsToggle).toBeTruthy();
    expect(decisionsToggle.getAttribute("aria-expanded")).toBe("false");
    expect(decisionsToggle.textContent).toContain(t("todos.decisions_title"));
    expect(host.querySelector("[data-testid=todo-decisions]")?.textContent).not.toContain("Keep sections expanded by default?");
    await act(async () => decisionsToggle.click());
    await flush();
    expect(decisionsFetchCount).toBe(1);
    expect(decisionsToggle.getAttribute("aria-expanded")).toBe("true");
    expect(decisionsToggle.textContent).toContain("1");
    expect(host.querySelector("[data-testid=todo-decisions]")?.textContent).toContain("Keep sections expanded by default?");

    // Participated (released) agents sit in unified DetailAuditDisclosure and open read-only history on click
    expect(host.querySelector("[data-testid=todo-detail]")?.textContent).not.toContain("Earlier planner");
    const releasedToggle = host.querySelector<HTMLButtonElement>("[data-testid=todo-released-agents-toggle]")!;
    expect(releasedToggle).toBeTruthy();
    expect(releasedToggle.getAttribute("aria-expanded")).toBe("false");
    expect(releasedToggle.textContent).toContain(t("todos.released_title"));
    expect(releasedToggle.textContent).toContain("1");
    await act(async () => releasedToggle.click());
    await flush();
    expect(releasedToggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-testid=todo-released-agent-open]")?.textContent).toContain("Earlier planner");

    // Clicking parent link navigates to parent goal, which displays its subtasks summary & checklist expanded by default
    await act(async () => parentLink.click());
    await flush();
    expect(host.querySelector("[data-testid=todo-detail-summary-subtasks]")?.textContent).toContain("0/2");
    const subtasks = host.querySelector("[data-testid=todo-detail-subtasks]");
    expect(subtasks).toBeTruthy();
    const subtaskIds = [...subtasks!.querySelectorAll<HTMLElement>("[data-testid=todo-detail-subtask-item]")].map(
      (el) => el.dataset.subtaskId,
    );
    expect(subtaskIds).toEqual(["work_goal_active", "work_goal_with_due"]);

    // Clicking a subtask with due_date keeps schedule/reminder expanded
    await act(async () =>
      subtasks!.querySelector<HTMLButtonElement>('[data-testid=todo-detail-subtask-item][data-subtask-id="work_goal_with_due"]')!.click(),
    );
    await flush();
    expect(host.querySelector("[data-testid=todo-detail-personal-fields-toggle]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-plan]")).toBeTruthy();

    // Turning todos_v2 off immediately reverts TodoDetail to legacy layout
    await act(async () => patchAssistant({ todos_v2: false }));
    await flush();
    expect(host.querySelector("[data-testid=todo-detail-sticky-bar]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-ownership]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-status-summary]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-detail-subtasks]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-open-active-agent]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-add-agent]")).toBeNull();
  });

  it("unifies wait, active blockers, repo gate, and merge-train into one progressive focus banner and default-collapses responsible & thread under todos_v2=true", async () => {
    const complexTodo: Todo = {
      id: "complex_focus",
      title: "Roll out multi-repo release",
      origin: "conv-main",
      pr_url: "https://github.com/nwverse/persona/pull/17696",
      responsible: { kind: "person", name: "Alex Reviewer" },
      thread: { channel: "feishu", chat_id: "oc_1", thread_id: "omt_1", title: "Release coordination" },
      wait: { kind: "person_reply", waiting_on: "Alex Reviewer", wake_condition: "When sign-off arrives" },
      active_blockers: [
        { id: todoBlockerID("blk_1"), kind: "external_pr", target_ref: "https://github.com/nwverse/persona/pull/17000", state: "active" },
      ],
      repo_gate: {
        state: "blocked_ci",
        target_count: 2,
        ready_count: 1,
        reference_count: 0,
        blocking_repo: "nwverse/persona",
        blocking_pr: "https://github.com/nwverse/persona/pull/17696",
        reason: "ci_failed",
      },
      created_at: iso(4 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("parked", "external_wait", "parked", 0),
    };
    api.mockImplementation(async (path: string) => {
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos/mergetrain") {
        return {
          repos: [],
          by_todo: {
            complex_focus: {
              repo_key: "nwverse/persona",
              position: 2,
              ahead_pr_url: "https://github.com/nwverse/persona/pull/17690",
              state: "queued",
            },
          },
        };
      }
      if (path.includes("/repositories")) return { revision: 1, repositories: [] };
      return {};
    });

    seed({ features: ["todo_view", "todo_threads"] });
    await render({ todos: [complexTodo], todosV2: true, selectedId: "complex_focus" });
    // Ensure todo_threads feature is set after render helper
    seed({ features: ["todo_view", "todo_threads"] });
    await act(async () => root.render(<TodosView selectedId="complex_focus" />));
    await flush();

    // Only ONE focus banner container exists; blocked repo_gate AND clickable active_blockers BOTH render immediately (#18345)
    expect(host.querySelectorAll("[data-testid=todo-detail-focus-banner]")).toHaveLength(1);
    const focus = host.querySelector<HTMLElement>("[data-testid=todo-detail-focus-banner]")!;
    expect(focus.getAttribute("data-focus-count")).toBe("4");
    expect(focus.querySelector("[data-testid=todo-detail-repo-gate]")).toBeTruthy();
    expect(focus.querySelector("[data-testid=todo-active-blockers]")).toBeTruthy();
    expect(focus.querySelector("[data-testid=todo-active-blocker-link]")).toBeTruthy();
    expect(focus.querySelector("[data-testid=todo-cancel-blocker-blk_1]")).toBeTruthy();
    // No duplicate repo gate inside repositories section
    expect(host.querySelectorAll("[data-testid=todo-detail-repo-gate]")).toHaveLength(1);
    // Remaining secondary signals (wait + merge train) start collapsed behind clickable chips and one aria-expanded toggle
    const moreBtn = focus.querySelector<HTMLButtonElement>("[data-testid=todo-detail-focus-more]")!;
    expect(moreBtn.getAttribute("aria-expanded")).toBe("false");
    expect(focus.querySelector("[data-testid=todo-detail-focus-extra]")).toBeNull();
    const waitChipBtn = focus.querySelector<HTMLButtonElement>("[data-testid=todo-detail-focus-chip-wait]")!;
    expect(waitChipBtn.tagName).toBe("BUTTON");

    // Expanding reveals wait info and merge train inside the same unified focus banner
    await act(async () => moreBtn.click());
    await flush();
    expect(moreBtn.getAttribute("aria-expanded")).toBe("true");
    expect(focus.querySelector("[data-testid=todo-detail-mergetrain]")).toBeTruthy();
    expect(focus.querySelector("[data-task-wait-info]")).toBeTruthy();

    // Responsible and Thread sections start collapsed with counts/summaries and expand on click
    const respToggle = host.querySelector<HTMLButtonElement>("[data-testid=todo-responsible-toggle]")!;
    expect(respToggle.getAttribute("aria-expanded")).toBe("false");
    expect(respToggle.textContent).toContain("Alex Reviewer");
    expect(host.querySelector("[data-testid=todo-responsible-name]")).toBeNull();
    await act(async () => respToggle.click());
    await flush();
    expect(respToggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-testid=todo-responsible-name]")?.textContent).toBe("Alex Reviewer");

    const threadToggle = host.querySelector<HTMLButtonElement>("[data-testid=todo-thread-toggle]")!;
    expect(threadToggle.getAttribute("aria-expanded")).toBe("false");
    expect(threadToggle.textContent).toContain("Release coordination");
    expect(host.querySelector("[data-testid=todo-thread-line]")).toBeNull();
    await act(async () => threadToggle.click());
    await flush();
    expect(threadToggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-testid=todo-thread-line]")?.textContent).toContain("Release coordination");
  });
});

describe("TodosView Sub-PR 3 scene-based detail workspace, sticky bar, subtasks/after, and editor ergonomics (#18345)", () => {
  it("preserves non-empty historical attachments on personal todos while keeping empty engineering panels hidden", async () => {
    const personalWithHistory: Todo = {
      id: "personal_hist",
      title: "Personal with history",
      item_type: "personal",
      audience: "human",
      thread: { channel: "feishu", chat_id: "oc_1", thread_id: "omt_9", title: "Family chat" },
      agents: [
        { machine_id: "m1", session_id: "s-hist", linked_at: iso(5 * HOUR), released_at: iso(2 * HOUR), title: "Past helper", cwd: "/home/me" },
      ],
      after: ["prereq_1"],
      created_at: iso(6 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("todo", "rest", "todo", 0),
    };
    const prereqTodo: Todo = {
      id: "prereq_1",
      title: "Buy train ticket",
      item_type: "personal",
      created_at: iso(7 * HOUR),
      updated_at: iso(2 * HOUR),
      view: view("todo", "rest", "todo", 0),
    };

    seed({ features: ["todo_view", "todo_threads"] });
    await render({ todos: [personalWithHistory, prereqTodo], todosV2: true, selectedId: "personal_hist" });
    seed({ features: ["todo_view", "todo_threads"] });
    await act(async () => root.render(<TodosView selectedId="personal_hist" />));
    await flush();

    // Empty engineering panels remain hidden on personal template
    expect(host.querySelector("[data-testid=todo-current-agents]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-causal-trace]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-decisions]")).toBeNull();
    expect(host.querySelector("[data-todo-repositories]")).toBeNull();
    expect(host.querySelector("[data-testid=todo-workspace-naming-disclosure]")).toBeNull();

    // Non-empty historical attachments are preserved on-demand
    expect(host.querySelector("[data-testid=todo-released-agents-toggle]")?.textContent).toContain("1");
    expect(host.querySelector("[data-testid=todo-thread-toggle]")?.textContent).toContain("Family chat");
    expect(host.querySelector('[data-testid=todo-detail-prerequisite-item][data-prerequisite-id="prereq_1"]')?.textContent).toContain("Buy train ticket");
  });

  it("supports sticky bar ⋯ Someday toggle, trash delete last, multiline title Esc revert, and notes saving/saved status", async () => {
    let currentTodo: Todo = {
      id: "todo_ergonomics",
      title: "Original title",
      notes: "Initial notes",
      item_type: "personal",
      created_at: iso(4 * HOUR),
      updated_at: iso(1 * HOUR),
      view: view("todo", "rest", "todo", 0),
    };
    api.mockImplementation(async (path: string, init?: unknown) => {
      const method = (init as { method?: string })?.method;
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos/todo_ergonomics/someday" && method === "PUT") {
        currentTodo = { ...currentTodo, someday_until: "9999-12-31T00:00:00Z" };
        return { todo: currentTodo };
      }
      if (path === "/todos/todo_ergonomics/someday" && method === "DELETE") {
        currentTodo = { ...currentTodo, someday_until: null };
        return { todo: currentTodo };
      }
      if (path === "/todos/todo_ergonomics" && method === "PATCH") {
        const patch = (init as { json?: Partial<Todo> })?.json ?? {};
        currentTodo = { ...currentTodo, ...patch, updated_at: iso(0) };
        return { todo: currentTodo };
      }
      if (path === "/todos") return { todos: [currentTodo] };
      return {};
    });

    await render({ todos: [currentTodo], todosV2: true, selectedId: "todo_ergonomics" });

    // Open ⋯ menu: Someday present, Delete is the last item
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-more-menu] button")!.click());
    await flush();
    const items = [...document.querySelectorAll<HTMLElement>("[role=menuitem]")];
    expect(items[items.length - 1]?.textContent).toContain(t("todos.delete_menu"));
    const somedayItem = items.find((el) => el.textContent?.includes(t("todos.detail_set_someday")))!;
    expect(somedayItem).toBeTruthy();
    await act(async () => somedayItem.click());
    await flush();
    expect(api).toHaveBeenCalledWith("/todos/todo_ergonomics/someday", expect.objectContaining({ method: "PUT" }));

    // Re-open ⋯ menu: now offers Remove from Someday (DELETE)
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-more-menu] button")!.click());
    await flush();
    const unsomedayItem = [...document.querySelectorAll<HTMLElement>("[role=menuitem]")].find((el) =>
      el.textContent?.includes(t("todos.detail_remove_someday")),
    )!;
    expect(unsomedayItem).toBeTruthy();
    await act(async () => unsomedayItem.click());
    await flush();
    expect(api).toHaveBeenCalledWith("/todos/todo_ergonomics/someday", expect.objectContaining({ method: "DELETE" }));

    // Title auto-grow textarea: Escape reverts unsaved edit without PATCH
    const titleEl = host.querySelector<HTMLTextAreaElement>("[data-testid=todo-detail-title]")!;
    expect(titleEl.tagName).toBe("TEXTAREA");
    expect(titleEl.getAttribute("aria-label")).toBe(t("todos.title_label"));
    const taSetter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    await act(async () => {
      taSetter.call(titleEl, "Draft cancelled title");
      titleEl.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(titleEl.value).toBe("Draft cancelled title");
    await act(async () => {
      titleEl.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(titleEl.value).toBe("Original title");

    // Notes save shows lightweight "Saved" status
    const notesEl = host.querySelector<HTMLTextAreaElement>("[data-testid=todo-detail-notes-input]")!;
    await act(async () => {
      taSetter.call(notesEl, "Updated notes content");
      notesEl.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      notesEl.dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
    });
    await flush();
    expect(host.querySelector("[data-testid=todo-notes-status]")?.textContent).toBe(t("todos.notes_saved"));
  });

  it("supports isolated subtask checkbox toggle, inline subtask quick-create, prerequisite (after) editor, and plan date presets", async () => {
    let currentTodos: Todo[] = [
      {
        id: "goal_main",
        title: "Launch Todos v2 detail",
        origin: "conv-1",
        after: ["dep_existing"],
        created_at: iso(6 * HOUR),
        updated_at: iso(2 * HOUR),
        view: view("working", "agent_running", "working", 0),
      },
      {
        id: "sub_1",
        title: "Polish sticky bar",
        part_of: "goal_main",
        origin: "conv-1",
        created_at: iso(5 * HOUR),
        updated_at: iso(1 * HOUR),
        view: view("todo", "rest", "todo", 0),
      },
      {
        id: "dep_existing",
        title: "Merge Sub-PR 2",
        origin: "conv-1",
        done_at: iso(3 * HOUR),
        created_at: iso(8 * HOUR),
        updated_at: iso(3 * HOUR),
        view: view("done", "closed", "done", 0),
      },
      {
        id: "dep_candidate",
        title: "Verify bundle budget",
        origin: "conv-1",
        created_at: iso(7 * HOUR),
        updated_at: iso(2 * HOUR),
        view: view("todo", "rest", "todo", 0),
      },
    ];
    api.mockImplementation(async (path: string, init?: unknown) => {
      const method = (init as { method?: string })?.method;
      const body = (init as { json?: Record<string, unknown> })?.json;
      if (path.includes("/kb")) return { items: kbProjects };
      if (path === "/todos" && method === "POST") {
        const created: Todo = {
          id: "sub_new",
          title: String(body?.title ?? ""),
          created_at: iso(0),
          updated_at: iso(0),
          view: view("todo", "rest", "todo", 0),
        };
        currentTodos = [...currentTodos, created];
        return { todo: created };
      }
      if (path.startsWith("/todos/") && method === "PATCH") {
        const id = path.slice("/todos/".length);
        currentTodos = currentTodos.map((td) =>
          td.id === id
            ? {
                ...td,
                ...(body?.done === true ? { done_at: iso(0) } : body?.done === false ? { done_at: null } : {}),
                ...(typeof body?.part_of === "string" ? { part_of: body.part_of || undefined } : {}),
                ...(Array.isArray(body?.after) ? { after: body.after as string[] } : {}),
                ...(body && "due_date" in body ? { due_date: body.due_date as string | null, due_at: null } : {}),
                ...(body && "due_at" in body ? { due_at: body.due_at as string | null, due_date: null } : {}),
                ...(body && "remind_at" in body ? { remind_at: body.remind_at as string | null } : {}),
              }
            : td,
        );
        return { todo: currentTodos.find((td) => td.id === id) };
      }
      if (path === "/todos") return { todos: currentTodos };
      return {};
    });

    await render({ todos: currentTodos, todosV2: true, selectedId: "goal_main" });

    // Subtask checkbox is a sibling of the navigation button (never nested inside it)
    const toggleBtn = host.querySelector<HTMLButtonElement>('[data-testid=todo-detail-subtask-toggle][data-subtask-id="sub_1"]')!;
    const navBtn = host.querySelector<HTMLButtonElement>('[data-testid=todo-detail-subtask-item][data-subtask-id="sub_1"]')!;
    expect(toggleBtn).toBeTruthy();
    expect(navBtn).toBeTruthy();
    expect(navBtn.contains(toggleBtn)).toBe(false);
    expect(toggleBtn.contains(navBtn)).toBe(false);

    // Inline quick-create subtask
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-add-subtask-btn]")!.click());
    await flush();
    const subInput = host.querySelector<HTMLInputElement>("[data-testid=todo-detail-add-subtask-input]")!;
    const inputSetter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      inputSetter.call(subInput, "Add dark theme screenshots");
      subInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-add-subtask-submit]")!.click());
    await flush();
    expect(api).toHaveBeenCalledWith("/todos", expect.objectContaining({ method: "POST" }));
    expect(api).toHaveBeenCalledWith(
      "/todos/sub_new",
      expect.objectContaining({ method: "PATCH", json: { part_of: "goal_main" } }),
    );
    expect(host.querySelector('[data-testid=todo-detail-subtask-item][data-subtask-id="sub_new"]')?.textContent).toContain(
      "Add dark theme screenshots",
    );

    // Prerequisites (after): shows existing prerequisite and edits via PATCH /todos/{id}
    expect(host.querySelector('[data-testid=todo-detail-prerequisite-item][data-prerequisite-id="dep_existing"]')?.textContent).toContain(
      "Merge Sub-PR 2",
    );
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-prerequisites-edit-btn]")!.click());
    await flush();
    const afterSearch = host.querySelector<HTMLInputElement>("[data-testid=todo-detail-prerequisites-search]")!;
    await act(async () => {
      inputSetter.call(afterSearch, "budget");
      afterSearch.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    const candidateBtn = host.querySelector<HTMLButtonElement>('[data-testid=todo-detail-prerequisite-candidate][data-candidate-id="dep_candidate"]')!;
    expect(candidateBtn).toBeTruthy();
    await act(async () => candidateBtn.click());
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-prerequisites-apply]")!.click());
    await flush();
    expect(api).toHaveBeenCalledWith(
      "/todos/goal_main",
      expect.objectContaining({ method: "PATCH", json: { after: ["dep_existing", "dep_candidate"] } }),
    );

    // TodoPlanEditor quick presets & clear buttons for Due and Remind
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-plan-due-tomorrow]")!.click());
    await flush();
    expect(host.querySelector("[data-testid=todo-plan-due-clear]")).toBeTruthy();
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-plan-due-clear]")!.click());
    await flush();
    expect(api).toHaveBeenCalledWith("/todos/goal_main", expect.objectContaining({ method: "PATCH", json: { due_at: null } }));

    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-plan-remind-tomorrow]")!.click());
    await flush();
    expect(host.querySelector("[data-testid=todo-plan-remind-clear]")).toBeTruthy();
    await act(async () => host.querySelector<HTMLButtonElement>("[data-testid=todo-plan-remind-clear]")!.click());
    await flush();
    expect(api).toHaveBeenCalledWith("/todos/goal_main", expect.objectContaining({ method: "PATCH", json: { remind_at: null } }));
  });

  it.each([false, true])("keeps a failed start open in the list, parent progress and subtask checkbox (board: %s)", async (projected) => {
    const goal: Todo = { id: "goal", title: "Ship the update", item_type: "task", created_at: iso(4 * HOUR), updated_at: iso(4 * HOUR) };
    const failed: Todo = {
      id: "failed", title: "Publish the release", part_of: goal.id, origin: "conv-1",
      created_at: iso(3 * HOUR), updated_at: iso(HOUR), done_at: iso(HOUR), start_error: "Computer offline",
    };
    const completed: Todo = { ...failed, id: "completed", title: "Check the build", start_error: undefined };
    const todos = [goal, failed, completed];
    const board = testBoard([goal, completed]);
    board.status_groups = board.status_groups.map((group) => group.key === "needs_you"
      ? { ...group, total_count: 1, visible_count: 1, entries: [{ todo_id: todoID(failed.id) }] }
      : group);
    await render({ todos, todoBoard: projected ? board : null, todosV2: true, selectedId: goal.id });

    const listTick = host.querySelector('[data-todo="failed"] button[aria-label]');
    expect(listTick?.getAttribute("aria-label")).toBe(t("todos.complete_todo"));
    expect(host.querySelector("[data-testid=todo-detail-summary-subtasks]")?.textContent).toContain("1/2");
    const subtasks = host.querySelector("[data-testid=todo-detail-subtasks]")!;
    expect(subtasks.textContent).toContain(t("todos.detail_subtasks_section", { done: 1, total: 2 }));
    const tick = subtasks.querySelector<HTMLButtonElement>('[data-testid=todo-detail-subtask-toggle][data-subtask-id="failed"]')!;
    expect(tick?.getAttribute("aria-label")).toBe(t("todos.complete_todo"));
    expect(tick.getAttribute("aria-pressed")).toBe("false");
    expect(subtasks.querySelector('[data-testid=todo-detail-subtask-toggle][data-subtask-id="completed"]')).toBeNull();
    await act(async () => subtasks.querySelector<HTMLButtonElement>("[data-testid=todo-detail-subtasks-done-toggle]")!.click());
    expect(subtasks.querySelector('[data-testid=todo-detail-subtasks-done-list] [data-subtask-id="completed"]')).toBeTruthy();
    expect(subtasks.querySelector('[data-testid=todo-detail-subtasks-done-list] [data-subtask-id="failed"]')).toBeNull();

    await act(async () => tick.click());
    expect(api).toHaveBeenCalledWith("/todos/failed", expect.objectContaining({ method: "PATCH", json: { done: true } }));
  });

  it("keeps the completed subtasks disclosure choice across Labs toggles", async () => {
    const goal: Todo = {
      id: "goal", title: "Ship the update", item_type: "task", created_at: iso(4 * HOUR), updated_at: iso(4 * HOUR),
    };
    const pending: Todo = {
      id: "pending", title: "Check the release notes", part_of: goal.id, created_at: iso(3 * HOUR), updated_at: iso(3 * HOUR),
    };
    const completed: Todo = {
      id: "completed", title: "Check the build", part_of: goal.id, created_at: iso(2 * HOUR), updated_at: iso(HOUR), done_at: iso(HOUR),
    };
    const toggle = () => host.querySelector<HTMLButtonElement>("[data-testid=todo-detail-subtasks-done-toggle]");

    await render({ todos: [goal, pending, completed], todosV2: true, selectedId: goal.id });
    expect(toggle()?.getAttribute("aria-expanded")).toBe("false");
    await act(async () => toggle()!.click());
    expect(toggle()?.getAttribute("aria-expanded")).toBe("true");

    await act(async () => patchAssistant({ todos_v2: false }));
    expect(toggle()).toBeNull();
    await act(async () => patchAssistant({ todos_v2: true }));
    expect(toggle()?.getAttribute("aria-expanded")).toBe("true");
  });

  it("maintains full en/zh-Hans/ja parity for all Sub-PR 3 localization keys", async () => {
    const [enTodos, zhTodos, jaTodos, enRepos, zhRepos, jaRepos] = await Promise.all([
      import("../../../i18n/locales/en/todos.json"),
      import("../../../i18n/locales/zh-Hans/todos.json"),
      import("../../../i18n/locales/ja/todos.json"),
      import("../../../i18n/locales/en/task-repositories.json"),
      import("../../../i18n/locales/zh-Hans/task-repositories.json"),
      import("../../../i18n/locales/ja/task-repositories.json"),
    ]);
    const todoKeys = [
      "no_agents_v2",
      "notes_label",
      "notes_saving",
      "notes_saved",
      "due_clear",
      "remind_clear",
      "released_title",
      "decisions_title",
      "decisions_loading",
      "detail_set_someday",
      "detail_remove_someday",
      "detail_someday_set",
      "detail_someday_cleared",
      "detail_add_subtask",
      "detail_add_subtask_placeholder",
      "detail_subtask_created",
      "detail_prerequisites_title",
      "detail_prerequisites_add",
      "detail_prerequisites_edit",
      "detail_prerequisites_search",
      "detail_prerequisites_empty",
      "detail_prerequisites_remove",
      "detail_prerequisites_saved",
      "detail_parent_search_aria",
      "detail_parent_search_placeholder",
      "detail_parent_search_empty",
    ] as const;
    for (const key of todoKeys) {
      expect(enTodos.default[key], `en.todos.${key}`).toBeTruthy();
      expect(zhTodos.default[key], `zh-Hans.todos.${key}`).toBeTruthy();
      expect(jaTodos.default[key], `ja.todos.${key}`).toBeTruthy();
    }
    const repoKeys = [
      "quick_paste_aria",
      "quick_paste_placeholder",
      "quick_paste_submit",
      "quick_paste_invalid",
    ] as const;
    for (const key of repoKeys) {
      expect(enRepos.default[key], `en.task-repositories.${key}`).toBeTruthy();
      expect(zhRepos.default[key], `zh-Hans.task-repositories.${key}`).toBeTruthy();
      expect(jaRepos.default[key], `ja.task-repositories.${key}`).toBeTruthy();
    }
  });
});
