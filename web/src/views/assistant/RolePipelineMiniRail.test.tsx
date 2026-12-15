// @vitest-environment jsdom
// The compact pipeline rail reads the to-do's projected summary (no request per row) and only loads the role catalog
// when its quick-swap menu opens. Off means nothing is drawn and no request is made.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Todo } from "../../lib/todos";
import { collaborationRoleSlug, rolePipelineStageID, type RolePipelineSummary } from "../../lib/task-core-wire";

const api = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));
import { getState } from "../../lib/store";
import RolePipelineMiniRail from "./RolePipelineMiniRail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  api.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); });

const summary = (over: Partial<RolePipelineSummary> = {}): RolePipelineSummary => ({
  state: "rework", current: 1, total: 2, rework_rounds: 1, max_rework_rounds: 2,
  stages: [
    { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
    { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true, sent_back: true },
  ],
  last_head: "0123456789abcdef", last_finding: "the regression test is missing",
  updated_at: "2026-12-14T01:00:00Z", ...over,
});
const todo = (rp: RolePipelineSummary | undefined): Todo => ({
  id: "todo_1", title: "Fix the login crash", role_pipeline: rp, manager: "assistant",
} as unknown as Todo);

it("draws the dynamic stages, rework count and receipt, with no request", () => {
  Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: true, conversations: [] } });
  act(() => root.render(<RolePipelineMiniRail todo={todo(summary())} />));
  expect(host.querySelector("[data-role-pipeline-mini]")?.getAttribute("data-role-pipeline-mini")).toBe("rework");
  expect(host.querySelector('[data-mini-stage="0"]')?.textContent).toContain("@codeinsight");
  expect(host.querySelector('[data-mini-stage="1"]')?.textContent).toContain("@dev");
  expect(host.querySelector("[data-role-pipeline-mini-rework]")?.textContent).toContain("1/2");
  expect(host.querySelector("[data-role-pipeline-mini-finding]")?.textContent).toContain("regression test");
  expect(api).not.toHaveBeenCalled();
});

it("clears the orange sent-back stage and stale finding once the review has passed", () => {
  Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: true, conversations: [] } });
  const passed: RolePipelineSummary = {
    state: "pending_review", current: 1, total: 2, rework_rounds: 1, max_rework_rounds: 2,
    stages: [
      { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), done: true },
      // An older manager could still project the historical marker: the rail must not paint it while not reworking.
      { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review"), done: true, sent_back: true },
    ],
    last_finding: "the regression test is missing", updated_at: "2026-12-14T01:00:00Z",
  };
  act(() => root.render(<RolePipelineMiniRail todo={todo(passed)} />));
  const review = host.querySelector<HTMLElement>('[data-mini-stage="1"]');
  expect(review?.textContent).toContain("✓");
  expect(review?.textContent).not.toContain("!");
  expect(review?.className).toContain("green");
  expect(review?.className).not.toContain("orange");
  expect(host.querySelector("[data-role-pipeline-mini-finding]")).toBeNull();
  expect(host.querySelector("[data-role-pipeline-mini-rework]")).toBeNull();
});

it("stays silent while collaboration_roles is off, with or without a summary", () => {
  Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: false, conversations: [] } });
  act(() => root.render(<RolePipelineMiniRail todo={todo(summary())} />));
  expect(host.textContent).toBe("");
  expect(api).not.toHaveBeenCalled();
});

it("loads the role catalog only when the owner opens the inline swap", async () => {
  Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: true, conversations: [] } });
  api.mockResolvedValueOnce({ roles: [{ role: "@review", name: "Reviewer", capability: "review", kind: "review", runtime: "claude", readonly: true, worktree: false, default_contract: { commit: true, verdict: true }, purpose: "" }] });
  act(() => root.render(<RolePipelineMiniRail todo={todo(summary())} />));
  const swap = host.querySelector<HTMLButtonElement>("[data-role-pipeline-mini-swap]");
  expect(swap).not.toBeNull();
  await act(async () => { swap!.click(); });
  expect(api).toHaveBeenCalledTimes(1);
  expect(api.mock.calls[0][0]).toBe("/assistant/collaboration-roles");
});
