// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import enLocale from "../../i18n/locales/en/assistant-tasks.json";
import jaLocale from "../../i18n/locales/ja/assistant-tasks.json";
import zhHansLocale from "../../i18n/locales/zh-Hans/assistant-tasks.json";
import { assistantEntries, type AssistantEntries } from "../../lib/assistant-entries";
import { RUNNING_TRAY_MODE_KEY } from "../../lib/assistant-overview";
import * as handoff from "../../lib/handoff";
import { putTodo, refreshTodos, reset, upsertSession } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Session } from "../../lib/types";
import { AssistantTrayContents } from "./AssistantTrayContents";
import { RunningModeToggle } from "./RunningOverview";
import { taskMeterLabel } from "./TaskRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeTodo(overrides: Partial<Todo> & { id: string; title: string }): Todo {
  return {
    created_at: "2026-11-29T01:00:00Z",
    updated_at: "2026-11-29T01:00:00Z",
    ...overrides,
  };
}

function makeSession(overrides: Partial<Session> & { machine_id: string; session_id: string }): Session {
  return {
    title: "Worker",
    cwd: "/workspace",
    agent: "codex",
    state: "working",
    status: overrides.state ?? "working",
    updated_at: "2026-11-29T01:00:00Z",
    ...overrides,
  };
}

describe("AssistantTrayContents Overview / Details toggle", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    localStorage.clear();
    reset();
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  async function renderRunningTray(entries: AssistantEntries) {
    await act(async () => {
      root.render(
        <AssistantTrayContents
          tray="running"
          id="tray-running"
          label="In progress"
          expanded={false}
          toggleExpanded={() => {}}
          openBoard={() => {}}
          close={() => {}}
          conversation="main"
          entries={entries}
          waiting={[]}
          directWaiting={true}
          needsCount={0}
          ownAsks={[]}
          openRows={new Set()}
          toggleRow={() => {}}
          openOwn={() => {}}
          showShelved={false}
          toggleShelved={() => {}}
        />,
      );
    });
  }

  it("folds personal to-dos and renders a parent row with its live child and subtask meter in Details", async () => {
    const at = new Date().toISOString();
    const parent = makeTodo({ id: "parent", title: "Plan a trip", created_at: at, updated_at: at });
    const completed = makeTodo({ id: "completed", title: "Pick dates", part_of: parent.id, done_at: at, created_at: at, updated_at: at });
    const child = makeTodo({ id: "child", title: "Compare routes", part_of: parent.id, created_at: at, updated_at: at,
      agents: [{ machine_id: "m1", session_id: "worker", linked_at: at }] });
    const personal = makeTodo({ id: "personal", title: "Buy groceries", created_at: at, updated_at: at });
    const raised = makeSession({ machine_id: "m1", session_id: "worker", updated_at: at, plan: { done: 1, total: 6, current: "Check rail schedules" } });
    const todos = [parent, completed, child, personal];
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({ todos })));
    await refreshTodos();
    upsertSession(raised);
    await renderRunningTray(assistantEntries({ conversation: "main", main: "main", todos, sessions: [raised], interactions: [], plans: {}, feed: [] }));

    const row = (id: string) => host.querySelector(`[data-task-slot='task:${id}']`);
    const meter = (id: string) => row(id)?.querySelector("[role=progressbar]");
    const parentLabel = t("assistant-tasks.progress_subtasks", { value: 1, total: 2 });
    expect(meter("parent")?.getAttribute("aria-valuetext")).toBe(parentLabel);
    expect(meter("parent")?.getAttribute("aria-valuenow")).toBe("1");
    expect(meter("parent")?.getAttribute("aria-valuemax")).toBe("2");
    expect(row("parent")?.textContent).toContain(parentLabel);
    expect(row("parent")?.textContent).toContain(t("assistant-tasks.overview_active_step", { title: child.title }));
    expect(meter("child")?.getAttribute("aria-valuetext")).toBe(t("assistant-tasks.progress_steps", { value: 1, total: 6 }));

    const footer = () => host.querySelector<HTMLButtonElement>("[data-running-not-started] button")!;
    expect(row("personal")).toBeNull();
    expect(footer().getAttribute("aria-expanded")).toBe("false");
    expect(footer().textContent).toBe(t("assistant-tasks.tray_not_started", { count: 1 }));
    act(() => footer().click());
    expect(row("personal")?.textContent).toContain(personal.title);

    await act(async () => putTodo({ ...parent, supervision: { supervisor: "main", progress: { kind: "progress", step: 2, steps: 4, text: "Reviewing options" } } }));
    expect(meter("parent")?.getAttribute("aria-valuetext")).toBe(t("assistant-tasks.progress_steps", { value: 2, total: 4 }));
    expect(row("parent")?.textContent).not.toContain(child.title);

    act(() => host.querySelector<HTMLButtonElement>("[data-running-view=overview]")!.click());
    expect(host.querySelector("[data-overview-summary]")?.textContent).toBe(t("assistant-tasks.overview_summary_active", { count: 1 }));
    expect(footer().getAttribute("aria-expanded")).toBe("false");
    expect(row("personal")).toBeNull();
  });

  it.each([
    { lang: "en", steps: "Step 1/6", children: "Subtasks 6/8", hints: ["See tasks grouped by status.", "See each task and its live progress."] },
    { lang: "zh-Hans", steps: "步骤 1/6", children: "子任务 6/8", hints: ["按状态分组查看待办。", "逐条查看待办和实时进度。"] },
    { lang: "ja", steps: "ステップ 1/6", children: "サブタスク 6/8", hints: ["タスクを状態ごとに表示します。", "タスクごとの進捗をリアルタイムで表示します。"] },
  ] as const)("uses distinct progress labels and accessible view hints in $lang", async ({ lang, steps, children, hints }) => {
    await initI18n(lang);
    try {
      expect(taskMeterLabel("steps", 1, 6)).toBe(steps);
      expect(taskMeterLabel("children", 6, 8)).toBe(children);
      act(() => root.render(<RunningModeToggle mode="details" onChange={() => {}} />));
      const options = [...host.querySelectorAll("[role=radio]")];
      expect(options.map((option) => option.getAttribute("aria-description"))).toEqual(hints);
      expect(options.map((option) => option.getAttribute("title"))).toEqual(hints);
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it("defaults to Details, switches to Overview with localStorage persistence, expands steps, and opens Agent/Task directly", async () => {
    const openAgentSpy = vi.spyOn(handoff, "openAgent").mockImplementation(() => {});
    const openTaskSpy = vi.spyOn(handoff, "openTask").mockImplementation(() => {});

    const rootGoal = makeTodo({ id: "goal-1", title: "Ship Overview Tray", kind: "concern" });
    const stepDone = makeTodo({
      id: "step-1",
      title: "Create pure model",
      part_of: "goal-1",
      done_at: "2026-11-29T01:05:00Z",
      agents: [{ machine_id: "m1", session_id: "s-done", linked_at: "2026-11-29T01:00:00Z", released_at: "2026-11-29T01:04:00Z" }],
    });
    const stepWorking = makeTodo({
      id: "step-2",
      title: "Render overview UI",
      part_of: "goal-1",
      agents: [{ machine_id: "m1", session_id: "s-work", linked_at: "2026-11-29T01:06:00Z" }],
      supervision: { supervisor: "main", progress: { kind: "progress", text: "Adding toggle switch", at: "2026-11-29T01:10:00Z" } },
    });
    const externalTask = makeTodo({
      id: "ext-1",
      title: "Upstream PR #42",
      pr_status: { url: "https://example.com/pr/42", state: "open", draft: false, review: "required", checks: "success", conflicts: false, checked_at: "2026-11-29T01:00:00Z" },
    });
    const liveSession = makeSession({ machine_id: "m1", session_id: "s-work", title: "UI Worker", state: "working" });
    const freeSession = makeSession({ machine_id: "m2", session_id: "s-free", title: "Standalone Runner", state: "working", activity: "  Running integration checks  " });

    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ todos: [rootGoal, stepDone, stepWorking, externalTask] }), { status: 200, headers: { "Content-Type": "application/json" } })));
    await refreshTodos();
    upsertSession(liveSession);
    upsertSession(freeSession);

    const entries: AssistantEntries = {
      needsYou: [],
      verify: [],
      runningCount: 3,
      running: [
        {
          kind: "task",
          key: "task:step-2",
          card: { id: "task:step-2", todo_id: "step-2", state: "working", at: stepWorking.updated_at, updated_at: stepWorking.updated_at },
          todo: stepWorking,
          status: "working",
          countsOpen: true,
        },
        {
          kind: "task",
          key: "task:ext-1",
          card: { id: "task:ext-1", todo_id: "ext-1", state: "waiting", at: externalTask.updated_at, updated_at: externalTask.updated_at },
          todo: externalTask,
          status: "waiting",
          countsOpen: true,
        },
        {
          kind: "agent",
          key: "agent:m2/s-free",
          session: freeSession,
        },
      ],
      shelved: [],
      parked: [],
      review: [],
      finished: [],
    };

    await renderRunningTray(entries);

    // Default mode is Details (backward compatible).
    expect(host.querySelector("[data-running-view=details]")?.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector("[data-running-overview]")).toBeNull();
    expect(host.querySelectorAll("[data-task-slot]")).toHaveLength(2);

    // Switch to Overview and verify persistence.
    const overviewBtn = host.querySelector<HTMLButtonElement>("[data-running-view=overview]")!;
    await act(async () => overviewBtn.click());
    expect(localStorage.getItem(RUNNING_TRAY_MODE_KEY)).toBe("overview");
    expect(host.querySelector("[data-running-overview]")).not.toBeNull();
    expect(host.querySelector("[data-overview-summary]")?.textContent).toContain("1");

    // Top-level group shows real progress 1/2 and summary.
    const groupRow = host.querySelector("[data-overview-group=goal-1]")!;
    expect(groupRow.querySelector("[data-overview-progress-text]")?.textContent).toBe(t("assistant-tasks.progress_subtasks", { value: 1, total: 2 }));
    expect(groupRow.querySelector("[data-overview-group-summary]")?.textContent).toBe("Adding toggle switch");

    // Expand group steps and verify direct Agent & Task navigation.
    act(() => host.querySelector<HTMLButtonElement>("[data-overview-group-toggle=goal-1]")!.click());
    expect(host.querySelector("[data-overview-steps=goal-1]")).not.toBeNull();
    expect(host.querySelectorAll("[data-overview-step]")).toHaveLength(2);

    // Click live step Agent button.
    act(() => host.querySelector<HTMLButtonElement>("[data-overview-open-agent='m1/s-work']")!.click());
    expect(openAgentSpy).toHaveBeenCalledWith("m1", "s-work");

    // Click historical step Agent button.
    act(() => host.querySelector<HTMLButtonElement>("[data-overview-open-agent='m1/s-done']")!.click());
    expect(openAgentSpy).toHaveBeenCalledWith("m1", "s-done");

    // Click step title to open task detail.
    act(() => host.querySelector<HTMLButtonElement>("[data-overview-step-task=step-2]")!.click());
    expect(openTaskSpy).toHaveBeenCalledWith("step-2");

    // Standalone unbound running agent falls back to session.activity when no structured backgroundWork exists and is directly clickable.
    const standaloneRow = host.querySelector<HTMLButtonElement>("[data-overview-standalone-agent='m2/s-free']")!;
    expect(standaloneRow.textContent).toContain("Running integration checks");
    act(() => standaloneRow.click());
    expect(openAgentSpy).toHaveBeenCalledWith("m2", "s-free");

    // External-waiting item starts collapsed and expands on toggle.
    expect(host.querySelector("[data-overview-external]")).toBeNull();
    const extToggle = host.querySelector<HTMLButtonElement>("[data-overview-external-toggle]")!;
    expect(extToggle.getAttribute("aria-expanded")).toBe("false");
    act(() => extToggle.click());
    expect(extToggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-overview-external] [data-overview-group=ext-1]")).not.toBeNull();

    // Unmount and remount: Overview preference is remembered.
    act(() => root.unmount());
    root = createRoot(host);
    await renderRunningTray(entries);
    expect(host.querySelector("[data-running-view=overview]")?.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector("[data-running-overview]")).not.toBeNull();
  });

  it("labels an Overview task row another conversation opened, beside its title (#18618)", async () => {
    localStorage.setItem(RUNNING_TRAY_MODE_KEY, "overview");
    const elsewhere = makeTodo({ id: "elsewhere-1", title: "Opened elsewhere", origin: "other-chat", agents: [{ machine_id: "m1", session_id: "s-e", linked_at: "2026-11-29T01:00:00Z" }] });
    const own = makeTodo({ id: "own-1", title: "Opened here", origin: "main", agents: [{ machine_id: "m1", session_id: "s-o", linked_at: "2026-11-29T01:00:00Z" }] });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ todos: [elsewhere, own] }), { status: 200, headers: { "Content-Type": "application/json" } })));
    await refreshTodos();
    upsertSession(makeSession({ machine_id: "m1", session_id: "s-e" }));
    upsertSession(makeSession({ machine_id: "m1", session_id: "s-o" }));
    const row = (todo: Todo) => ({ kind: "task" as const, key: `task:${todo.id}`, card: { id: `task:${todo.id}`, todo_id: todo.id, state: "working" as const, at: todo.updated_at, updated_at: todo.updated_at }, todo, status: "working" as const, countsOpen: true });
    await renderRunningTray({ needsYou: [], verify: [], running: [row(elsewhere), row(own)], runningCount: 2, shelved: [], parked: [], review: [], finished: [] });
    const group = host.querySelector("[data-overview-group=elsewhere-1]")!;
    const [inline, narrow] = [...group.querySelectorAll<HTMLElement>("[data-task-source]")];
    expect(inline.textContent).toBe(t("assistant-tasks.source_from", { name: t("assistant-tasks.needs_group_another") }));
    expect(inline.parentElement?.querySelector(".font-semibold")?.textContent).toBe("Opened elsewhere");
    expect(narrow.parentElement).not.toBe(inline.parentElement);
    expect(host.querySelector("[data-overview-group=own-1] [data-task-source]")).toBeNull();
  });

  it("keeps all new Overview/Details i18n keys aligned across en, ja, and zh-Hans", () => {
    const requiredKeys = [
      "tray_view_mode",
      "tray_view_overview",
      "tray_view_details",
      "overview_summary_both",
      "overview_summary_active_one",
      "overview_summary_active_other",
      "overview_summary_external_one",
      "overview_summary_external_other",
      "overview_external_group",
      "overview_active_step",
      "overview_waiting_after",
      "overview_waiting_after_more",
      "overview_open_agent",
      "overview_open_agent_label",
      "overview_open_task_label",
      "overview_standalone_agents",
      "overview_summary_queued_one",
      "overview_summary_queued_other",
      "overview_queued_group",
      "overview_plan_status_done",
      "overview_plan_status_in_progress",
      "overview_plan_status_pending",
      "overview_plan_status_skipped",
      "overview_plan_status_failed",
    ] as const;

    for (const key of requiredKeys) {
      expect(enLocale[key], `en missing ${key}`).toBeTruthy();
      expect(jaLocale[key], `ja missing ${key}`).toBeTruthy();
      expect(zhHansLocale[key], `zh-Hans missing ${key}`).toBeTruthy();
    }
  });

  it("renders native Queued rows with unmet after hints in both Details and Overview without conflicting with Working, External, or 48h Shelved", async () => {
    const nowIso = new Date().toISOString();
    const staleIso = new Date(Date.now() - 72 * 3600_000).toISOString();

    const activeTask = makeTodo({
      id: "run-1",
      title: "Build backend API",
      agents: [{ machine_id: "m1", session_id: "s-api", linked_at: nowIso }],
      created_at: nowIso,
      updated_at: nowIso,
    });
    const queuedAfterTask = makeTodo({
      id: "queued-1",
      title: "Wire frontend drawer",
      after: ["run-1"],
      created_at: nowIso,
      updated_at: nowIso,
    });
    const externalTask = makeTodo({
      id: "ext-1",
      title: "Upstream PR review",
      pr_status: { url: "https://example.com/pr/99", state: "open", draft: false, review: "required", checks: "success", conflicts: false, checked_at: nowIso },
      created_at: nowIso,
      updated_at: nowIso,
    });
    const shelvedTask = makeTodo({
      id: "shelved-1",
      title: "Old inactive task",
      created_at: staleIso,
      updated_at: staleIso,
    });
    const liveSession = makeSession({ machine_id: "m1", session_id: "s-api", title: "API Worker", state: "working", updated_at: nowIso });

    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ todos: [activeTask, queuedAfterTask, externalTask, shelvedTask] }), { status: 200, headers: { "Content-Type": "application/json" } })));
    await refreshTodos();
    upsertSession(liveSession);

    const entries: AssistantEntries = {
      needsYou: [],
      verify: [],
      runningCount: 3,
      running: [
        {
          kind: "task",
          key: "task:run-1",
          card: { id: "task:run-1", todo_id: "run-1", state: "working", at: nowIso, updated_at: nowIso },
          todo: activeTask,
          status: "working",
          countsOpen: true,
        },
        {
          kind: "task",
          key: "task:queued-1",
          card: { id: "task:queued-1", todo_id: "queued-1", state: "not_started", at: nowIso, updated_at: nowIso },
          todo: queuedAfterTask,
          status: "not_started",
          countsOpen: true,
        },
        {
          kind: "task",
          key: "task:ext-1",
          card: { id: "task:ext-1", todo_id: "ext-1", state: "waiting", at: nowIso, updated_at: nowIso },
          todo: externalTask,
          status: "waiting",
          countsOpen: true,
        },
      ],
      shelved: [
        {
          kind: "task",
          key: "task:shelved-1",
          card: { id: "task:shelved-1", todo_id: "shelved-1", state: "not_started", at: staleIso, updated_at: staleIso },
          todo: shelvedTask,
          status: "not_started",
          countsOpen: false,
        },
      ],
      parked: [],
      review: [],
      finished: [],
    };

    await renderRunningTray(entries);

    // Details view: queued section renders separately with Queued status and unmet after hint, while 48h shelved stays folded.
    const detailsQueued = host.querySelector("[data-details-queued]")!;
    expect(detailsQueued).not.toBeNull();
    expect(detailsQueued.querySelector("[data-details-queued-header]")?.textContent).toContain("1");
    expect(detailsQueued.querySelector("[data-task-slot='task:queued-1'] [data-task-status='queued']")?.textContent).toBeTruthy();
    expect(detailsQueued.textContent).toContain("Build backend API");
    expect(host.querySelector("[data-progress-shelved]")?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-task-slot='task:shelved-1']")).toBeNull();

    // Switch to Overview: active, queued, and external counts are all accurately separated and shelved remains folded.
    await act(async () => host.querySelector<HTMLButtonElement>("[data-running-view=overview]")!.click());
    const overviewQueued = host.querySelector("[data-overview-queued]")!;
    expect(overviewQueued).not.toBeNull();
    expect(overviewQueued.querySelector("[data-overview-group='queued-1']")?.getAttribute("data-overview-group-state")).toBe("queued");
    expect(overviewQueued.querySelector("[data-overview-queued-badge]")).not.toBeNull();
    expect(overviewQueued.querySelector("[data-overview-group-summary]")?.textContent).toContain("Build backend API");
    expect(host.querySelector("[data-overview-active] [data-overview-group='run-1']")).not.toBeNull();
    expect(host.querySelector("[data-overview-external]")).toBeNull();
    expect(host.querySelector("[data-overview-external-toggle]")?.textContent).toContain("1");
    expect(host.querySelector("[data-progress-shelved]")?.getAttribute("aria-expanded")).toBe("false");
  });

  it("renders Queued once without duplicating it in the summary on a single-step note-less queued card", async () => {
    const nowIso = new Date().toISOString();
    const queuedTask: Todo = {
      id: "queued-plain",
      title: "Run queued check",
      origin: "main",
      view: { phase: "waiting", section: "waiting", reason: "queued", rank: 0 },
      created_at: nowIso,
      updated_at: nowIso,
    };
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ todos: [queuedTask] }), { status: 200, headers: { "Content-Type": "application/json" } })));
    await refreshTodos();
    const entries: AssistantEntries = {
      needsYou: [],
      verify: [],
      runningCount: 1,
      running: [
        {
          kind: "task",
          key: "task:queued-plain",
          card: { id: "task:queued-plain", todo_id: "queued-plain", state: "not_started", at: nowIso, updated_at: nowIso },
          todo: queuedTask,
          status: "not_started",
          countsOpen: true,
        },
      ],
      shelved: [],
      parked: [],
      review: [],
      finished: [],
    };

    await renderRunningTray(entries);
    await act(async () => host.querySelector<HTMLButtonElement>("[data-running-view=overview]")!.click());

    const group = host.querySelector("[data-overview-group='queued-plain']")!;
    expect(group).not.toBeNull();
    const queuedLabel = t("lib-state-labels.queued");
    expect(group.querySelector("[data-overview-queued-badge]")?.textContent).toBe(queuedLabel);
    expect(group.querySelector("[data-overview-group-summary]")).toBeNull();
    expect((group.textContent ?? "").split(queuedLabel).length - 1).toBe(1);
  });

  it("expands bound active Agent plan.items for single tasks, prioritizes part_of children, and omits empty chevron on legacy nodes", async () => {
    localStorage.setItem(RUNNING_TRAY_MODE_KEY, "overview");
    const openAgentSpy = vi.spyOn(handoff, "openAgent").mockImplementation(() => {});
    const openTaskSpy = vi.spyOn(handoff, "openTask").mockImplementation(() => {});

    const parentGoal = makeTodo({
      id: "parent-with-kids",
      title: "Multi-step release",
      kind: "concern",
      agents: [{ machine_id: "m1", session_id: "s-parent", linked_at: "2026-11-29T01:00:00Z" }],
    });
    const childTodo = makeTodo({
      id: "kid-1",
      title: "Build release binary",
      part_of: "parent-with-kids",
      agents: [{ machine_id: "m1", session_id: "s-kid", linked_at: "2026-11-29T01:01:00Z" }],
    });
    const soloWithItems = makeTodo({
      id: "solo-plan-items",
      title: "Extend PlanInfo contract",
      agents: [{ machine_id: "m1", session_id: "s-solo-items", linked_at: "2026-11-29T01:00:00Z" }],
    });
    const soloLegacyNode = makeTodo({
      id: "solo-legacy-node",
      title: "Old node task",
      agents: [{ machine_id: "m1", session_id: "s-solo-legacy", linked_at: "2026-11-29T01:00:00Z" }],
    });

    const parentSession = makeSession({
      machine_id: "m1",
      session_id: "s-parent",
      state: "working",
      plan: {
        done: 1,
        total: 2,
        current: "Parent internal step",
        items: [{ text: "Parent internal step", status: "in_progress" }],
      },
    });
    const kidSession = makeSession({ machine_id: "m1", session_id: "s-kid", state: "working" });
    const soloItemsSession = makeSession({
      machine_id: "m1",
      session_id: "s-solo-items",
      state: "working",
      plan: {
        done: 1,
        total: 5,
        current: "Update RunningOverview",
        at: "2026-11-29T01:05:00Z",
        items: [
          { text: "Update proto.PlanInfo", status: "done" },
          { text: "Update RunningOverview", status: "in_progress" },
          { text: "Optional migration", status: "skipped" },
          { text: "Legacy smoke probe", status: "failed" },
          { text: "Open upstream PR", status: "pending" },
        ],
      },
    });
    const soloLegacySession = makeSession({
      machine_id: "m1",
      session_id: "s-solo-legacy",
      state: "working",
      plan: { done: 2, total: 5, current: "Running legacy worker", at: "2026-11-29T01:05:00Z" },
    });

    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(JSON.stringify({ todos: [parentGoal, childTodo, soloWithItems, soloLegacyNode] }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
      ),
    );
    await refreshTodos();
    upsertSession(parentSession);
    upsertSession(kidSession);
    upsertSession(soloItemsSession);
    upsertSession(soloLegacySession);

    const taskRow = (todo: Todo) => ({
      kind: "task" as const,
      key: `task:${todo.id}`,
      card: { id: `task:${todo.id}`, todo_id: todo.id, state: "working" as const, at: todo.updated_at, updated_at: todo.updated_at },
      todo,
      status: "working" as const,
      countsOpen: true,
    });

    await renderRunningTray({
      needsYou: [],
      verify: [],
      running: [taskRow(childTodo), taskRow(soloWithItems), taskRow(soloLegacyNode)],
      runningCount: 3,
      shelved: [],
      parked: [],
      review: [],
      finished: [],
    });

    // 1. Task with part_of children keeps prioritizing child todos over root plan.items.
    const parentToggle = host.querySelector<HTMLButtonElement>("[data-overview-group-toggle='parent-with-kids']")!;
    expect(parentToggle.getAttribute("aria-expanded")).toBe("false");
    act(() => parentToggle.click());
    const parentSteps = host.querySelector("[data-overview-steps='parent-with-kids']")!;
    expect(parentSteps.getAttribute("data-overview-steps-source")).toBe("children");
    expect(parentSteps.querySelectorAll("[data-overview-step]")).toHaveLength(1);
    expect(parentSteps.querySelectorAll("[data-overview-plan-step]")).toHaveLength(0);

    // 2. Single task without part_of children expands live plan.items checklist with all 5 statuses and collapses cleanly.
    const soloGroup = host.querySelector("[data-overview-group='solo-plan-items']")!;
    expect(soloGroup.querySelector("[data-overview-progress-text]")?.textContent).toBe(t("assistant-tasks.progress_steps", { value: 1, total: 5 }));
    expect(soloGroup.querySelector("[data-overview-group-summary]")?.textContent).toBe("Update RunningOverview");
    const soloToggle = soloGroup.querySelector<HTMLButtonElement>("[data-overview-group-toggle='solo-plan-items']")!;
    expect(soloToggle.getAttribute("aria-expanded")).toBe("false");
    expect(soloGroup.querySelector("[data-overview-steps='solo-plan-items']")).toBeNull();

    act(() => soloToggle.click());
    expect(soloToggle.getAttribute("aria-expanded")).toBe("true");
    const planStepsBox = soloGroup.querySelector("[data-overview-steps='solo-plan-items']")!;
    expect(planStepsBox.getAttribute("data-overview-steps-source")).toBe("plan");
    const rendered = [...planStepsBox.querySelectorAll<HTMLElement>("[data-overview-plan-step]")];
    expect(rendered.map((el) => el.getAttribute("data-overview-plan-step-status"))).toEqual([
      "done",
      "in_progress",
      "skipped",
      "failed",
      "pending",
    ]);
    expect(rendered[0].textContent).toContain("Update proto.PlanInfo");
    expect(rendered[1].textContent).toContain("Update RunningOverview");
    expect(rendered[2].querySelector("[data-overview-plan-step-badge='skipped']")?.textContent).toBe(t("assistant-tasks.overview_plan_status_skipped"));
    expect(rendered[3].querySelector("[data-overview-plan-step-badge='failed']")?.textContent).toBe(t("assistant-tasks.overview_plan_status_failed"));
    expect(rendered[4].textContent).toContain("Open upstream PR");

    act(() => planStepsBox.querySelector<HTMLButtonElement>("[data-overview-open-task='solo-plan-items']")!.click());
    expect(openTaskSpy).toHaveBeenCalledWith("solo-plan-items");
    act(() => planStepsBox.querySelector<HTMLButtonElement>("[data-overview-open-agent='m1/s-solo-items']")!.click());
    expect(openAgentSpy).toHaveBeenCalledWith("m1", "s-solo-items");

    // Collapse single-task checklist.
    act(() => soloToggle.click());
    expect(soloToggle.getAttribute("aria-expanded")).toBe("false");
    expect(soloGroup.querySelector("[data-overview-steps='solo-plan-items']")).toBeNull();

    // 3. Older node without plan.items keeps progress/summary without rendering an empty expand toggle.
    const legacyGroup = host.querySelector("[data-overview-group='solo-legacy-node']")!;
    expect(legacyGroup.querySelector("[data-overview-progress-text]")?.textContent).toBe(t("assistant-tasks.progress_steps", { value: 2, total: 5 }));
    expect(legacyGroup.querySelector("[data-overview-group-summary]")?.textContent).toBe("Running legacy worker");
    expect(legacyGroup.querySelector("[data-overview-group-toggle]")).toBeNull();
    expect(legacyGroup.querySelector("[aria-expanded]")).toBeNull();
    act(() => legacyGroup.querySelector<HTMLButtonElement>("[data-overview-open-task='solo-legacy-node']")!.click());
    expect(openTaskSpy).toHaveBeenCalledWith("solo-legacy-node");
    act(() => legacyGroup.querySelector<HTMLButtonElement>("[data-overview-open-agent='m1/s-solo-legacy']")!.click());
    expect(openAgentSpy).toHaveBeenCalledWith("m1", "s-solo-legacy");
  });
});
