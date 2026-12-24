// @vitest-environment jsdom
import { act } from "react";
import { useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { TaskStoryDiagram } from "./TaskStoryDiagram";
import type {
  TaskStoryDiagramSelection,
  TaskStoryDiagramSlot,
  TaskStoryDiagramStory,
} from "./task-story-diagram";
import { linearStory, qualifyingStory, reportedMergeStory, storyStep } from "./task-story-diagram.test-fixtures";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

function one<T extends Element = HTMLElement>(selector: string): T {
  const element = host.querySelector<T>(selector);
  if (!element) throw new Error(`missing ${selector}`);
  return element;
}

function Scene({ story, onSelect, narrow = false }: {
  story: TaskStoryDiagramStory;
  onSelect: (selection: TaskStoryDiagramSelection | null) => void;
  narrow?: boolean;
}) {
  const [selected, setSelected] = useState<TaskStoryDiagramSlot | null>(null);
  return (
    <TaskStoryDiagram story={story} connected narrow={narrow} selectedNodeId={selected}
      onSelectNode={(selection) => { onSelect(selection); setSelected(selection?.node_id ?? null); }} />
  );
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
  vi.restoreAllMocks();
});

describe("TaskStoryDiagram", () => {
  it("renders a bounded LR flow, one focus, accessible states and labelled edge kinds", async () => {
    await act(async () => root.render(
      <TaskStoryDiagram story={qualifyingStory()} connected onSelectNode={() => {}} />,
    ));

    expect(host.querySelectorAll("[data-story-node]")).toHaveLength(6);
    expect(host.querySelectorAll("[data-current-focus]")).toHaveLength(1);
    expect(one("[data-current-focus]").getAttribute("data-story-node")).toBe("blocker");
    expect(host.textContent).toContain("2 parallel workers");
    expect(one<HTMLButtonElement>('[data-select-node="current"]').title).toBe("2 parallel workers");
    expect(host.textContent).toContain("Recorded");
    expect(host.textContent).toContain("Planned, inferred or unknown");
    expect(host.textContent).toContain("Done");
    expect(host.textContent).toContain("Current");
    expect(host.textContent).toContain("Needs you");
    expect(host.textContent).toContain("Not started");

    const edges = [...host.querySelectorAll<SVGGElement>("[data-edge-kind]")];
    expect(edges.map((edge) => edge.dataset.edgeKind)).toEqual(["recorded", "recorded", "recorded", "planned", "inferred"]);
    for (const edge of edges) {
      const line = edge.querySelector("[data-edge-line]");
      expect(line?.getAttribute("stroke-dasharray")).toBe(edge.dataset.edgeKind === "recorded" ? null : "5 4");
    }
    const x = [...host.querySelectorAll<HTMLElement>("[data-story-node]")].map((node) => node.style.left);
    expect(x).toEqual([...x].sort((a, b) => Number.parseFloat(a) - Number.parseFloat(b)));
  });

  it("filters existing evidence through a controlled callback and preserves selection and expansion", async () => {
    const onSelect = vi.fn();
    await act(async () => root.render(<Scene story={qualifyingStory()} onSelect={onSelect} />));

    await act(async () => one<HTMLButtonElement>('[data-expand-node="current"]').click());
    await act(async () => one<HTMLButtonElement>('[data-select-node="current"]').click());
    expect(onSelect).toHaveBeenLastCalledWith({
      task_id: "task-1",
      node_id: "current",
      evidence_ids: ["evidence:worker-a", "evidence:worker-b"],
    });
    expect(one('[data-select-node="current"]').getAttribute("aria-pressed")).toBe("true");
    expect(one('[data-expand-node="current"]').getAttribute("aria-expanded")).toBe("true");
    const before = one("[data-story-node='current']");
    const left = before.style.left;
    const top = before.style.top;

    const updated = qualifyingStory();
    updated.source_revision = "revision-2";
    updated.current = [
      ...updated.current!,
      storyStep("worker-c", "New worker retained in the expanded group", "current"),
    ];
    await act(async () => root.render(<Scene story={updated} onSelect={onSelect} />));

    expect(one('[data-select-node="current"]').getAttribute("aria-pressed")).toBe("true");
    expect(one('[data-expand-node="current"]').getAttribute("aria-expanded")).toBe("true");
    expect(one("[data-story-node='current']").style.left).toBe(left);
    expect(one("[data-story-node='current']").style.top).toBe(top);
    expect(one("[data-expanded-node='current']").textContent).toContain("New worker retained in the expanded group");
    expect(host.textContent).toContain("3 parallel workers");

    await act(async () => one<HTMLButtonElement>('[data-select-node="current"]').click());
    expect(onSelect).toHaveBeenLastCalledWith(null);
  });

  it("shows the story as-of time and stale state on disconnect", async () => {
    await act(async () => root.render(
      <TaskStoryDiagram story={qualifyingStory()} connected={false} onSelectNode={() => {}} />,
    ));
    expect(one("[data-task-story-diagram]").getAttribute("data-stale")).toBe("true");
    expect(host.textContent).toContain("Stale");
    expect(host.textContent).toContain("Updated");
    expect(one("[data-updated-at]").getAttribute("data-updated-at")).toBe("2026-12-24T10:15:00Z");

    await act(async () => root.render(
      <TaskStoryDiagram story={qualifyingStory()} connected onSelectNode={() => {}} />,
    ));
    expect(host.querySelector("[data-stale-label]")).toBeNull();
    expect(host.textContent).toContain("Updated");
  });

  it("retains a complete text flow for simple tasks and narrow layouts", async () => {
    await act(async () => root.render(
      <TaskStoryDiagram story={linearStory()} connected onSelectNode={() => {}} />,
    ));
    expect(host.querySelector("[data-task-story-diagram-graph]")).toBeNull();
    expect(one("[data-task-story-diagram-text]").getAttribute("data-fallback-reason")).toBe("simple");
    expect(host.textContent).toContain("Fix one typo");
    expect(host.textContent).toContain("Typo fixed");
    expect(host.textContent).toContain("Prepare the reply");
    expect(host.textContent).toContain("Reply sent");

    await act(async () => root.render(
      <TaskStoryDiagram story={qualifyingStory()} connected narrow onSelectNode={() => {}} />,
    ));
    expect(host.querySelector("[data-task-story-diagram-graph]")).toBeNull();
    expect(one("[data-task-story-diagram-text]").getAttribute("data-fallback-reason")).toBe("narrow");
    expect(host.textContent).toContain("Ship the production fix");
    expect(host.textContent).toContain("Approve the rollout");
    expect(host.textContent).toContain("Production deployment");
  });

  it("keeps members, counts, focus and evidence selection available in text mode", async () => {
    const onSelect = vi.fn();
    const story = qualifyingStory();
    story.completed_work = [storyStep("change-0", "Earlier completed work"), storyStep("change-1", "Latest completed work")];
    story.blockers = [
      storyStep("blocker-a", "Certificate needs rotation", "needs_you", true),
      storyStep("blocker-b", "Choose the rollout region", "needs_you"),
    ];
    await act(async () => root.render(<Scene story={story} narrow onSelect={onSelect} />));

    expect(host.querySelector("[data-task-story-diagram-graph]")).toBeNull();
    expect(host.textContent).toContain("Check the release candidate");
    expect(host.textContent).toContain("Replay the failure fixture");
    expect(host.textContent).toContain("Certificate needs rotation");
    expect(host.textContent).toContain("Choose the rollout region");
    expect(one("[data-text-node='completed-work']").textContent).toContain("2 completed steps");
    expect(one("[data-text-node='blocker']").textContent).toContain("3 items need attention");
    expect(one("[data-text-node='blocker']").textContent).toContain("Reported");
    expect(one("[data-text-node='blocker']").getAttribute("data-current-focus")).toBe("");
    expect(one("[data-text-node='blocker'] [data-select-node]").getAttribute("aria-current")).toBe("step");

    await act(async () => one<HTMLButtonElement>("[data-text-node='current'] [data-select-node]").click());
    expect(onSelect).toHaveBeenLastCalledWith({
      task_id: "task-1",
      node_id: "current",
      evidence_ids: ["evidence:worker-a", "evidence:worker-b"],
    });
    expect(one("[data-text-node='current'] [data-select-node]").getAttribute("aria-pressed")).toBe("true");

    const updated = { ...story, current: [...story.current!, storyStep("worker-c", "New narrow worker", "current")] };
    await act(async () => root.render(<Scene story={updated} narrow onSelect={onSelect} />));
    expect(one("[data-text-node='current'] [data-select-node]").getAttribute("aria-pressed")).toBe("true");
    expect(host.textContent).toContain("New narrow worker");

    await act(async () => one<HTMLButtonElement>("[data-text-node='current'] [data-select-node]").click());
    expect(onSelect).toHaveBeenLastCalledWith(null);
  });

  it("uses a default line border and never mixes focused and not-started border colors", async () => {
    const story = qualifyingStory();
    story.current = [
      storyStep("worker-a", "Finished first worker", "done"),
      storyStep("worker-b", "Finished second worker", "done"),
    ];
    story.pending_decision = storyStep("decision-2", "Planned future decision", "not_started");
    await act(async () => root.render(<TaskStoryDiagram story={story} connected onSelectNode={() => {}} />));

    expect(one("[data-select-node='request']").classList).toContain("border-line");
    expect(one("[data-select-node='request']").classList).not.toContain("border-accent");
    expect(one("[data-story-node='blocker']").getAttribute("data-current-focus")).toBeNull();
    expect(one("[data-select-node='blocker']").classList).toContain("border-line-strong");
    expect(one("[data-select-node='blocker']").classList).not.toContain("border-accent");
    expect(one("[data-story-node='outcome']").getAttribute("data-current-focus")).toBe("");
    expect(one("[data-select-node='outcome']").classList).toContain("border-accent");
    expect(one("[data-select-node='outcome']").classList).toContain("border-dashed");
    expect(one("[data-select-node='outcome']").classList).not.toContain("border-line-strong");
    expect(one("[data-select-node='outcome']").classList).not.toContain("border-line");
  });

  it("coalesces a burst of revisions to the final snapshot without losing selection", async () => {
    const onSelect = vi.fn();
    await act(async () => root.render(<Scene story={qualifyingStory()} onSelect={onSelect} />));
    await act(async () => one<HTMLButtonElement>('[data-select-node="current"]').click());

    await act(async () => {
      for (let i = 2; i <= 25; i++) {
        root.render(<Scene story={{ ...qualifyingStory(), source_revision: `revision-${i}` }} onSelect={onSelect} />);
      }
    });
    expect(one("[data-task-story-diagram]").getAttribute("data-source-revision")).toBe("revision-25");
    expect(one('[data-select-node="current"]').getAttribute("aria-pressed")).toBe("true");
  });

  it("keeps merged and reported-only claims out of deployed/verified states", async () => {
    await act(async () => root.render(
      <TaskStoryDiagram story={reportedMergeStory()} connected onSelectNode={() => {}} />,
    ));
    expect(one("[data-story-node='completed-work']").textContent).toContain("PR #42 merged");
    expect(one("[data-story-node='completed-work']").textContent).toContain("Reported · 2 completed steps");
    expect(one("[data-story-node='outcome']").getAttribute("data-state")).toBe("not_started");
    expect(one("[data-story-node='current']").textContent).toContain("Reported");
    expect(host.textContent).not.toMatch(/\b(?:Deployed|Verified)\b/);
  });
});
