import { readFileSync } from "node:fs";
import { afterEach, beforeEach, describe, expect, expectTypeOf, it, vi } from "vitest";
import { getState, refreshTodos, reset } from "../../lib/store";
import {
  TODO_DECISION_SUGGESTION_KINDS,
  TODO_SHARED_BLOCKER_KINDS,
  parseTodoActiveBlockerKind,
  parseTodoBoardSectionKey,
  parseTodoRepoGateState,
  type TodoBoardRead,
  type TodoDecisionGroupsResponse,
  type TodoDecisionSuggestionKind,
  type TodoPageMetadata,
  type TodoReadMetadata,
  type TodoSharedBlockerKind,
  type TodoWriteDelta,
} from "../../lib/todo-board-wire";
import { parseTodoWaitTargetKind } from "../../lib/todo-wait-wire";
import { ruleSuggestion, type RuleKind } from "../../lib/rule-suggestion";
import { parseSharedBlockers, type SharedBlockerKind } from "../../lib/todo-shared-blockers";
import { updateTodo, type Todo } from "../../lib/todos";
import { fetchTodoDecisionGroups } from "./dialogs/decision-queue-api";
import { boardSectionMap, consumeBoardStatusGroups, type BoardStatusConsumption } from "./board-consumer";
import { primaryWaitMatchesPR } from "../tasks/primary-wait";
import { loadOlderClosed } from "../tasks/closed-history";
import { repoGateTone } from "../tasks/repo-gate";

type List = TodoBoardRead & TodoReadMetadata & { todos: Todo[] };
type Fixture = {
  name: string;
  input: { list?: List; managers?: Record<string, List> };
  expected: {
    list?: List;
    page?: TodoPageMetadata & { todos: Todo[] };
    decision_groups?: TodoDecisionGroupsResponse;
    write?: TodoWriteDelta;
    section?: string;
    repo_gate_tone?: string;
  };
};
const { cases } = JSON.parse(readFileSync(new URL("../../../../spec/fixtures/todo-board/cases.json", import.meta.url), "utf8")) as { cases: Fixture[] };
const fixture = (name: string) => cases.find((c) => c.name === name)!;

function serveList(list: List) {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(list))));
  return refreshTodos();
}

function drawStatus(): BoardStatusConsumption {
  const { todos, todoBoard, olderClosedTodos } = getState();
  expect(todoBoard).not.toBeNull();
  return consumeBoardStatusGroups(todos, todoBoard!, undefined, olderClosedTodos);
}

describe("shared to-do v2 wire fixtures", () => {
  beforeEach(() => {
    reset();
    vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    reset();
  });

  it("draws folded descendants and the server's direct child summary", async () => {
    await serveList(fixture("folded_goal").expected.list!);
    const { goalFold, sectionCounts } = drawStatus();
    expect(sectionCounts.working).toBe(1);
    expect(goalFold.goals.get("todo_release")).toMatchObject({ total: 2, done: 1 });
    const { todos, todoBoard } = getState();
    const sections = boardSectionMap(todoBoard!, new Map(todos.map((row) => [row.id, row])));
    expect(sections.get("todo_build")).toBe("working");
    expect(sections.get("todo_build_report")).toBe("parked");
    expect(sections.get("todo_test")).toBe("done");
  });

  it("uses the scoped closed cursor and keeps the complete board through pagination", async () => {
    const { list, page } = fixture("closed_history").expected;
    const fetch = vi.fn(async (url: string) => {
      const query = new URL(url, "http://hub").searchParams;
      if (query.has("cursor")) {
        expect(query.get("cursor")).toBe(list!.closed_cursors!.assistant.next_cursor);
        return new Response(JSON.stringify(page));
      }
      return new Response(JSON.stringify(list));
    });
    vi.stubGlobal("fetch", fetch);
    await refreshTodos();
    const board = getState().todoBoard;
    await loadOlderClosed("assistant");
    expect(fetch).toHaveBeenCalledTimes(2);
    expect(getState().closedCursors.assistant).toEqual({ has_more: true, next_cursor: page!.next_cursor });
    expect(getState().olderClosedTodos.map(({ id }) => id)).toEqual(["todo_closed_1"]);
    expect(getState().todoBoard).toBe(board);
    expect(drawStatus().sectionCounts.done).toBe(3);
  });

  it("keeps the per-manager board, project and decision membership, and distinct PR identities", async () => {
    const { input, expected } = fixture("merged_managers");
    const scoped = Object.fromEntries(Object.entries(input.managers!).map(([id, reply]) => [id, reply.board!]));
    const receipt = expected.write!;
    const list = { ...expected.list!, boards_by_manager: scoped };
    const manager = "assistant";
    let snapshot = list;
    const fetch = vi.fn(async (url: string, init?: RequestInit) => new Response(JSON.stringify(
      url.includes("/decisions/groups") ? expected.decision_groups
        : init?.method === "PATCH" ? { todo: list.todos.find(({ id }) => id === receipt.summary?.todo_id), ...receipt } : snapshot,
    )));
    vi.stubGlobal("fetch", fetch);
    await refreshTodos();
    const { todos, todoBoard, boardsByManager } = getState();
    expect(boardsByManager?.["m-0c0c0c"]).toEqual(scoped["m-0c0c0c"]);
    expect(todoBoard?.project_groups?.find((group) => group.project === "release")).toMatchObject({
      todo_ids: ["todo_a_decision", "todo_b_decision"],
      counts: { total: 2, open: 2, needs_you: 2 },
    });
    expect(todoBoard?.pending_decisions?.map(({ ask_id }) => ask_id)).toEqual(["ask_a", "ask_b"]);
    const waits = todos.filter((row) => row.id === "todo_a_pr" || row.id === "todo_b_pr").map((row) => row.primary_wait!);
    expect(waits.map(({ target_kind, repo_key, pr_number }) => [target_kind, repo_key, pr_number])).toEqual([
      ["pull_request", "github.com/example/mobile", 123],
      ["pull_request", "github.com/example/service", 123],
    ]);
    expect(await fetchTodoDecisionGroups()).toEqual(expected.decision_groups);
    expect(primaryWaitMatchesPR(waits[0], waits[1].url)).toBe(false);
    const beforeWrite = (board: NonNullable<List["board"]>) => ({
      ...board, counts: { ...board.counts, todo: board.counts.todo + 1, waiting: board.counts.waiting - 1 },
    });
    snapshot = { ...list, board: beforeWrite(list.board!),
      boards_by_manager: { ...scoped, [manager]: beforeWrite(scoped[manager]) },
      count_revisions_by_manager: { ...list.count_revisions_by_manager, [manager]: receipt.base_count_revision! },
    };
    await refreshTodos();
    const updated = await updateTodo(receipt.summary!.todo_id, {}, manager);
    expect(updated.primary_wait).toEqual(waits[0]);
    expect(getState().boardsByManager?.[manager].counts).toEqual(scoped[manager].counts);
    expect(getState().todoBoard?.counts).toEqual(todoBoard!.counts);
  });

  it("keeps new enum values readable and uses the existing UI fallbacks", async () => {
    const { input, expected } = fixture("future_enums");
    await serveList(input.list!);
    const { todos, todoBoard } = getState();
    const [row] = todos;
    const [group] = todoBoard!.status_groups;
    expect(parseTodoBoardSectionKey(group.key)).toEqual({ unknown: "waiting_on_workflow" });
    expect(parseTodoRepoGateState(row.repo_gate!.state)).toEqual({ unknown: "awaiting_external_check" });
    expect(parseTodoWaitTargetKind(row.primary_wait!.target_kind)).toEqual({ unknown: "workflow_run" });
    expect(parseTodoActiveBlockerKind(row.active_blockers![0].kind)).toEqual({ unknown: "workflow_event" });
    expect(repoGateTone(row.repo_gate!.state)).toBe(expected.repo_gate_tone);
    expect(drawStatus().goalFold.triaged.sections.other.map(({ key }) => key)).toEqual([row.id]);
    expect(drawStatus().sectionOrder[0]).toBe(expected.section);
  });

  it("reuses generated kind types and keeps runtime guards aligned", () => {
    expectTypeOf<RuleKind>().toEqualTypeOf<TodoDecisionSuggestionKind>();
    expectTypeOf<SharedBlockerKind>().toEqualTypeOf<TodoSharedBlockerKind>();

    for (const kind of TODO_DECISION_SUGGESTION_KINDS) {
      expect(ruleSuggestion({ id: `rule_${kind}`, kind, text: "Rule" })?.kind).toBe(kind);
    }
    for (const kind of TODO_SHARED_BLOCKER_KINDS) {
      expect(parseSharedBlockers([{
        key: `shared:${kind}`,
        kind,
        label: "Shared target",
        todo_ids: ["todo_a", "todo_b"],
        count: 2,
      }])[0]?.kind).toBe(kind);
    }

    expect(ruleSuggestion({ id: "rule_future", kind: "future_rule", text: "Rule" })).toBeUndefined();
    expect(parseSharedBlockers([{
      key: "shared:future",
      kind: "future_blocker",
      label: "Future",
      todo_ids: ["todo_a", "todo_b"],
      count: 2,
    }])[0]?.kind).toBe("external_target");
  });
});
