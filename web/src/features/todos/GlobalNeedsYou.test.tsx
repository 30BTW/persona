// @vitest-environment jsdom
import { act } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../lib/api";
import { conversationID, todoID } from "../../lib/ids-wire";
import { todoAskID, type TodoBoardProjection } from "../../lib/todo-board-wire";
import type { Todo, TodoAsk, TodoDecisionLaterReceipt } from "../../lib/todos";
import { DecisionQueuePanel, type DecisionQueueItem } from "./dialogs/DecisionQueuePanel";
import { api, flush, getState, host, HOUR, iso, render, root, t, testBoard, view } from "./testdata/render-todos-v2";

function makeTodo(id: string, title: string, extra: Partial<Todo> = {}): Todo {
  return {
    id,
    title,
    created_at: iso(4 * HOUR),
    updated_at: iso(HOUR),
    ...extra,
  };
}

function canWaitTodo(id: string, overrides: Partial<TodoAsk> = {}): Todo {
  const at = iso(HOUR);
  const ask: TodoAsk = {
    outcome: "decide", asked_at: at, verdict: "Where should the workshop notes go?", recommend: "Keep the draft",
    options: [{ label: "Keep the draft", leads_to: "Keep it in the workshop folder." }, { label: "Archive", leads_to: "Move it to the archive." }],
    why_owner: "priority", risk: "safe", ...overrides,
  };
  return makeTodo(id, `Workshop notes (${id})`, {
    ask, view: { ...view("needs_you", "can_wait", "needs_you"), can_wait: true,
      asks: [{ id: `todo:decision@${at}`, home: "todo", kind: "decision", round: ask.asked_at, can_wait: true,
        risk: ask.risk, recommend: ask.recommend, options: ask.options }],
    },
  });
}

const group = () => host.querySelector<HTMLElement>('[data-testid="todos-can-wait"]')!;
const confirm = () => group().querySelector<HTMLButtonElement>('[data-testid="can-wait-confirm"]')!;
const retry = () => group().querySelector<HTMLButtonElement>('[data-testid="can-wait-retry"]')!;
const openGroup = async () => {
  const header = group().querySelector<HTMLButtonElement>("button[aria-expanded]")!;
  expect(header.getAttribute("aria-expanded")).toBe("false");
  await act(async () => header.click());
};

describe("Can wait recommendations in the To-dos list", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("uses only safe recommendations and retries just the failure while keeping the Needs you count authoritative", async () => {
    const urgent = { ...canWaitTodo("urgent"), view: view("needs_you", "owner_decides", "needs_you") };
    const held = canWaitTodo("later");
    held.decision_later = { round_at: held.ask!.asked_at, later_until: iso(-HOUR), receipt: "example" as TodoDecisionLaterReceipt };
    const noRisk = canWaitTodo("no-risk", { risk: undefined });
    const noOption = canWaitTodo("no-match", { recommend: "Choose a date" });
    const misclassified = canWaitTodo("external", { why_owner: "visible_to_others" });
    const irreversible = canWaitTodo("irreversible", { why_owner: "irreversible", risk: "open" });
    const deliveryBlocked = canWaitTodo("blocked", { delivery: "blocked", chosen: "Archive" });
    let rows = [urgent, canWaitTodo("first"), canWaitTodo("second"), held, noRisk, noOption, misclassified, irreversible, deliveryBlocked];
    let failed = false;
    let release!: () => void;
    const sending = new Promise<void>((resolve) => { release = resolve; });
    const writes: { path: string; init: unknown }[] = [];
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({ todos: rows, board: testBoard(rows) })));
    api.mockImplementation(async (path, init) => {
      if (path === "/todos") return { todos: rows, board: testBoard(rows) };
      if (!path.endsWith("/accept")) return {};
      writes.push({ path, init });
      if (path === "/todos/first/accept") await sending;
      if (path === "/todos/second/accept" && !failed) {
        failed = true;
        throw new ApiError(503, "The draft could not be saved", { error: "The draft could not be saved" });
      }
      rows = rows.filter((row) => path !== `/todos/${row.id}/accept`);
      return { delivered: "pending" };
    });

    await render({ todos: rows, todoBoard: testBoard(rows), todosV2: true, selectedId: urgent.id });
    expect(host.querySelector('[data-testid="todos-header-attention"]')?.getAttribute("data-count")).toBe("9");
    await openGroup();
    expect(group().querySelectorAll("[data-todo]")).toHaveLength(7);
    expect(group().querySelector('[data-todo="later"]')).toBeNull();
    expect(group().textContent).toContain(t("todos.can_wait_review_each"));
    expect(confirm().textContent).toContain(t("todos.can_wait_confirm", { count: 2 }));
    await act(async () => { confirm().click(); confirm().click(); });
    expect(writes).toHaveLength(1);
    expect(group().querySelector('[role="status"]')?.textContent).toContain(t("todos.can_wait_progress", { done: 0, total: 2 }));
    await act(async () => {
      release();
      await vi.waitFor(() => expect(getState().todos.some((todo) => todo.id === "first")).toBe(false));
    });
    await flush();

    expect(writes.map(({ path }) => path)).toEqual(["/todos/first/accept", "/todos/second/accept"]);
    expect(writes[0].init).toMatchObject({ method: "POST", json: { asked_at: iso(HOUR), option: "Keep the draft" } });
    expect(group().querySelector('[data-todo="first"]')).toBeNull();
    expect(group().querySelector('[data-todo="second"]')).toBeTruthy();
    expect(group().textContent).toContain(t("todos.can_wait_saved", { count: 1, total: 2 }));
    expect(group().textContent).toContain(t("todos.can_wait_failed", { count: 1 }));
    await act(async () => {
      retry().click();
      await vi.waitFor(() => expect(getState().todos.some((todo) => todo.id === "second")).toBe(false));
    });
    await flush();
    expect(writes.map(({ path }) => path)).toEqual(["/todos/first/accept", "/todos/second/accept", "/todos/second/accept"]);
    expect(group().querySelector('[data-todo="second"]')).toBeNull();
    expect(retry()).toBeNull();
  });

  it("checks each round again before sending and leaves a replacement decision for the user", async () => {
    const urgent = { ...canWaitTodo("urgent"), view: view("needs_you", "owner_decides", "needs_you") };
    const second = canWaitTodo("second");
    const first = canWaitTodo("first");
    const rows = [urgent, first, second];
    const updated = [urgent, first, canWaitTodo("second", { asked_at: iso(0) })];
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({ todos: updated })));
    api.mockImplementation(async (path) => {
      if (path === "/todos") return { todos: updated };
      if (path === "/todos/first/accept") {
        getState().todos = updated;
        return { delivered: "sent" };
      }
      return {};
    });
    await render({ todos: rows, selectedId: urgent.id });
    await openGroup();
    await act(async () => confirm().click());
    await flush();
    expect(api.mock.calls.map(([path]) => path).filter((path) => path.endsWith("/accept"))).toEqual(["/todos/first/accept"]);
    expect(group().textContent).toContain(t("todos.can_wait_changed", { count: 1 }));
    expect(retry()).toBeNull();
  });

  it("adds no group when all decisions need attention now", async () => {
    const urgent = { ...canWaitTodo("urgent"), view: view("needs_you", "owner_decides", "needs_you") };
    await render({ todos: [urgent] });
    expect(group()).toBeNull();
  });
});

describe("Global Needs you across To-dos views", () => {
  it("surfaces cross-direction needs_user tasks in By-direction grouping with direction tags, direct jump, and interactive header pill", async () => {
    const dirA = "dir-release";
    const dirB = "dir-infra";
    const ask = { outcome: "decide" as const, asked_at: iso(HOUR), verdict: "Approve 50% traffic rollout" };

    const needsA: Todo = makeTodo("todo_a", "Approve 50% rollout", {
      direction_id: dirA,
      effective_direction_id: dirA,
      effective_direction_name: "Release Pipeline",
      origin: dirA,
      supervision: { supervisor: dirA, state: "needs_user", reviews: [{ at: iso(HOUR), verdict: "needs_user", reason: "Approve 50% traffic rollout" }] },
      ask,
      view: view("needs_you", "owner_decides", "needs_you", 0),
    });
    const needsB: Todo = makeTodo("todo_b", "Confirm schema change", {
      direction_id: dirB,
      effective_direction_id: dirB,
      effective_direction_name: "Core Infra",
      origin: dirB,
      supervision: { supervisor: dirB, state: "needs_user", reviews: [{ at: iso(2 * HOUR), verdict: "needs_user", reason: "Card-less review waiting for owner" }] },
      view: view("needs_you", "owner_decides", "needs_you", 1),
    });
    const workingB: Todo = makeTodo("todo_c", "Run integration checks", {
      direction_id: dirB,
      effective_direction_id: dirB,
      effective_direction_name: "Core Infra",
      origin: dirB,
      view: view("working", "agent_running", "working", 0),
    });

    const board: TodoBoardProjection = {
      status_groups: [
        { key: "needs_you", total_count: 2, visible_count: 2, entries: [{ todo_id: todoID("todo_a") }, { todo_id: todoID("todo_b") }] },
        { key: "in_progress", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("todo_c") }] },
      ],
      direction_groups: [
        { direction_id: conversationID(dirA), label: "Release Pipeline", todo_ids: [todoID("todo_a")], counts: { needs_you: 1, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 1 } },
        { direction_id: conversationID(dirB), label: "Core Infra", todo_ids: [todoID("todo_b"), todoID("todo_c")], counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 0, total: 2 } },
      ],
      sidebar_tree: [],
      counts: { needs_you: 2, open_total: 3, in_progress: 1, pending_review: 0, waiting: 0, can_wait: 0, todo: 0, someday: 0, done: 0, cancelled: 0 },
      pending_decisions: [],
    };

    await render({
      todos: [needsA, needsB, workingB],
      todoBoard: board,
      todosV2: true,
      grouping: "direction",
      leaders: [dirA, dirB],
      conversations: [
        { machine_id: "m1", session_id: dirA, title: "Release Pipeline" },
        { machine_id: "m1", session_id: dirB, title: "Core Infra" },
      ],
    });

    const globalSection = host.querySelector<HTMLElement>('[data-testid="todos-global-needs-you"]')!;
    expect(globalSection).not.toBeNull();
    const jumps = [...globalSection.querySelectorAll<HTMLButtonElement>("[data-needs-you-jump]")];
    expect(jumps.map((el) => el.dataset.needsYouJump)).toEqual(["todo_a", "todo_b"]);
    expect([...globalSection.querySelectorAll("[data-needs-you-direction]")].map((el) => el.textContent)).toEqual([
      "Release Pipeline",
      "Core Infra",
    ]);
    expect(globalSection.textContent).toContain("Card-less review waiting for owner");

    // Clicking a cross-direction item opens its detail directly.
    await act(async () => jumps[1]!.click());
    await flush();
    expect(location.search).toContain("id=todo_b");

    // Clicking the header attention pill switches to Status grouping at Needs you.
    const headerBtn = host.querySelector<HTMLButtonElement>('[data-testid="todos-header-attention"]')!;
    expect(headerBtn.tagName).toBe("BUTTON");
    expect(headerBtn.dataset.count).toBe("2");
    await act(async () => headerBtn.click());
    await flush();
    expect(host.querySelector('[data-testid="todo-section"][data-section="waiting"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="todos-global-needs-you"]')).toBeNull();
  });

  it("displays direction labels on cross-direction items in DecisionQueuePanel", async () => {
    const askedAt = iso(HOUR);
    const items: DecisionQueueItem[] = [
      {
        todo_id: todoID("todo_q1"),
        title: "Ship canary",
        directionLabel: "Release Pipeline",
        asked_at: askedAt,
        ask_id: todoAskID(`todo:decision@${askedAt}`),
        ask: {
          outcome: "decide",
          asked_at: askedAt,
          verdict: "Approve rollout",
          question: "Proceed?",
          options: [{ label: "Yes", leads_to: "" }, { label: "No", leads_to: "" }],
        },
      },
    ];
    act(() => root.render(
      <DecisionQueuePanel
        open
        items={items}
        onClose={() => {}}
        onFetchGroups={vi.fn(async () => ({ groups: [], total_pending: 0 }))}
      />,
    ));
    await flush();
    const badge = document.querySelector('[data-testid="decision-queue-direction"]');
    expect(badge?.textContent).toBe("Release Pipeline");
    expect(t("todos.global_needs_you_view_all")).toBeTruthy();
  });
});
