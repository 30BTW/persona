/// <reference types="node" />
import { readFileSync } from "node:fs";
import { describe, expect, it, vi } from "vitest";
import {
  applyPwaBadge,
  clearPwaBadge,
  computePwaBadge,
  isEligibleUnreadForPwaBadge,
  samePwaBadgeState,
  type BadgingNavigator,
} from "./pwa-badge";
import type { AgentMutes } from "./agent-groups";
import type { NotifyPrefs } from "./notify";
import type { AgentState, Session } from "./types";

const NO_MUTES: AgentMutes = { spaces: [], sessions: [], allowed: [] };
const DEFAULT_PREFS: NotifyPrefs = { input: true, done: "long" };

const session = (id: string, state: AgentState, extra: Partial<Session> = {}): Session => ({
  machine_id: "m",
  session_id: id,
  title: id,
  cwd: "/p",
  status: state,
  state,
  last_text: `${id} output`,
  ...extra,
});

describe("computePwaBadge truth table (#49156)", () => {
  it.each([
    { label: "0 needs, 0 unread -> clear", needs: 0, unread: 0, expected: { kind: "clear" } },
    { label: "0 needs, 1 unread -> dot", needs: 0, unread: 1, expected: { kind: "dot" } },
    { label: "0 needs, 3 unread -> dot", needs: 0, unread: 3, expected: { kind: "dot" } },
    { label: "2 needs, 0 unread -> count(2)", needs: 2, unread: 0, expected: { kind: "count", count: 2 } },
    { label: "2 needs, 3 unread -> count(2) without inflating", needs: 2, unread: 3, expected: { kind: "count", count: 2 } },
  ])("$label", ({ needs, unread, expected }) => {
    const sessions = Array.from({ length: unread }, (_, i) => session(`u${i + 1}`, "unread"));
    expect(computePwaBadge({ needs, sessions, mutes: NO_MUTES, prefs: DEFAULT_PREFS })).toEqual(expected);
  });

  it("normalizes non-finite, negative, and fractional needs counts safely", () => {
    const unread = [session("u1", "unread")];
    expect(computePwaBadge({ needs: Number.NaN, sessions: unread, mutes: NO_MUTES })).toEqual({ kind: "dot" });
    expect(computePwaBadge({ needs: -3, sessions: [], mutes: NO_MUTES })).toEqual({ kind: "clear" });
    expect(computePwaBadge({ needs: 2.8, sessions: unread, mutes: NO_MUTES })).toEqual({ kind: "count", count: 2 });
    expect(computePwaBadge({ needs: 0.4, sessions: unread, mutes: NO_MUTES })).toEqual({ kind: "dot" });
  });
});

describe("isEligibleUnreadForPwaBadge filtering", () => {
  it("excludes explicitly muted sessions and muted spaces while respecting explicit allowlist overrides", () => {
    const mutes: AgentMutes = {
      spaces: ["m/work"],
      sessions: ["m/s-muted"],
      allowed: ["m/s-allowed"],
    };
    const mutedDirect = session("s-muted", "unread");
    const mutedSpace = session("s-space", "unread", { space_name: "work" });
    const allowedInMutedSpace = session("s-allowed", "unread", { space_name: "work" });
    const normal = session("s-ok", "unread", { space_name: "other" });

    expect(isEligibleUnreadForPwaBadge(mutedDirect, { mutes })).toBe(false);
    expect(isEligibleUnreadForPwaBadge(mutedSpace, { mutes })).toBe(false);
    expect(isEligibleUnreadForPwaBadge(allowedInMutedSpace, { mutes })).toBe(true);
    expect(isEligibleUnreadForPwaBadge(normal, { mutes })).toBe(true);
    expect(computePwaBadge({ needs: 0, sessions: [mutedDirect, mutedSpace], mutes })).toEqual({ kind: "clear" });
  });

  it("excludes sessions whose manager is muted in device prefs", () => {
    const prefs: NotifyPrefs = { input: true, done: "off", muted_managers: ["work"] };
    const workSession = session("a", "unread", { manager: "work" });
    const defaultSession = session("b", "unread");
    expect(isEligibleUnreadForPwaBadge(workSession, { mutes: NO_MUTES, prefs, defaultManager: "home" })).toBe(false);
    expect(isEligibleUnreadForPwaBadge(defaultSession, { mutes: NO_MUTES, prefs, defaultManager: "work" })).toBe(false);
    expect(isEligibleUnreadForPwaBadge(defaultSession, { mutes: NO_MUTES, prefs, defaultManager: "home" })).toBe(true);
  });

  it("excludes quiet, hidden, snoozed, locallySeen, and folded quiet-unread sessions", () => {
    const now = Date.parse("2026-12-30T10:00:00Z");
    expect(isEligibleUnreadForPwaBadge(session("q", "unread", { quiet: true }), { mutes: NO_MUTES })).toBe(false);
    expect(isEligibleUnreadForPwaBadge(session("h1", "unread", { hidden_by_directory: true }), { mutes: NO_MUTES })).toBe(false);
    expect(isEligibleUnreadForPwaBadge(session("h2", "unread", { session_hidden: true }), { mutes: NO_MUTES })).toBe(false);
    expect(isEligibleUnreadForPwaBadge(session("h3", "unread", { hidden_in_agents: true }), { mutes: NO_MUTES })).toBe(false);
    expect(
      isEligibleUnreadForPwaBadge(session("sn", "unread", { snoozed_until: "2026-12-30T11:00:00Z" }), { mutes: NO_MUTES, nowMs: now }),
    ).toBe(false);
    expect(
      isEligibleUnreadForPwaBadge(session("sn-past", "unread", { snoozed_until: "2026-12-30T09:00:00Z" }), { mutes: NO_MUTES, nowMs: now }),
    ).toBe(true);
    expect(
      isEligibleUnreadForPwaBadge(
        session("seen", "unread", {
          locallySeen: true,
          view: { phase: "done", reason: { kind: "unseen" }, counted: false } as Session["view"],
        }),
        { mutes: NO_MUTES },
      ),
    ).toBe(false);
    expect(
      isEligibleUnreadForPwaBadge(session("bg", "unread", { agent_introduced: true }), { mutes: NO_MUTES, hideQuietUnread: true }),
    ).toBe(false);
    expect(
      isEligibleUnreadForPwaBadge(session("bg", "unread", { agent_introduced: true }), { mutes: NO_MUTES, hideQuietUnread: false }),
    ).toBe(true);
  });

  it("excludes the currently viewed session only while the window is focused and visible", () => {
    const s = session("a", "unread");
    expect(isEligibleUnreadForPwaBadge(s, { mutes: NO_MUTES, viewing: { key: "m/a", focused: true } })).toBe(false);
    expect(isEligibleUnreadForPwaBadge(s, { mutes: NO_MUTES, viewing: { key: "m/a", focused: false } })).toBe(true);
    expect(isEligibleUnreadForPwaBadge(s, { mutes: NO_MUTES, viewing: { key: "m/other", focused: true } })).toBe(true);
  });

  it("never counts non-unread states (working, idle, needs_you, offline) as an unread dot", () => {
    const rows = [session("a", "working"), session("b", "idle"), session("c", "needs_you"), session("d", "offline")];
    expect(computePwaBadge({ needs: 0, sessions: rows, mutes: NO_MUTES })).toEqual({ kind: "clear" });
  });
});

describe("applyPwaBadge & clearPwaBadge", () => {
  it("dispatches count, argument-free dot, and clear with proper Navigator receiver binding", () => {
    const calls: Array<{ method: string; args: unknown[] }> = [];
    const nav: BadgingNavigator = {
      setAppBadge(this: unknown, ...args: unknown[]) {
        expect(this).toBe(nav);
        calls.push({ method: "setAppBadge", args });
        return Promise.resolve();
      },
      clearAppBadge(this: unknown) {
        expect(this).toBe(nav);
        calls.push({ method: "clearAppBadge", args: [] });
        return Promise.resolve();
      },
    };
    expect(applyPwaBadge({ kind: "count", count: 3 }, nav, {})).toBe(true);
    expect(applyPwaBadge({ kind: "dot" }, nav, {})).toBe(true);
    expect(applyPwaBadge({ kind: "clear" }, nav, {})).toBe(true);
    expect(clearPwaBadge(nav, {})).toBe(true);
    expect(calls).toEqual([
      { method: "setAppBadge", args: [3] },
      { method: "setAppBadge", args: [] },
      { method: "clearAppBadge", args: [] },
      { method: "clearAppBadge", args: [] },
    ]);
  });

  it("skips Badging API when Electron desktop bridge is present", () => {
    const nav: BadgingNavigator = { setAppBadge: vi.fn(), clearAppBadge: vi.fn() };
    const win = { personaDesktop: { setBadge: vi.fn() } };
    expect(applyPwaBadge({ kind: "count", count: 2 }, nav, win)).toBe(false);
    expect(applyPwaBadge({ kind: "dot" }, nav, win)).toBe(false);
    expect(clearPwaBadge(nav, win)).toBe(false);
    expect(nav.setAppBadge).not.toHaveBeenCalled();
    expect(nav.clearAppBadge).not.toHaveBeenCalled();
  });

  it("falls back safely when Badging API is missing, throws synchronously, or returns a rejected Promise", async () => {
    expect(applyPwaBadge({ kind: "dot" }, undefined, {})).toBe(false);
    expect(applyPwaBadge({ kind: "dot" }, {}, {})).toBe(false);
    expect(clearPwaBadge({}, {})).toBe(false);

    const throwingNav: BadgingNavigator = {
      setAppBadge: () => { throw new Error("blocked"); },
      clearAppBadge: () => { throw new Error("blocked"); },
    };
    expect(applyPwaBadge({ kind: "count", count: 1 }, throwingNav, {})).toBe(false);
    expect(clearPwaBadge(throwingNav, {})).toBe(false);

    const rejectingNav: BadgingNavigator = {
      setAppBadge: () => Promise.reject(new DOMException("NotAllowedError")),
      clearAppBadge: () => Promise.reject(new DOMException("NotAllowedError")),
    };
    expect(applyPwaBadge({ kind: "dot" }, rejectingNav, {})).toBe(true);
    expect(clearPwaBadge(rejectingNav, {})).toBe(true);
    // Flush microtasks to prove rejections are swallowed with no unhandledrejection.
    await Promise.resolve();
    await Promise.resolve();
  });

  it("compares badge states accurately for deduplication", () => {
    expect(samePwaBadgeState(undefined, { kind: "clear" })).toBe(false);
    expect(samePwaBadgeState({ kind: "clear" }, { kind: "clear" })).toBe(true);
    expect(samePwaBadgeState({ kind: "dot" }, { kind: "dot" })).toBe(true);
    expect(samePwaBadgeState({ kind: "dot" }, { kind: "clear" })).toBe(false);
    expect(samePwaBadgeState({ kind: "count", count: 2 }, { kind: "count", count: 2 })).toBe(true);
    expect(samePwaBadgeState({ kind: "count", count: 2 }, { kind: "count", count: 3 })).toBe(false);
  });

  it("stays out of the first-screen shell and the classic service worker", () => {
    const shell = readFileSync(new URL("./attention-signals.ts", import.meta.url), "utf8");
    const sw = readFileSync(new URL("../sw.ts", import.meta.url), "utf8");
    expect(shell).not.toMatch(/^import\s+(?!type\b)[^;]*from\s+["']\.\/pwa-badge["']/m);
    expect(sw).not.toContain("pwa-badge");
  });
});
