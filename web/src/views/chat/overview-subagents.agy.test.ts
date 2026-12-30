import { describe, expect, it } from "vitest";
import { emptyTaskIndex } from "../../lib/tasks";
import type { Interaction, Session } from "../../lib/types";
import { collectOverviewSubagents } from "./overview-subagents";

// #33211: an Antigravity parent lists each subagent once. The node reports it both embedded in the parent
// ("<parent>@<uuid>") and as a standalone session ("agy-<uuid>", "agy2-<uuid>", "agy-<profile>-<uuid>" or
// "desktop-agy-<uuid>"); the standalone copy folds into the embedded row while preserving live status/activity.
const uuid = "0f1e2d3c-4b5a-4c6d-8e7f-a1b2c3d4e5f6";

function subagentRows(agent: string, standaloneId: string) {
  const parent: Session = {
    machine_id: "laptop",
    session_id: "p1",
    title: "Parent",
    cwd: "/code/app",
    agent,
    status: "working",
    state: "working",
    subagents: [{ id: uuid, session_id: `p1@${uuid}`, description: "Embedded subagent", running: true, started_at: "2026-12-16T01:00:00Z" }],
  };
  const standalone: Session = {
    machine_id: "laptop",
    session_id: standaloneId,
    title: "Standalone copy",
    cwd: "/code/app",
    agent,
    status: "working",
    state: "working",
    folded_under: "p1",
    is_subagent: true,
  };
  return collectOverviewSubagents({
    session: parent,
    children: [standalone],
    allSessions: [parent, standalone],
    interactions: [],
    items: [],
    tasks: emptyTaskIndex(),
    machines: [],
  }).map((item) => item.sid);
}

describe("collectOverviewSubagents: Antigravity subagents (#33211)", () => {
  it.each([
    ["agy", `agy-${uuid}`],
    ["agy", `agy-work-${uuid}`],
    ["agy2", `agy2-${uuid}`],
    ["antigravity-desktop", `desktop-agy-${uuid}`],
  ])("an %s parent folds the standalone copy into the embedded row", (agent, standaloneId) => {
    expect(subagentRows(agent, standaloneId)).toEqual([`p1@${uuid}`]);
  });

  it("preserves needs_you, failed, live activity, and fresher updatedAt when folding standalone Antigravity rows", () => {
    const parent: Session = {
      machine_id: "laptop",
      session_id: "agy-work-parent",
      title: "Parent",
      cwd: "/code/app",
      agent: "agy",
      status: "idle",
      state: "idle",
      subagents: [
        {
          id: uuid,
          session_id: `agy-work-parent@${uuid}`,
          description: "Codebase Researcher",
          running: false,
          started_at: "2026-12-16T01:00:00Z",
          updated_at: "2026-12-16T01:01:00Z",
          tool_use_id: "call_2@abcdef0123456789abcd_0",
        },
      ],
    };
    const standalone: Session = {
      machine_id: "laptop",
      session_id: `agy-work-${uuid}`,
      title: "",
      cwd: "/code/app",
      agent: "agy",
      status: "blocked",
      state: "needs_you",
      activity: "Waiting for shell approval",
      updated_at: "2026-12-16T01:05:00Z",
      folded_under: "agy-work-parent",
      is_subagent: true,
    };
    const ix: Interaction = {
      id: "ix-agy-1",
      machine_id: "laptop",
      session_id: `agy-work-${uuid}`,
      folded_under: "agy-work-parent",
      kind: "permission",
      tool_name: "Bash",
    };

    const needs = collectOverviewSubagents({
      session: parent,
      children: [standalone],
      allSessions: [parent, standalone],
      interactions: [ix],
      items: [],
      tasks: emptyTaskIndex(),
      machines: [],
    });
    expect(needs).toHaveLength(1);
    expect(needs[0]).toMatchObject({
      sid: `agy-work-parent@${uuid}`,
      title: "Codebase Researcher",
      status: "needs_you",
      doing: "Waiting for shell approval",
      updatedAt: "2026-12-16T01:05:00Z",
      call: "call_2@abcdef0123456789abcd_0",
    });

    const failedStandalone: Session = {
      ...standalone,
      status: "idle",
      state: "idle",
      turn_error: "quota exceeded",
      activity: "",
    };
    const failed = collectOverviewSubagents({
      session: parent,
      children: [failedStandalone],
      allSessions: [parent, failedStandalone],
      interactions: [],
      items: [],
      tasks: emptyTaskIndex(),
      machines: [],
    });
    expect(failed).toHaveLength(1);
    expect(failed[0]?.status).toBe("failed");
    expect(failed[0]?.doing).toBeUndefined();
  });

  it("a Claude parent keeps a standalone child even with that id shape", () => {
    expect(subagentRows("claude", `agy-${uuid}`)).toEqual([`p1@${uuid}`, `agy-${uuid}`]);
  });
});
