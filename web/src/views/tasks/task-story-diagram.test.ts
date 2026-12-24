import { describe, expect, it } from "vitest";
import {
  deriveTaskStoryDiagram,
  resolveTaskStoryDiagramSelection,
  TASK_STORY_DIAGRAM_MAX_NODES,
  type TaskStoryDiagramGraph,
  type TaskStoryDiagramStory,
  type TaskStoryDiagramText,
} from "./task-story-diagram";
import { linearStory, qualifyingStory, reportedMergeStory, storyStep } from "./task-story-diagram.test-fixtures";

function graph(story: TaskStoryDiagramStory): TaskStoryDiagramGraph {
  const result = deriveTaskStoryDiagram(story);
  if (result.kind !== "diagram") throw new Error(`expected diagram, got ${result.kind}:${result.reason}`);
  return result;
}

function text(story: TaskStoryDiagramStory, options?: { narrow?: boolean }): TaskStoryDiagramText {
  const result = deriveTaskStoryDiagram(story, options);
  if (result.kind !== "text") throw new Error("expected text fallback");
  return result;
}

describe("Task Story diagram adapter", () => {
  it("bounds the flow and groups all parallel workers and completed records", () => {
    const story = qualifyingStory();
    story.current = [
      storyStep("worker-a", "Lead worker", "current"),
      ...Array.from({ length: 63 }, (_, i) => storyStep(`worker-${i + 2}`, `Worker ${i + 2}`, "current")),
    ];
    story.completed_work = [
      storyStep("change-1", "First recorded change"),
      ...Array.from({ length: 11 }, (_, i) => storyStep(`change-${i + 2}`, `Change ${i + 2}`)),
    ];

    const result = graph(story);
    expect(result.nodes).toHaveLength(6);
    expect(result.nodes.length).toBeLessThanOrEqual(TASK_STORY_DIAGRAM_MAX_NODES);
    expect(result.nodes.map((node) => node.id)).toEqual([
      "request", "key-decision", "completed-work", "current", "blocker", "outcome",
    ]);
    expect(result.nodes.find((node) => node.id === "current")?.worker_count).toBe(64);
    expect(result.nodes.find((node) => node.id === "current")?.members).toHaveLength(64);
    expect(result.nodes.find((node) => node.id === "completed-work")?.completed_count).toBe(12);
    expect(result.nodes.filter((node) => node.current_focus)).toHaveLength(1);
  });

  it("keeps semantic identity and coordinates stable when labels, workers and optional slots change", () => {
    const before = graph(qualifyingStory());
    const updated = qualifyingStory();
    updated.source_revision = "revision-2";
    updated.as_of = "2026-12-24T10:16:00Z";
    delete updated.key_decision;
    updated.request = storyStep("request-1", "A revised request label with different width");
    updated.completed_work = [storyStep("change-1", "PR #42 merged"), storyStep("change-2", "Checks recorded")];
    updated.current = [
      storyStep("worker-b", "Replay complete", "done"),
      storyStep("worker-a", "Checking a much longer current step label", "current"),
      storyStep("worker-c", "Additional worker", "current"),
    ];
    updated.relations = [
      { from: "request-1", to: "change-2", kind: "recorded" },
      { from: "change-2", to: "worker-a", kind: "recorded" },
      { from: "worker-a", to: "decision-2", kind: "recorded" },
      { from: "decision-2", to: "criterion-1", kind: "inferred" },
    ];
    const after = graph(updated);

    const positions = (result: TaskStoryDiagramGraph) => Object.fromEntries(
      result.layout.nodes.map((node) => [node.id, [node.x, node.y, node.w, node.h]]),
    );
    const beforePositions = positions(before);
    const afterPositions = positions(after);
    for (const id of ["request", "completed-work", "current", "blocker", "outcome"]) {
      expect(afterPositions[id], id).toEqual(beforePositions[id]);
    }
    expect(after.nodes.map((node) => node.id)).not.toContain("key-decision");
    expect(after.nodes.find((node) => node.id === "current")?.id).toBe("current");
    expect(after.nodes.find((node) => node.id === "completed-work")?.label).toBe("Checks recorded");
  });

  it("uses text for simple, routine, narrow, mostly-inferred and unlinked stories", () => {
    expect(text(linearStory()).reason).toBe("simple");
    expect(text({ ...qualifyingStory(), kind: "routine_reminder" }).reason).toBe("routine");
    expect(text(qualifyingStory(), { narrow: true }).reason).toBe("narrow");

    const inferred = qualifyingStory();
    inferred.relations = inferred.relations?.map((relation, index) => ({
      ...relation,
      kind: index === 0 ? "recorded" : "inferred",
    }));
    expect(text(inferred).reason).toBe("mostly-inferred");

    const unlinked = qualifyingStory();
    unlinked.outcome = { ...storyStep("criterion-1", "Production deployment", "not_started"), evidence_ids: [] };
    expect(text(unlinked).reason).toBe("missing-evidence");
  });

  it("labels recorded edges distinctly from planned and inferred edges", () => {
    const result = graph(qualifyingStory());
    expect(result.edges.map((edge) => edge.kind)).toEqual(["recorded", "recorded", "recorded", "planned", "inferred"]);
    for (const edge of result.layout.edges) {
      expect(Number.isFinite(edge.x1) && Number.isFinite(edge.x2)).toBe(true);
      expect(result.edges.some((candidate) => candidate.from === edge.from && candidate.to === edge.to && candidate.kind === edge.kind)).toBe(true);
    }
  });

  it("never upgrades merged to deployed or an agent report to verified", () => {
    const result = graph(reportedMergeStory());
    expect(result.nodes.find((node) => node.id === "completed-work")?.label).toBe("PR #42 merged");
    expect(result.nodes.find((node) => node.id === "completed-work")?.reported).toBe(true);
    expect(result.nodes.find((node) => node.id === "outcome")?.state).toBe("not_started");
    expect(result.nodes.find((node) => node.id === "current")?.reported).toBe(true);
    expect(result.nodes.every((node) => ["done", "current", "needs_you", "not_started"].includes(node.state))).toBe(true);
    expect(JSON.stringify(result.nodes)).not.toMatch(/\b(?:deployed|verified)\b/i);
  });

  it("omits runtime statuses outside the four-state contract instead of leaking them", () => {
    const story = qualifyingStory();
    story.outcome = {
      ...storyStep("criterion-1", "Production deployment", "not_started"),
      state: "deployed",
    } as unknown as TaskStoryDiagramStory["outcome"];
    const result = deriveTaskStoryDiagram(story);
    expect(result.kind).toBe("text");
    expect(result.nodes.some((node) => node.id === "outcome")).toBe(false);
    expect(JSON.stringify(result)).not.toContain('"state":"deployed"');
  });

  it("retains reported qualification from an earlier grouped completed member", () => {
    const story = qualifyingStory();
    story.completed_work = [
      storyStep("change-0", "Earlier agent-reported change", "done", true),
      storyStep("change-1", "Latest recorded change"),
    ];
    const completed = graph(story).nodes.find((node) => node.id === "completed-work");
    expect(completed?.label).toBe("Latest recorded change");
    expect(completed?.completed_count).toBe(2);
    expect(completed?.reported).toBe(true);
  });

  it("groups pending decisions and every blocker without losing evidence or recorded relations", () => {
    const story = qualifyingStory();
    story.blockers = [
      storyStep("blocker-a", "Certificate needs rotation", "needs_you", true),
      storyStep("blocker-b", "Choose the rollout region", "needs_you"),
    ];
    story.relations = [
      { from: "request-1", to: "decision-1", kind: "recorded" },
      { from: "decision-1", to: "change-1", kind: "recorded" },
      { from: "change-1", to: "worker-a", kind: "recorded" },
      { from: "worker-a", to: "blocker-b", kind: "recorded" },
      { from: "blocker-a", to: "criterion-1", kind: "recorded" },
    ];
    const result = graph(story);
    const blocker = result.nodes.find((node) => node.id === "blocker");
    expect(blocker?.members.map((member) => member.id)).toEqual(["decision-2", "blocker-a", "blocker-b"]);
    expect(blocker?.blocker_count).toBe(3);
    expect(blocker?.state).toBe("needs_you");
    expect(blocker?.reported).toBe(true);
    expect(blocker?.evidence_ids).toEqual(["evidence:decision-2", "evidence:blocker-a", "evidence:blocker-b"]);
    expect(result.edges.every((edge) => edge.kind === "recorded")).toBe(true);
  });

  it("resolves selected evidence from the current revision and clears removed slots", () => {
    const before = graph(qualifyingStory());
    expect(resolveTaskStoryDiagramSelection(before, "current")?.evidence_ids).toEqual([
      "evidence:worker-a", "evidence:worker-b",
    ]);
    expect(resolveTaskStoryDiagramSelection(before, null)).toBeNull();

    const updated = qualifyingStory();
    updated.source_revision = "revision-2";
    updated.current = [...updated.current!, storyStep("worker-c", "New worker", "current")];
    const after = graph(updated);
    expect(resolveTaskStoryDiagramSelection(after, "current")?.evidence_ids).toEqual([
      "evidence:worker-a", "evidence:worker-b", "evidence:worker-c",
    ]);
    expect(resolveTaskStoryDiagramSelection(text(updated, { narrow: true }), "current")?.evidence_ids).toHaveLength(3);

    delete updated.pending_decision;
    updated.relations = [
      { from: "request-1", to: "decision-1", kind: "recorded" },
      { from: "decision-1", to: "change-1", kind: "recorded" },
      { from: "change-1", to: "worker-a", kind: "recorded" },
      { from: "worker-a", to: "criterion-1", kind: "recorded" },
    ];
    const removed = graph(updated);
    expect(removed.nodes.some((node) => node.id === "blocker")).toBe(false);
    expect(resolveTaskStoryDiagramSelection(removed, "blocker")).toBeNull();
  });

  it("focuses a needs-you decision instead of a grouped current slot whose workers are done", () => {
    const story = qualifyingStory();
    delete story.pending_decision;
    story.key_decision = storyStep("decision-1", "Owner decision is still needed", "needs_you");
    story.current = [
      storyStep("worker-a", "First finished worker", "done"),
      storyStep("worker-b", "Second finished worker", "done"),
    ];
    story.relations = [
      { from: "request-1", to: "decision-1", kind: "recorded" },
      { from: "decision-1", to: "change-1", kind: "recorded" },
      { from: "change-1", to: "worker-a", kind: "recorded" },
      { from: "worker-a", to: "criterion-1", kind: "recorded" },
    ];
    const result = graph(story);
    expect(result.nodes.find((node) => node.id === "current")?.state).toBe("done");
    expect(result.nodes.find((node) => node.current_focus)?.id).toBe("key-decision");
  });

  it("derives fallback focus from the rendered completed-work representative, not its oldest member", () => {
    const story = qualifyingStory();
    delete story.current;
    delete story.pending_decision;
    story.completed_work = [
      storyStep("change-0", "Historical needs-you item", "needs_you"),
      storyStep("change-1", "Latest completed item", "done"),
    ];
    story.blockers = [storyStep("blocker-done", "Recorded resolved blocker", "done")];
    story.outcome = storyStep("criterion-1", "Recorded outcome", "done");
    story.relations = [
      { from: "request-1", to: "decision-1", kind: "recorded" },
      { from: "decision-1", to: "change-0", kind: "recorded" },
      { from: "change-0", to: "blocker-done", kind: "recorded" },
      { from: "blocker-done", to: "criterion-1", kind: "recorded" },
    ];
    const result = graph(story);
    expect(result.nodes.find((node) => node.id === "completed-work")?.state).toBe("done");
    expect(result.nodes.find((node) => node.current_focus)?.id).toBe("outcome");
  });

  it("ignores malformed relations and deduplicates grouped record IDs", () => {
    const story = qualifyingStory();
    story.current = [
      storyStep("worker-a", "First worker wins", "current"),
      { ...storyStep("worker-a", "Duplicate worker loses", "current"), evidence_ids: ["evidence:duplicate"] },
      storyStep("worker-b", "Second unique worker", "current"),
    ];
    story.relations = [null, ...story.relations!] as unknown as TaskStoryDiagramStory["relations"];
    const result = graph(story);
    const current = result.nodes.find((node) => node.id === "current");
    expect(current?.members.map((member) => member.id)).toEqual(["worker-a", "worker-b"]);
    expect(current?.members[0]?.label).toBe("First worker wins");
    expect(current?.evidence_ids).not.toContain("evidence:duplicate");
    expect(result.edges.map((edge) => edge.kind)).toEqual(["recorded", "recorded", "recorded", "planned", "inferred"]);
  });
});
