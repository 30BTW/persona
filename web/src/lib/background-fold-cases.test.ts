import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import type { TimelineEntryMeta } from "./assistant-timeline-wire";
import { mergeRoundClasses, mergeRoundLocks, roundClass } from "./background-fold";
import { projectChatLines, type ChatLine } from "./turns";
import type { Item } from "./types";

// The hub checks its own verdicts against the same cases (server/internal/transcript/fold_background_fixtures_test.go).
// `lock` is the round's timeline_entries reason in a page; `marked` is the item a push or a page marks for the owner.
interface SharedCase { name: string; folds: boolean; lock?: TimelineEntryMeta["lock_reason"]; marked?: string; items: Item[] }
const { cases } = JSON.parse(
  readFileSync(new URL("../../../spec/fixtures/background-fold/cases.json", import.meta.url), "utf8"),
) as { cases: SharedCase[] };
const locked = cases.filter((c) => c.lock);
const failed = cases.filter((c) => c.lock === "failure_or_alert");

const DEFAULT = { main: true, background: true, pushGrading: true };
const MODES = {
  "the default main conversation": DEFAULT,
  "push grading off": { ...DEFAULT, pushGrading: false },
  "a direction conversation": { background: true },
  "background activity detached": { ...DEFAULT, detachBackground: true },
  "folding off": { main: true, background: false },
};
const entry = (items: readonly Item[], lock?: TimelineEntryMeta["lock_reason"]) => ({
  id: `transcript:round:${items[0].id}`, class_id: "patrol_followup",
  ...(lock ? { eligibility: "locked_outside", lock_reason: lock } : { eligibility: "movable" }),
  anchor: { source_kind: "transcript", seq: items[0].seq, through_seq: items[items.length - 1].seq },
}) as TimelineEntryMeta;
const locksOf = (items: readonly Item[], lock?: TimelineEntryMeta["lock_reason"]) => mergeRoundLocks(new Map(), [entry(items, lock)]);
const hidden = (lines: readonly ChatLine[]) => lines.filter((line) => line.kind === "supervision" || line.kind === "background_fold");

describe("shared background fold cases", () => {
  it.each(cases.filter((c) => c.folds))("folds $name in the default main conversation", ({ items }) => {
    const { lines } = projectChatLines(items, { ...DEFAULT, roundLocks: locksOf(items) });
    expect(lines).toHaveLength(1);
    expect(lines[0]).toMatchObject({ kind: "supervision", foldCategory: expect.any(String) });
  });

  describe.each(Object.entries(MODES))("%s", (_mode, opts) => {
    it.each(locked)("keeps $name on the timeline by the page's lock", ({ items, lock }) => {
      const { lines } = projectChatLines(items, { ...opts, roundLocks: locksOf(items, lock) });
      expect(lines.length).toBeGreaterThan(0);
      expect(hidden(lines)).toEqual([]);
    });

    // The newest page at startup, a catch-up and the end of an older page bring neither.
    it.each(failed)("keeps $name on the timeline without a verdict or a mark", ({ items }) => {
      const { lines } = projectChatLines(items, opts);
      expect(lines.length).toBeGreaterThan(0);
      expect(hidden(lines)).toEqual([]);
    });

    it.each(failed)("keeps $name on the timeline by the pushed mark", ({ items, marked }) => {
      const { lines } = projectChatLines(items.map((it) => it.id === marked ? { ...it, supervision_user: true } : it), opts);
      expect(lines.length).toBeGreaterThan(0);
      expect(hidden(lines)).toEqual([]);
    });
  });
});

describe("round locks", () => {
  const { items } = failed[0];
  const last = items[items.length - 1];

  it("apply only to the round as the hub judged it", () => {
    const roundLocks = locksOf(items, "failure_or_alert");
    const finish: Item = { id: "c9#0", seq: 9, role: "assistant", kind: "tool_use", tool_use_id: "call-9", tool_name: "Bash", tool_input: {} };
    const wentOn: Item[] = [items[0], { ...last, is_error: false, narration: true }, finish, { id: "r10#0", seq: 10, role: "user", kind: "tool_result", tool_use_id: "call-9", text: "ok" }];
    expect(hidden(projectChatLines(wentOn, { ...DEFAULT, roundLocks }).lines)).toHaveLength(1);
  });

  it("follow a later page's verdict, keep unchanged identity and leave waiting cards to live state", () => {
    const locked = locksOf(items, "failure_or_alert");
    expect(mergeRoundLocks(locked, [entry(items, "failure_or_alert")])).toBe(locked);
    expect(mergeRoundLocks(locked, undefined)).toBe(locked);
    expect(mergeRoundLocks(locked, [entry(items)]).size).toBe(0);
    expect(locksOf(items, "pending").size).toBe(0);
  });

  it("add the rounds the hub keeps out for another reason than a failure", () => {
    const cutOff = cases.find((c) => c.name === "cut_off_mid_command")!;
    expect(hidden(projectChatLines(cutOff.items, DEFAULT).lines)).toHaveLength(1);
    expect(hidden(projectChatLines(cutOff.items, { ...DEFAULT, roundLocks: locksOf(cutOff.items, cutOff.lock) }).lines)).toEqual([]);
  });
});

describe("adopted timeline foldClasses filtering (#45548)", () => {
  const quietPatrol = cases.find((c) => c.name === "quiet_patrol")!.items;
  const openQuestion = cases.find((c) => c.name === "open_question")!.items;
  const reviewNeedsOwner = cases.find((c) => c.name === "review_needs_owner")!.items;
  const roundByClass: readonly { classId: string; foldCategory: string; items: Item[] }[] = [
    { classId: "patrol_followup", foldCategory: "patrol", items: quietPatrol },
    {
      classId: "supervision",
      foldCategory: "supervision",
      items: [
        { id: "s1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Check tasks", source: { kind: "supervision" }, injected: { kind: "system", state: "supervise", line: "Supervision" } },
        { id: "s2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "s-call", tool_name: "mcp__persona__supervision_finish", tool_input: { visibility: "silent" } },
        { id: "s3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "s-call", text: '{"visibility":"silent"}' },
      ],
    },
    {
      classId: "conversation_relay",
      foldCategory: "conversation",
      items: [
        { id: "c1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Relay note", source: { kind: "conversation", title: "Release desk" } },
        { id: "c2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "c-call", tool_name: "Read", tool_input: { file_path: "README.md" } },
        { id: "c3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "c-call", text: "ok" },
      ],
    },
    {
      classId: "scheduled_task",
      foldCategory: "scheduled_task",
      items: [
        { id: "t1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Run daily check", source: { kind: "scheduled_task", title: "Daily check" } },
        { id: "t2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "t-call", tool_name: "Bash", tool_input: { command: "date" } },
        { id: "t3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "t-call", text: "ok" },
      ],
    },
    {
      classId: "settled_approval",
      foldCategory: "settled_approval",
      items: [
        { id: "p1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Patrol prompt", source: { kind: "patrol", title: "Nightly sync" }, injected: { kind: "followup", state: "daily", title: "Nightly sync", line: "Nightly sync" } },
        { id: "p2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "p-call", tool_name: "mcp__persona__ask_user", tool_input: { questions: [{ question: "Proceed?" }] } },
        { id: "p3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "p-call", text: "Yes" },
      ],
    },
    {
      classId: "extension_info",
      foldCategory: "extension",
      items: [
        { id: "e1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Calendar synced", injected: { kind: "extension_event", state: "info", line: "Calendar synced" } },
        { id: "e2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "text", text: "Noted.", narration: true },
      ],
    },
    {
      classId: "task_done_notice",
      foldCategory: "notice",
      items: [
        { id: "n1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Weekly backup finished", injected: { kind: "task_notice", state: "done", title: "Weekly backup", line: "Weekly backup finished" } },
        { id: "n2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "text", text: "Logged.", narration: true },
      ],
    },
    {
      classId: "task_done_notice",
      foldCategory: "notice",
      items: [
        { id: "r1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Thumbs up", source: { kind: "reaction", reaction_id: "rx-1" } },
        { id: "r2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "rx-call", tool_name: "mcp__persona__message_react", tool_input: {} },
        { id: "r3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "rx-call", text: '{"disposition":"silent","reaction_id":"rx-1"}' },
      ],
    },
  ];
  const allTranscriptClasses = [...new Set(roundByClass.map((entry) => entry.classId))];

  it.each(roundByClass)("keeps $classId ($foldCategory) on the timeline when excluded from foldClasses and folds it when included", ({ classId, foldCategory, items }) => {
    const withoutClass = new Set(allTranscriptClasses.filter((id) => id !== classId));
    const outsideResult = projectChatLines(items, { ...DEFAULT, foldClasses: withoutClass });
    expect(hidden(outsideResult.lines)).toEqual([]);
    expect(outsideResult.lines.some((line) => line.kind === "segment")).toBe(true);

    const insideResult = projectChatLines(items, { ...DEFAULT, background: false, foldClasses: new Set([classId]) });
    expect(insideResult.lines).toHaveLength(1);
    expect(insideResult.lines[0]).toMatchObject({ kind: "supervision", foldCategory });
    expect(insideResult.inlineBackgroundFold).toBe(true);
  });

  it("keeps every round unfolded and disables inlineBackgroundFold when foldClasses is empty", () => {
    for (const { items } of roundByClass) {
      const projected = projectChatLines(items, { ...DEFAULT, foldClasses: new Set() });
      expect(hidden(projected.lines)).toEqual([]);
      expect(projected.inlineBackgroundFold).toBe(false);
    }
  });

  it("keeps failures, pending decisions, and owner rounds outside even when their class is in foldClasses", () => {
    const allInside = new Set(allTranscriptClasses);
    for (const { items } of failed) {
      expect(hidden(projectChatLines(items, { ...DEFAULT, foldClasses: allInside }).lines)).toEqual([]);
    }
    expect(hidden(projectChatLines(openQuestion, { ...DEFAULT, foldClasses: allInside }).lines)).toEqual([]);
    expect(hidden(projectChatLines(reviewNeedsOwner, { ...DEFAULT, foldClasses: allInside }).lines)).toEqual([]);
    const ownerRound: Item[] = [
      { id: "u1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Summarize status", client_msg_id: "owner-1" },
      { id: "a2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "text", text: "All green." },
    ];
    expect(hidden(projectChatLines(ownerRound, { ...DEFAULT, foldClasses: allInside }).lines)).toEqual([]);
  });

  it("merges authoritative movable roundClasses, preserves identity when unchanged, and drops stale/locked verdicts", () => {
    const meta = (class_id: TimelineEntryMeta["class_id"], eligibility: TimelineEntryMeta["eligibility"] = "movable", through_seq = 3): TimelineEntryMeta => ({
      id: "transcript:round:u1#0", class_id, eligibility,
      ...(eligibility === "locked_outside" ? { lock_reason: "failure_or_alert" } : {}),
      anchor: { source_kind: "transcript", seq: 1, through_seq },
    } as TimelineEntryMeta);
    const first = mergeRoundClasses(new Map(), [meta("settled_approval")]);
    expect(roundClass(quietPatrol, first)).toBe("settled_approval");
    expect(mergeRoundClasses(first, [meta("settled_approval")])).toBe(first);
    expect(mergeRoundClasses(first, undefined)).toBe(first);
    const grew: Item[] = [...quietPatrol, { id: "x4#0", seq: 4, ts: "2026-12-21T08:04:00Z", role: "assistant", kind: "text", text: "more", narration: true }];
    expect(roundClass(grew, first)).toBeUndefined();
    expect(roundClass(quietPatrol, mergeRoundClasses(first, [meta("settled_approval", "locked_outside")]))).toBeUndefined();
    expect(roundClass(quietPatrol, mergeRoundClasses(first, [meta("protected")]))).toBeUndefined();
    expect(roundClass(quietPatrol, mergeRoundClasses(first, [meta("unknown")]))).toBeUndefined();
  });

  it.each([
    {
      name: "patrol task_review accepted",
      originClass: "patrol_followup",
      items: [
        { id: "tr1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Nightly check", source: { kind: "patrol", title: "Nightly sync" }, injected: { kind: "followup", state: "daily", title: "Nightly sync", line: "Nightly sync" } },
        { id: "tr2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "tr-call", tool_name: "mcp__persona__task_review", tool_input: { verdict: "accepted", note: "Verified." } },
        { id: "tr3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "tr-call", text: '{"ok":true}' },
      ] as Item[],
    },
    {
      name: "supervision task_review rework",
      originClass: "supervision",
      items: [
        { id: "sr1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Supervise task", source: { kind: "supervision" }, injected: { kind: "system", state: "supervise", line: "Supervision" } },
        { id: "sr2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "sr-call", tool_name: "mcp__persona__task_review", tool_input: { verdict: "rework" } },
        { id: "sr3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "sr-call", text: '{"background":true}' },
      ] as Item[],
    },
    {
      name: "relay ask_escalate internal",
      originClass: "conversation_relay",
      items: [
        { id: "ae1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Escalate internally", source: { kind: "conversation", title: "Release desk" } },
        { id: "ae2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "ae-call", tool_name: "mcp__persona__ask_escalate", tool_input: { todo_id: "t1", reason: "needs a rung up" } },
        { id: "ae3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "ae-call", text: '{"background":true,"message":"1 card went one level up"}' },
      ] as Item[],
    },
  ])("classifies $name as settled_approval across origin class settings with or without hub metadata", ({ originClass, items }) => {
    const hubMeta = mergeRoundClasses(new Map(), [{
      id: `transcript:round:${items[0].id}`,
      class_id: "settled_approval",
      eligibility: "movable",
      anchor: { source_kind: "transcript", seq: items[0].seq, through_seq: items[items.length - 1].seq },
    } as TimelineEntryMeta]);

    for (const roundClasses of [hubMeta, undefined]) {
      // settled_approval outside, origin class inside -> stays outside on the timeline.
      const keptOut = projectChatLines(items, { ...DEFAULT, roundClasses, foldClasses: new Set([originClass]) });
      expect(hidden(keptOut.lines)).toEqual([]);

      // settled_approval inside, origin class outside -> folds as settled_approval.
      const folded = projectChatLines(items, { ...DEFAULT, roundClasses, foldClasses: new Set(["settled_approval"]) });
      expect(folded.lines).toHaveLength(1);
      expect(folded.lines[0]).toMatchObject({ kind: "supervision", foldCategory: "settled_approval" });
    }
  });

  it("prefers hub authoritative roundClasses over local source heuristics when present", () => {
    const hubClasses = mergeRoundClasses(new Map(), [{
      id: `transcript:round:${quietPatrol[0].id}`,
      class_id: "settled_approval",
      eligibility: "movable",
      anchor: { source_kind: "transcript", seq: quietPatrol[0].seq, through_seq: quietPatrol[quietPatrol.length - 1].seq },
    } as TimelineEntryMeta]);
    // Local heuristic sees patrol_followup, but hub says settled_approval: patrol_followup=inside must not fold it.
    expect(hidden(projectChatLines(quietPatrol, { ...DEFAULT, roundClasses: hubClasses, foldClasses: new Set(["patrol_followup"]) }).lines)).toEqual([]);
    // settled_approval=inside folds it under hub's authoritative class.
    const folded = projectChatLines(quietPatrol, { ...DEFAULT, roundClasses: hubClasses, foldClasses: new Set(["settled_approval"]) });
    expect(folded.lines).toHaveLength(1);
    expect(folded.lines[0]).toMatchObject({ kind: "supervision", foldCategory: "settled_approval" });
  });

  it("keeps a task_plan-only patrol round in patrol_followup (not settled_approval) without hub metadata", () => {
    const patrolTaskPlan: Item[] = [
      { id: "tp1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Plan nightly job", source: { kind: "patrol", title: "Nightly plan" }, injected: { kind: "followup", state: "daily", title: "Nightly plan", line: "Nightly plan" } },
      { id: "tp2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "tp-call", tool_name: "mcp__persona__task_plan", tool_input: { tasks: [{ title: "Run backup" }] } },
      { id: "tp3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "tp-call", text: '{"plan_id":"plan-started-1","state":"started"}' },
    ];
    // patrol_followup=outside + settled_approval=inside -> stays outside on the timeline.
    expect(hidden(projectChatLines(patrolTaskPlan, { ...DEFAULT, foldClasses: new Set(["settled_approval"]) }).lines)).toEqual([]);

    // patrol_followup=inside + settled_approval=outside -> folds under patrol_followup.
    const folded = projectChatLines(patrolTaskPlan, { ...DEFAULT, foldClasses: new Set(["patrol_followup"]) });
    expect(folded.lines).toHaveLength(1);
    expect(folded.lines[0]).toMatchObject({ kind: "supervision", foldCategory: "patrol" });
  });

  it("keeps task_review with missing, empty, or unknown verdict fail-visible without hub metadata while folding accepted", () => {
    const reviewWith = (tool_input: Record<string, unknown>): Item[] => [
      { id: "rv1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Review task", source: { kind: "patrol", title: "Nightly review" }, injected: { kind: "followup", state: "daily", title: "Nightly review", line: "Nightly review" } },
      { id: "rv2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "rv-call", tool_name: "mcp__persona__task_review", tool_input },
      { id: "rv3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "rv-call", text: '{"ok":true}' },
    ];
    const allInside = new Set(allTranscriptClasses);
    for (const badInput of [{}, { verdict: "" }, { verdict: "future_verdict" }]) {
      expect(hidden(projectChatLines(reviewWith(badInput), { ...DEFAULT, foldClasses: allInside }).lines)).toEqual([]);
    }
    const accepted = projectChatLines(reviewWith({ verdict: "accepted" }), { ...DEFAULT, foldClasses: new Set(["settled_approval"]) });
    expect(accepted.lines).toHaveLength(1);
    expect(accepted.lines[0]).toMatchObject({ kind: "supervision", foldCategory: "settled_approval" });
  });
});
