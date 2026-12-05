import type { TodoJourneyGraph } from "./traceflow-types";

/** Test-only rich data. Production receives the real T1 journey graph through TodoTraceFlowSection props. */
export function richTraceFlowGraph(todoId: string, truncated = false): Required<TodoJourneyGraph> {
  const id = (part: string) => `${todoId}:${part}`;
  return {
    nodes: [
      { id: id("origin"), kind: "todo", label: "Launch planning request", status: "done" },
      { id: id("blocker"), kind: "todo", label: "Confirm the launch owner", status: "blocked" },
      { id: id("after"), kind: "todo", label: "Review the release checklist", status: "completed" },
      { id: todoId, kind: "todo", label: "Prepare the launch announcement", status: "in_progress" },
      { id: id("child"), kind: "todo", label: "Draft the announcement copy", status: "open" },
      { id: id("split"), kind: "todo", label: "Translate the announcement", status: "needs_you" },
      { id: id("merged"), kind: "todo", label: "Archive the earlier draft", status: "merged" },
      { id: id("pr"), kind: "pr", label: "Update the launch assets", status: "open", deep_link: "https://example.com/pull/42" },
      { id: id("session"), kind: "session", label: "Launch planning session", status: "running", deep_link: "/s/demo/launch-planning" },
    ],
    edges: [
      { from: id("origin"), to: todoId, relation: "origin" },
      { from: id("blocker"), to: todoId, relation: "blocker" },
      { from: id("after"), to: todoId, relation: "after" },
      { from: todoId, to: id("child"), relation: "part_of" },
      { from: id("split"), to: todoId, relation: "split_from" },
      { from: todoId, to: id("merged"), relation: "merged_into" },
      { from: todoId, to: id("pr"), relation: "pr" },
      { from: todoId, to: id("session"), relation: "session" },
    ],
    truncated,
  };
}

export function singleTraceFlowGraph(todoId: string): Required<TodoJourneyGraph> {
  return {
    nodes: [{ id: todoId, kind: "todo", label: "A standalone to-do", status: "open" }],
    edges: [],
    truncated: false,
  };
}

export function emptyTraceFlowGraph(): Required<TodoJourneyGraph> {
  return { nodes: [], edges: [], truncated: false };
}

export function truncatedTraceFlowGraph(todoId: string): Required<TodoJourneyGraph> {
  return richTraceFlowGraph(todoId, true);
}
