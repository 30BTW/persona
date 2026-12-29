// @vitest-environment jsdom
// An In progress row, its subtask steps and its Agent's checklist stop turning once the work was interrupted or failed:
// each is drawn with a red ×, even while background work is still listed for it.
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { initI18n, t } from "../../i18n";
import type { RowSteps } from "../../lib/assistant-overview";
import { getFeedState, type TaskPlan } from "../../lib/feed";
import { conversationID } from "../../lib/ids-wire";
import { stateName } from "../../lib/state-labels";
import { getState } from "../../lib/store";
import { taskID, taskManagerID } from "../../lib/task-core-wire";
import { taskSummaryToTodo } from "../../lib/todo-domain-wire";
import type { Todo } from "../../lib/todos";
import type { Session } from "../../lib/types";
import { RowStepsBody } from "./RowSteps";
import { ProgressTaskRow } from "./TaskRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const now = "2026-12-22T08:00:00Z";
const leftover = { tasks: 1, subagents: 0, workflows: 0 };
let host: HTMLDivElement;
let root: Root;

function useStoreWith(todo: Todo, session?: Session) {
  Object.assign(getState(), {
    assistant: { manager: "assistant", main: "conv-main", collaboration_roles: false, conversations: [] },
    todos: [todo],
    sessions: session ? { m1: [session] } : {},
    interactions: [], answered: [], sessionSummaries: [],
  });
}

async function renderRow(todoId: string) {
  await act(async () => {
    root.render(
      <Suspense fallback={null}>
        <ProgressTaskRow
          card={{ id: "card_1", todo_id: todoId, at: now, updated_at: now, state: "working" }}
          conversation="conv-main"
          activity={leftover}
          countsOpen
        />
      </Suspense>,
    );
  });
  return host.querySelector<HTMLElement>("[data-task-slot='card_1']")!;
}

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("ProgressTaskRow", () => {
  it("draws an interrupted task with a red × and no turning arc, despite leftover background work", async () => {
    const todo = { id: "todo_int", title: "Check the build", created_at: now, updated_at: now,
      agents: [{ machine_id: "m1", session_id: "s1", linked_at: now }] } as Todo;
    useStoreWith(todo, { machine_id: "m1", session_id: "s1", title: "Check", cwd: "/code", agent: "codex", state: "idle", status: "idle",
      turn_error: "The model service stopped answering", updated_at: now } as Session);

    const row = await renderRow(todo.id);
    expect(host.querySelector("[data-task-status]")?.getAttribute("data-task-status")).toBe("interrupted");
    expect(row.querySelector("[data-shape='arc']")).toBeNull();
    expect(row.querySelector("[data-task-mark='interrupted'] svg.text-red, [data-task-mark='interrupted'] .text-red")).not.toBeNull();
  });

  it("draws a task that failed to start with a red × and no turning arc", async () => {
    const todo = { id: "todo_fail", title: "Check the docs", created_at: now, updated_at: now, start_error: "no computer available" } as Todo;
    useStoreWith(todo);

    const row = await renderRow(todo.id);
    expect(host.querySelector("[data-task-status]")?.getAttribute("data-task-status")).toBe("failed");
    expect(row.querySelector("[data-shape='arc']")).toBeNull();
    expect(row.querySelector("[data-task-mark='failed'] svg.text-red, [data-task-mark='failed'] .text-red")).not.toBeNull();
  });

  it("never falls back to spinning Starting for completed pending_review / user_check tasks without active Agents (#41663)", async () => {
    const dir = "conv-dir";
    const dirId = conversationID(dir);
    const startedPlan: TaskPlan = {
      id: "plan_done_checks",
      conversation: dir,
      state: "started",
      created_at: now,
      tasks: [
        { title: "Narrow summary check", prompt: "Verify", cwd: "/code", machine: "m1", todo_id: "todo_uc_narrow" },
        { title: "Enriched released check", prompt: "Verify", cwd: "/code", machine: "m1", todo_id: "todo_uc_detail" },
        { title: "Legacy user check", prompt: "Verify", cwd: "/code", machine: "m1", todo_id: "todo_uc_legacy" },
      ],
    };
    getFeedState().plans[startedPlan.id] = startedPlan;
    const cases: [string, Todo][] = [
      ["narrow Core pending_review summary", {
        ...taskSummaryToTodo({
          id: taskID("todo_uc_narrow"),
          title: "Narrow summary check",
          manager: taskManagerID(""),
          phase: "pending_review",
          ask_pending: true,
          effective_direction_id: dirId,
          supervisor: dirId,
          created_at: now,
          updated_at: now,
        }),
        plan_id: startedPlan.id,
      }],
      ["enriched Core user_check detail with released Agent", {
        ...taskSummaryToTodo({
          id: taskID("todo_uc_detail"),
          title: "Enriched released check",
          manager: taskManagerID(""),
          phase: "pending_review",
          ask_pending: true,
          effective_direction_id: dirId,
          supervisor: dirId,
          created_at: now,
          updated_at: now,
        }),
        plan_id: startedPlan.id,
        agents: [{ machine_id: "m1", session_id: "s_done", linked_at: now, released_at: now }],
        supervision: { supervisor: dir, state: "user_check", reviews: [{ at: now, verdict: "accepted", note: "Completed" }] },
        ask: { verdict: "Completed", asked_at: now, outcome: "done" },
      }],
      ["legacy user_check task without phase or active Agent", {
        id: "todo_uc_legacy",
        title: "Legacy user check",
        origin: dir,
        plan_id: startedPlan.id,
        created_at: now,
        updated_at: now,
        agents: [],
        supervision: { supervisor: dir, state: "user_check", reviews: [{ at: now, verdict: "accepted", note: "Completed" }] },
      }],
    ];

    try {
      for (const [label, todo] of cases) {
        useStoreWith(todo);
        await act(async () => {
          root.render(
            <Suspense fallback={null}>
              <ProgressTaskRow
                card={{ id: "card_1", todo_id: todo.id, plan_id: startedPlan.id, at: now, updated_at: now, state: "working" }}
                conversation={dir}
                countsOpen
              />
            </Suspense>,
          );
        });
        const row = host.querySelector<HTMLElement>("[data-task-slot='card_1']")!;
        const statusEl = row.querySelector<HTMLElement>("[data-task-status]")!;
        expect(statusEl.getAttribute("data-task-status"), label).not.toBe("starting");
        expect(statusEl.textContent, label).not.toBe(t("assistant-tasks.status_starting"));
        expect(row.querySelector("[data-shape='arc']"), label).toBeNull();
      }
    } finally {
      delete getFeedState().plans[startedPlan.id];
    }
  });
});

describe("RowStepsBody", () => {
  it("draws interrupted and failed subtasks with a red × and only the working one turning", async () => {
    const steps: RowSteps = {
      steps: [
        { todoId: "s-work", title: "Write summary", state: "working", waitingOnTitles: [] },
        { todoId: "s-int", title: "Collect numbers", state: "interrupted", waitingOnTitles: [] },
        { todoId: "s-fail", title: "Draw charts", state: "failed", waitingOnTitles: [] },
      ],
    };
    await act(async () => root.render(<RowStepsBody todoId="root" steps={steps} />));

    const step = (id: string) => host.querySelector<HTMLElement>(`[data-overview-step='${id}']`)!;
    expect(step("s-work").querySelector("[data-shape='arc']")).not.toBeNull();
    for (const id of ["s-int", "s-fail"]) {
      expect(step(id).querySelector("[data-shape='arc']")).toBeNull();
      expect(step(id).querySelector("svg.text-red")).not.toBeNull();
    }
    expect(step("s-int").textContent).toContain(stateName("interrupted"));
    expect(step("s-fail").textContent).toContain(stateName("failed"));
  });

  it("stops the checklist's step under way once the row's Agent was interrupted", async () => {
    const steps: RowSteps = {
      steps: [],
      planItems: [{ text: "Inspect logs", status: "done" }, { text: "Run checks", status: "in_progress" }, { text: "Probe failure", status: "failed" }],
      stopped: "interrupted",
    };
    await act(async () => root.render(<RowStepsBody todoId="root" steps={steps} />));

    expect(host.querySelector("[data-shape='arc']")).toBeNull();
    const halted = host.querySelector<HTMLElement>("[data-overview-plan-step='1']")!;
    expect(halted.getAttribute("data-overview-plan-step-status")).toBe("interrupted");
    expect(halted.querySelector("svg.text-red")).not.toBeNull();
    expect(halted.querySelector("[data-overview-plan-step-badge='interrupted']")).not.toBeNull();
    expect(host.querySelector("[data-overview-plan-step='2'] svg.text-red")).not.toBeNull();
  });

  it("keeps the step under way turning while the row's Agent works", async () => {
    const steps: RowSteps = { steps: [], planItems: [{ text: "Run checks", status: "in_progress" }] };
    await act(async () => root.render(<RowStepsBody todoId="root" steps={steps} />));
    expect(host.querySelector("[data-overview-plan-step='0'] [data-shape='arc']")).not.toBeNull();
  });
});
