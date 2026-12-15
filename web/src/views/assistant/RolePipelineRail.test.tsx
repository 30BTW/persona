// @vitest-environment jsdom
// A task without a collaboration-role pipeline has no rail at all: no banner, no composer, no loading strip. When the
// store already knows the task has none, the rail asks the hub nothing either. Only a real pipeline draws the line.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const reads = vi.hoisted(() => ({ pipeline: vi.fn(), roles: vi.fn(async () => [] as unknown[]) }));
vi.mock("../../lib/role-pipeline", async (original) => {
  const mod = await original<typeof import("../../lib/role-pipeline")>();
  return { ...mod, readRolePipeline: reads.pipeline, readCollaborationRoles: reads.roles };
});
import { getState } from "../../lib/store";
import type { RolePipeline } from "../../lib/role-pipeline";
import type { Todo } from "../../lib/todos";
import RolePipelineRail from "./RolePipelineRail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  reads.pipeline.mockReset();
  reads.roles.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: true, conversations: [] } });
});
afterEach(() => { act(() => root.unmount()); host.remove(); });

const task = (withPipeline: boolean): Todo => ({
  id: "todo_1", title: "Fix the login crash", manager: "assistant",
  ...(withPipeline ? { role_pipeline: { state: "running", current: 0, total: 2, rework_rounds: 0, max_rework_rounds: 2, stages: [], updated_at: "2026-12-14T01:00:00Z" } } : {}),
} as unknown as Todo);

const running: RolePipeline = {
  todo_id: "todo_1", stages: [
    { id: "investigate", kind: "investigate", role: "@codeinsight", readonly: true, prompt: "find", contract: { artifact: true } },
    { id: "review", kind: "review", role: "@review", prompt: "check", contract: { commit: true, verdict: true } },
  ],
  max_rework_rounds: 2, state: "running", current: 0, rework_rounds: 0, created_at: "2026-12-14T01:00:00Z", updated_at: "2026-12-14T01:00:00Z",
};

it("is zero pixels and zero requests for a task the store says has no pipeline", async () => {
  Object.assign(getState(), { todos: [task(false)] });
  await act(async () => { root.render(<RolePipelineRail todoId="todo_1" />); });
  expect(host.textContent).toBe("");
  expect(host.querySelector("[data-role-pipeline]")).toBeNull();
  expect(reads.pipeline).not.toHaveBeenCalled();
});

it("stays empty when the hub answers that the task has no pipeline", async () => {
  reads.pipeline.mockResolvedValue(null);
  Object.assign(getState(), { todos: [] });
  await act(async () => { root.render(<RolePipelineRail todoId="todo_1" />); });
  expect(reads.pipeline).toHaveBeenCalledTimes(1);
  expect(host.textContent).toBe("");
  expect(host.querySelector("[data-role-pipeline]")).toBeNull();
});

it("draws the quiet stage line only for a real pipeline", async () => {
  reads.pipeline.mockResolvedValue(running);
  Object.assign(getState(), { todos: [task(true)] });
  await act(async () => { root.render(<RolePipelineRail todoId="todo_1" />); });
  expect(host.querySelector('[data-role-pipeline="running"]')).not.toBeNull();
  expect(host.querySelector('[data-role-stage="0"]')?.textContent).toContain("@codeinsight");
  expect(host.textContent).not.toContain("Run this task through collaboration roles");
});

it("draws nothing while the Labs switch is off", async () => {
  Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: false, conversations: [] }, todos: [task(true)] });
  await act(async () => { root.render(<RolePipelineRail todoId="todo_1" />); });
  expect(host.textContent).toBe("");
  expect(reads.pipeline).not.toHaveBeenCalled();
});
