// @vitest-environment jsdom
// A Direction Leader's concurrent pipeline strip: it projects the direction's active to-dos' summaries, filters by the
// direction, collapses, and loads the dynamic catalog only from a swap.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Todo } from "../../lib/todos";
import { collaborationRoleSlug, rolePipelineStageID, type RolePipelineSummary } from "../../lib/task-core-wire";

vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api: vi.fn() }));
import { getState } from "../../lib/store";
import DirectionPipelineStrip from "./DirectionPipelineStrip";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); });

const summary = (state: RolePipelineSummary["state"], role: string): RolePipelineSummary => ({
  state, current: 1, total: 2, rework_rounds: state === "rework" ? 1 : 0, max_rework_rounds: 2,
  stages: [{ id: rolePipelineStageID("a"), kind: "implement", role: collaborationRoleSlug(role), current: true }, { id: rolePipelineStageID("b"), kind: "review", role: collaborationRoleSlug("@review") }],
  last_finding: state === "rework" ? "missing test" : undefined,
  updated_at: "2026-12-14T01:00:00Z",
});
const todo = (id: string, direction: string, state: RolePipelineSummary["state"], done = false): Todo => ({
  id, title: id, effective_direction_id: direction, done_at: done ? "2026-12-14T01:00:00Z" : undefined,
  role_pipeline: summary(state, "@dev"),
} as unknown as Todo);

it("shows only the direction's active pipelines, with rework kept visible", () => {
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: true, conversations: [] },
    todos: [
      todo("t1", "dir_a", "running"),
      todo("t2", "dir_a", "rework"),
      todo("t3", "dir_b", "running"),
      todo("t4", "dir_a", "pending_review", true),
      { ...todo("t5", "dir_a", "running"), role_pipeline: undefined } as unknown as Todo,
    ],
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  const strip = host.querySelector("[data-direction-pipeline-strip]");
  expect(strip?.getAttribute("data-direction-pipeline-count")).toBe("2");
  expect(host.querySelectorAll("[data-direction-pipeline-card]")).toHaveLength(2);
  expect(host.querySelector("[data-direction-pipeline-rework]")?.textContent).toContain("1/2");
  expect(host.querySelector("[data-direction-pipeline-strip]")?.getAttribute("aria-label")).toContain("Release");
});

it("draws nothing while the switch is off or the direction has no active pipeline", () => {
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: false, conversations: [] },
    todos: [todo("t1", "dir_a", "running")],
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  expect(host.textContent).toBe("");
  Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: true, conversations: [] }, todos: [todo("t2", "dir_b", "running")] });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  expect(host.textContent).toBe("");
});

it("collapses to the summary row", () => {
  Object.assign(getState(), {
    assistant: { manager: "assistant", collaboration_roles: true, conversations: [] },
    todos: [todo("t1", "dir_a", "running")],
  });
  act(() => root.render(<DirectionPipelineStrip sid="dir_a" name="Release" manager="assistant" />));
  const button = host.querySelector<HTMLButtonElement>("[data-direction-pipeline-collapse]")!;
  act(() => button.click());
  expect(host.querySelector("[data-direction-pipeline-cards]")).toBeNull();
  expect(host.querySelector("[data-direction-pipeline-strip]")).not.toBeNull();
});
