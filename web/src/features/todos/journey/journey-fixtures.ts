import type { TodoJourney, TodoJourneyEvent } from "./journey-client";

export function journeyEventFixture(code: string, params: TodoJourneyEvent["params"] = {}): TodoJourneyEvent {
  return { id: code, at: "2026-12-05T08:00:00Z", category: "lifecycle", code, params };
}

export function journeyFixture(overrides: Partial<TodoJourney> = {}): TodoJourney {
  return {
    todo_id: "todo-1", title: "Ship journey", events: [journeyEventFixture("created")], count: 1,
    lifecycle: { review_count: 0 },
    progress: { stage: "develop", stage_kind: "code", stage_done: false, runs: { total: 0, active: 0, succeeded: 0, failed: 0 }, reviews: 0, decisions: 0 },
    next_action: { action: "start_or_plan", reason: "open_without_active_run", target: "plan", age_seconds: 0 },
    graph: { nodes: [], edges: [], truncated: false }, history_limits: ["field_edits_unavailable"],
    ...overrides,
  };
}
