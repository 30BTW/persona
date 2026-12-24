import type {
  TaskStoryDiagramState,
  TaskStoryDiagramStep,
  TaskStoryDiagramStory,
} from "./task-story-diagram";

export function storyStep(
  id: string,
  label: string,
  state: TaskStoryDiagramState = "done",
  reported = false,
): TaskStoryDiagramStep {
  return { id, label, state, evidence_ids: [`evidence:${id}`], ...(reported ? { reported: true } : {}) };
}

export function qualifyingStory(): TaskStoryDiagramStory {
  return {
    task_id: "task-1",
    as_of: "2026-12-24T10:15:00Z",
    source_revision: "revision-1",
    kind: "task",
    request: storyStep("request-1", "Ship the production fix"),
    key_decision: storyStep("decision-1", "Reuse the existing renderer"),
    completed_work: [storyStep("change-1", "PR #42 merged")],
    current: [
      storyStep("worker-a", "Check the release candidate", "current"),
      storyStep("worker-b", "Replay the failure fixture", "current"),
    ],
    pending_decision: storyStep("decision-2", "Approve the rollout", "needs_you"),
    outcome: storyStep("criterion-1", "Production deployment", "not_started"),
    relations: [
      { from: "request-1", to: "decision-1", kind: "recorded" },
      { from: "decision-1", to: "change-1", kind: "recorded" },
      { from: "change-1", to: "worker-a", kind: "recorded" },
      { from: "worker-a", to: "decision-2", kind: "planned" },
      { from: "decision-2", to: "criterion-1", kind: "inferred" },
    ],
  };
}

export function linearStory(): TaskStoryDiagramStory {
  return {
    task_id: "task-linear",
    as_of: "2026-12-24T10:15:00Z",
    source_revision: "revision-linear",
    kind: "task",
    request: storyStep("request-linear", "Fix one typo"),
    completed_work: [storyStep("change-linear", "Typo fixed")],
    current: [storyStep("worker-linear", "Prepare the reply", "current")],
    outcome: storyStep("criterion-linear", "Reply sent", "not_started"),
    relations: [
      { from: "request-linear", to: "change-linear", kind: "recorded" },
      { from: "change-linear", to: "worker-linear", kind: "recorded" },
      { from: "worker-linear", to: "criterion-linear", kind: "recorded" },
    ],
  };
}

export function reportedMergeStory(): TaskStoryDiagramStory {
  const story = qualifyingStory();
  return {
    ...story,
    completed_work: [
      storyStep("change-0", "Prior reported merge", "done", true),
      storyStep("change-1", "PR #42 merged"),
    ],
    current: [storyStep("worker-a", "Agent reports checks passed", "current", true)],
    outcome: storyStep("criterion-1", "Production deployment", "not_started"),
  };
}
