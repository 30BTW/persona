import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import type { TimelineEntryMeta } from "./assistant-timeline-wire";
import { mergeRoundLocks } from "./background-fold";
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
