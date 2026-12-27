// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { filterCounts, matchesFilter } from "./agent-filter";
import { formatSnoozeWakeTime, isSessionSnoozed, snoozePresetUntil, toDateTimeLocalValue } from "./session-snooze";
import type { Session } from "./types";

function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    machine_id: "mac",
    session_id: "s1",
    title: "PR review",
    cwd: "/repo/app",
    status: "done",
    state: "unread",
    updated_at: "2026-12-27T08:00:00Z",
    started_by_persona: true,
    assistant: false,
    pending_interactions: 0,
    ...overrides,
  } as Session;
}

describe("session-snooze helpers", () => {
  it("detects active vs expired snooze deadlines", () => {
    const now = Date.parse("2026-12-27T10:00:00Z");
    expect(isSessionSnoozed(makeSession(), now)).toBe(false);
    expect(isSessionSnoozed(makeSession({ snoozed_until: "2026-12-27T12:00:00Z" }), now)).toBe(true);
    expect(isSessionSnoozed(makeSession({ snoozed_until: "2026-12-27T10:00:00Z" }), now)).toBe(false);
    expect(isSessionSnoozed(makeSession({ snoozed_until: "2026-12-27T09:59:59Z" }), now)).toBe(false);
  });

  it("computes quick presets strictly in the future", () => {
    const morning = new Date(2026, 11, 27, 10, 30, 0, 0);
    expect(Date.parse(snoozePresetUntil("2h", morning))).toBe(morning.getTime() + 2 * 3600 * 1000);
    const tonight = new Date(snoozePresetUntil("tonight", morning));
    expect(tonight.getHours()).toBe(20);
    expect(tonight.getDate()).toBe(27);
    const tomorrow = new Date(snoozePresetUntil("tomorrow_morning", morning));
    expect(tomorrow.getHours()).toBe(9);
    expect(tomorrow.getDate()).toBe(28);

    // Late evening falls forward by 2h instead of targeting past 20:00.
    const late = new Date(2026, 11, 27, 21, 0, 0, 0);
    expect(Date.parse(snoozePresetUntil("tonight", late))).toBe(late.getTime() + 2 * 3600 * 1000);
  });

  it("formats wake times and datetime-local values", () => {
    const now = new Date(2026, 11, 27, 10, 0, 0, 0);
    const laterToday = new Date(2026, 11, 27, 14, 30, 0, 0);
    expect(formatSnoozeWakeTime(laterToday.toISOString(), now, "en-US")).not.toBe("");
    expect(toDateTimeLocalValue(laterToday)).toBe("2026-12-27T14:30");
  });

  it("excludes actively snoozed sessions from sidebar unread/needs counts and filters", () => {
    const future = new Date(Date.now() + 2 * 3600 * 1000).toISOString();
    const snoozedUnread = makeSession({ session_id: "sn1", state: "unread", snoozed_until: future });
    const activeUnread = makeSession({ session_id: "ac1", state: "unread" });
    const mutes = { spaces: [], sessions: [] };

    const counts = filterCounts([snoozedUnread, activeUnread], mutes);
    expect(counts.unread).toBe(1);
    expect(matchesFilter(snoozedUnread, "unread", mutes)).toBe(false);
    expect(matchesFilter(activeUnread, "unread", mutes)).toBe(true);
    expect(matchesFilter(snoozedUnread, "all", mutes)).toBe(true);
  });
});
