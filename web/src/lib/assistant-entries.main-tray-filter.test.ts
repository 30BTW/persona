import { describe, expect, it } from "vitest";
import { assistantEntries } from "./assistant-entries";
import { withTrayFinished, withTrayRunning } from "./conversation-tray";
import {
  conversationTrayEpoch,
  conversationTrayRowKey,
  type ConversationTray,
} from "./conversation-tray-wire";
import type { Todo } from "./todos";
import type { Interaction, Session } from "./types";

const now = Date.parse("2026-12-29T10:00:00Z");
const at = "2026-12-29T09:40:00Z";
const main = "main-chat";
const dirAlpha = "dir-alpha";
const sideChat = "side-chat";

function session(id: string, state: Session["state"] = "working"): Session {
  return {
    machine_id: "m1",
    session_id: id,
    cwd: "/work/app",
    title: id,
    state,
    status: state === "working" ? "running" : "idle",
    state_since: "2026-12-29T09:55:00Z",
    updated_at: "2026-12-29T09:58:00Z",
  };
}

function buildFixture() {
  const sessions: Session[] = [
    session("s-main"),
    session("s-dir-run"),
    session("s-dir-manual"),
    session("s-standalone"),
  ];
  const todos: Todo[] = [
    {
      id: "t-main-run", title: "Main own task", origin: main, created_at: at, updated_at: "2026-12-29T09:58:00Z",
      agents: [{ machine_id: "m1", session_id: "s-main", linked_at: at }],
    },
    {
      id: "t-side-run", title: "Ordinary side chat task", origin: sideChat, created_at: at, updated_at: "2026-12-29T09:57:00Z",
      brief: { goal: "Check status" },
    },
    {
      id: "t-dir-run", title: "Direction running task", origin: main,
      direction_id: dirAlpha, effective_direction_id: dirAlpha,
      created_at: at, updated_at: "2026-12-29T09:58:00Z",
      supervision: { supervisor: dirAlpha },
      agents: [{ machine_id: "m1", session_id: "s-dir-run", linked_at: at }],
    },
    {
      id: "t-dir-manual", title: "Manual direction task", origin: "",
      direction_id: dirAlpha, effective_direction_id: dirAlpha,
      created_at: at, updated_at: "2026-12-29T09:58:00Z",
      agents: [{ machine_id: "m1", session_id: "s-dir-manual", linked_at: at }],
    },
    {
      id: "t-dir-parked", title: "Direction parked task", origin: dirAlpha, effective_direction_id: dirAlpha,
      created_at: at, updated_at: "2026-12-29T09:50:00Z",
      supervision: {
        supervisor: dirAlpha,
        state: "parked",
        parked: { reason: "Waiting on CI", until: "CI passes", waiting_on: "external_event", count: 1 },
      },
    },
    {
      id: "t-dir-review", title: "Direction review task", origin: dirAlpha, effective_direction_id: dirAlpha,
      created_at: at, updated_at: "2026-12-29T09:52:00Z",
      supervision: { supervisor: dirAlpha, state: "pending_review", updated_at: "2026-12-29T09:52:00Z" },
    },
    {
      id: "t-dir-verify", title: "Direction verify task", origin: dirAlpha, effective_direction_id: dirAlpha,
      created_at: at, updated_at: "2026-12-29T09:52:00Z",
      supervision: { supervisor: dirAlpha, state: "user_check", updated_at: "2026-12-29T09:52:00Z" },
    },
    {
      id: "t-dir-finished", title: "Direction finished task", origin: dirAlpha, effective_direction_id: dirAlpha,
      created_at: "2026-12-29T08:00:00Z", updated_at: "2026-12-29T09:50:00Z", done_at: "2026-12-29T09:50:00Z",
    },
    {
      id: "t-dir-shelved", title: "Direction shelved task", origin: dirAlpha, effective_direction_id: dirAlpha,
      created_at: "2026-12-25T08:00:00Z", updated_at: "2026-12-25T08:00:00Z",
    },
    {
      id: "t-dir-escalated", title: "Direction escalated decision", origin: dirAlpha, effective_direction_id: dirAlpha,
      created_at: at, updated_at: "2026-12-29T09:59:00Z",
      supervision: { supervisor: dirAlpha, state: "needs_user", updated_at: "2026-12-29T09:59:00Z" },
      ask: { verdict: "Approve rollout", outcome: "decide", asked_at: "2026-12-29T09:59:00Z" },
    },
  ];
  const interactions: Interaction[] = [];
  return { todos, sessions, interactions };
}

describe("assistantEntries excludeDirectionTasks", () => {
  it("keeps existing aggregated main tray behavior when off (default)", () => {
    const { todos, sessions, interactions } = buildFixture();
    const res = assistantEntries({
      conversation: main, main, todos, sessions, interactions, plans: {}, feed: [], now,
    });
    expect(res.running.map((r) => r.key)).toEqual(expect.arrayContaining(["task:t-main-run", "task:t-side-run", "task:t-dir-run", "task:t-dir-manual", "agent:m1/s-standalone"]));
    expect(res.parked.map((r) => r.key)).toEqual(["task:t-dir-parked"]);
    expect(res.review.map((r) => r.key)).toEqual(["task:t-dir-review"]);
    expect(res.verify.map((r) => r.key)).toEqual(["task:t-dir-verify"]);
    expect(res.finished.map((r) => r.key)).toEqual(["task:t-dir-finished"]);
    expect(res.shelved.map((r) => r.key)).toEqual(["task:t-dir-shelved"]);
    expect(res.needsYou.map((r) => r.key)).toEqual(["task:t-dir-escalated"]);
  });

  it("filters resident-direction tasks from Main non-Needs-you trays while keeping escalated Needs you and folding agents", () => {
    const { todos, sessions, interactions } = buildFixture();
    const cards = [{ id: "task:t-dir-run", todo_id: "t-dir-run", at, updated_at: "2026-12-29T09:58:00Z", state: "working" }];
    const res = assistantEntries({
      conversation: main, main, todos, sessions, interactions, plans: {}, feed: [], cards, now,
      excludeDirectionTasks: true,
    });

    const runningKeys = res.running.map((r) => r.key);
    expect(runningKeys).toEqual(expect.arrayContaining(["task:t-main-run", "task:t-side-run", "agent:m1/s-standalone"]));
    expect(runningKeys).not.toContain("task:t-dir-run");
    expect(runningKeys).not.toContain("task:t-dir-manual");
    expect(runningKeys).not.toContain("agent:m1/s-dir-run");
    expect(runningKeys).not.toContain("agent:m1/s-dir-manual");
    expect(res.parked).toEqual([]);
    expect(res.review).toEqual([]);
    expect(res.verify).toEqual([]);
    expect(res.finished).toEqual([]);
    expect(res.shelved).toEqual([]);
    expect(res.needsYou.map((r) => r.key)).toEqual(["task:t-dir-escalated"]);

    // Pairing with the hub-sorted tray keeps counts and row lists identical with zero drift.
    const hubTray: ConversationTray = {
      epoch: conversationTrayEpoch("e1"),
      rev: 2,
      as_of: now,
      entries: {
        running: {
          n: 3,
          rows: [
            { key: conversationTrayRowKey("task:t-main-run") },
            { key: conversationTrayRowKey("task:t-side-run") },
            { key: conversationTrayRowKey("agent:m1/s-standalone") },
          ],
        },
        finished: { n: 0, rows: [] },
      },
    };
    const mergedRunning = withTrayRunning(res, hubTray);
    const merged = withTrayFinished(mergedRunning.entries, hubTray);
    expect(mergedRunning.running).toBe(3);
    expect(merged.entries.running.map((r) => r.key)).toEqual(["task:t-main-run", "task:t-side-run", "agent:m1/s-standalone"]);
    expect(merged.finished).toBe(0);
    expect(merged.entries.finished).toEqual([]);
  });

  it("leaves a direction conversation's own tray untouched when excludeDirectionTasks is true", () => {
    const { todos, sessions, interactions } = buildFixture();
    const off = assistantEntries({
      conversation: dirAlpha, main, todos, sessions, interactions, plans: {}, feed: [], now,
      excludeDirectionTasks: false,
    });
    const on = assistantEntries({
      conversation: dirAlpha, main, todos, sessions, interactions, plans: {}, feed: [], now,
      excludeDirectionTasks: true,
    });
    expect(on.running.map((r) => r.key)).toEqual(off.running.map((r) => r.key));
    expect(on.parked.map((r) => r.key)).toEqual(["task:t-dir-parked"]);
    expect(on.review.map((r) => r.key)).toEqual(["task:t-dir-review"]);
    expect(on.verify.map((r) => r.key)).toEqual(["task:t-dir-verify"]);
    expect(on.finished.map((r) => r.key)).toEqual(["task:t-dir-finished"]);
    expect(on.needsYou.map((r) => r.key)).toEqual(["task:t-dir-escalated"]);
  });
});
