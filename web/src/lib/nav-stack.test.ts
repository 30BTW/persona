// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { openOverlay } from "./back-close";
import { clearAtQuery } from "./chat-scroll-fsm";
import {
  goBack,
  goForward,
  jumpToNavEntry,
  navHistorySnapshot,
  navKindForPath,
  reloadNavHistoryFromStorage,
  resetNavHistory,
  setCurrentNavTitle,
  subscribeNavHistory,
  NAV_STACK_LIMIT,
  NAV_STATE_KEY,
  NAV_STORAGE_KEY,
} from "./nav-stack";
import { navigate, replaceReturnedEntry, syncRouteAfterReplace, takeReturn } from "./router";

const pop = (move: () => void) =>
  new Promise<void>((resolve) => {
    addEventListener("popstate", () => resolve(), { once: true });
    move();
  });

beforeEach(() => {
  resetNavHistory();
  history.replaceState(null, "", "/");
});

afterEach(() => {
  vi.restoreAllMocks();
  resetNavHistory();
  history.replaceState(null, "", "/");
});

describe("the bounded in-app page history", () => {
  it("records each pushed page with its title and kind, and keeps the cursor in history.state and sessionStorage", () => {
    navigate("/overview");
    setCurrentNavTitle("总览");
    navigate("/inbox");
    setCurrentNavTitle("收件箱");
    const snap = navHistorySnapshot();
    expect(snap.entries.map(({ path, title, kind }) => ({ path, title, kind }))).toEqual([
      { path: "/", title: "", kind: "chat" },
      { path: "/overview", title: "总览", kind: "page" },
      { path: "/inbox", title: "收件箱", kind: "page" },
    ]);
    expect(snap.current).toBe(snap.entries[2]!.idx);
    expect(snap.canGoBack).toBe(true);
    expect(snap.canGoForward).toBe(false);
    expect(snap.back?.path).toBe("/overview");
    expect((history.state as Record<string, unknown>)[NAV_STATE_KEY]).toEqual({ idx: snap.current, pos: expect.any(Number) });
    const stored = JSON.parse(sessionStorage.getItem(NAV_STORAGE_KEY)!) as { entries: { path: string }[]; cursor: number };
    expect(stored.entries.map((entry) => entry.path)).toEqual(["/", "/overview", "/inbox"]);
    expect(stored.cursor).toBe(snap.current);
  });

  it("moves by the exact browser steps for Back, Forward and a jump, and never leaves the first page", async () => {
    navigate("/overview");
    navigate("/inbox");
    navigate("/settings");
    const snap = navHistorySnapshot();
    const go = vi.spyOn(history, "go");
    expect(goBack()).toBe(true);
    expect(go).toHaveBeenLastCalledWith(-1);
    expect(jumpToNavEntry(snap.entries[0]!.idx)).toBe(true);
    expect(go).toHaveBeenLastCalledWith(-3);
    expect(jumpToNavEntry(snap.current)).toBe(false);
    go.mockRestore();

    await pop(() => history.go(-1));
    expect(location.pathname).toBe("/inbox");
    const forward = vi.spyOn(history, "go");
    expect(goForward()).toBe(true);
    expect(forward).toHaveBeenLastCalledWith(1);
    forward.mockRestore();

    resetNavHistory();
    const only = navHistorySnapshot();
    expect(only.entries).toHaveLength(1);
    expect(only.canGoBack).toBe(false);
    expect(only.canGoForward).toBe(false);
    const none = vi.spyOn(history, "go");
    expect(goBack()).toBe(false);
    expect(goForward()).toBe(false);
    expect(none).not.toHaveBeenCalled();
  });

  it("syncs the cursor from history.state on browser Back and Forward, and takeReturn still sees the return", async () => {
    navigate("/overview");
    setCurrentNavTitle("总览");
    navigate("/inbox");
    setCurrentNavTitle("收件箱");
    const entries = navHistorySnapshot().entries;

    await pop(() => history.back());
    expect(location.pathname).toBe("/overview");
    expect(navHistorySnapshot().current).toBe(entries[1]!.idx);
    expect(navHistorySnapshot().back?.path).toBe("/");
    expect(navHistorySnapshot().forward?.path).toBe("/inbox");
    expect(takeReturn()).toBe(true);
    expect(takeReturn()).toBe(false);

    await pop(() => history.forward());
    expect(location.pathname).toBe("/inbox");
    expect(navHistorySnapshot().current).toBe(entries[2]!.idx);
    expect(navHistorySnapshot().canGoForward).toBe(false);
  });

  it("replaces the current entry in place and keeps ?at= consumption and filters out of the stack", () => {
    navigate("/persona/c1?at=i1");
    setCurrentNavTitle("Persona");
    const before = navHistorySnapshot();
    expect(before.entries).toHaveLength(2);

    expect(clearAtQuery(undefined, undefined, syncRouteAfterReplace)).toBe(true);
    const after = navHistorySnapshot();
    expect(after.entries).toHaveLength(before.entries.length);
    expect(after.current).toBe(before.current);
    expect(after.entries[after.entries.findIndex((entry) => entry.idx === after.current)]?.path).toBe("/persona/c1");
    expect(after.entries[after.entries.findIndex((entry) => entry.idx === after.current)]?.title).toBe("Persona");

    navigate("/persona/c1?at=i2", true);
    navigate("/settings", true);
    setCurrentNavTitle("设置");
    const replaced = navHistorySnapshot();
    expect(replaced.entries).toHaveLength(before.entries.length);
    expect(replaced.entries[replaced.entries.findIndex((entry) => entry.idx === replaced.current)]?.path).toBe("/settings");
    expect(replaced.entries[replaced.entries.findIndex((entry) => entry.idx === replaced.current)]?.title).toBe("设置");
  });

  it("keeps at most 80 entries, drops the oldest, and stops Back at the oldest kept entry", async () => {
    for (let i = 0; i < NAV_STACK_LIMIT + 5; i += 1) navigate(`/p-${i}`);
    const snap = navHistorySnapshot();
    expect(snap.entries).toHaveLength(NAV_STACK_LIMIT);
    expect(snap.entries[0]!.path).toBe("/p-5");
    expect(snap.entries.at(-1)!.path).toBe(`/p-${NAV_STACK_LIMIT + 4}`);
    expect(snap.canGoBack).toBe(true);

    const go = vi.spyOn(history, "go");
    expect(jumpToNavEntry(snap.entries[0]!.idx)).toBe(true);
    expect(go).toHaveBeenLastCalledWith(-(NAV_STACK_LIMIT - 1));
    go.mockRestore();

    await pop(() => history.go(-(NAV_STACK_LIMIT - 1)));
    expect(location.pathname).toBe("/p-5");
    const oldest = navHistorySnapshot();
    expect(oldest.current).toBe(oldest.entries[0]!.idx);
    expect(oldest.canGoBack).toBe(false);
    const goAgain = vi.spyOn(history, "go");
    expect(goBack()).toBe(false);
    expect(goAgain).not.toHaveBeenCalled();
  });

  it("restores the stack from sessionStorage after a reload on a visited page", () => {
    navigate("/overview");
    setCurrentNavTitle("总览");
    navigate("/inbox");
    setCurrentNavTitle("收件箱");
    const before = navHistorySnapshot();
    reloadNavHistoryFromStorage();
    const after = navHistorySnapshot();
    expect(after.entries.map((entry) => entry.path)).toEqual(before.entries.map((entry) => entry.path));
    expect(after.entries.map((entry) => entry.title)).toEqual(["", "总览", "收件箱"]);
    expect(after.current).toBe(before.current);
    expect(after.canGoBack).toBe(true);
  });

  it("keeps replaceReturnedEntry in place and preserves the cursor on the returned entry", async () => {
    navigate("/s/m1/a1");
    setCurrentNavTitle("Agent");
    navigate("/settings");
    setCurrentNavTitle("设置");
    await pop(() => history.back());
    expect(location.pathname).toBe("/s/m1/a1");
    const before = navHistorySnapshot();
    replaceReturnedEntry("/t/m1/w1/slot/a1", history.state);
    const after = navHistorySnapshot();
    expect(location.pathname).toBe("/t/m1/w1/slot/a1");
    expect(after.entries).toHaveLength(before.entries.length);
    expect(after.current).toBe(before.current);
    expect(after.entries[after.entries.findIndex((entry) => entry.idx === after.current)]?.path).toBe("/t/m1/w1/slot/a1");
    expect((history.state as Record<string, unknown>)[NAV_STATE_KEY]).toBeTruthy();
    expect(takeReturn()).toBe(true);
  });

  it("stays aligned when navigating out of an open overlay and replaces its entry", () => {
    navigate("/overview");
    setCurrentNavTitle("总览");
    const baseLength = history.length;
    const close = openOverlay(vi.fn());
    expect(history.length).toBe(baseLength + 1);
    navigate("/inbox");
    setCurrentNavTitle("收件箱");
    close();
    expect(history.length).toBe(baseLength + 1);
    const snap = navHistorySnapshot();
    expect(snap.entries.map((entry) => entry.path)).toEqual(["/", "/overview", "/inbox"]);
    expect(snap.current).toBe(snap.entries[2]!.idx);
    expect(snap.canGoBack).toBe(true);
  });

  it("notifies subscribers and classifies page families", () => {
    const listener = vi.fn();
    const off = subscribeNavHistory(listener);
    try {
      navigate("/settings");
      setCurrentNavTitle("设置");
      expect(listener).toHaveBeenCalled();
    } finally {
      off();
    }
    expect(navKindForPath("/")).toBe("chat");
    expect(navKindForPath("/persona/c1")).toBe("chat");
    expect(navKindForPath("/s/m1/a1")).toBe("chat");
    expect(navKindForPath("/a/agent-1")).toBe("agent");
    expect(navKindForPath("/settings?tab=models")).toBe("settings");
    expect(navKindForPath("/terminal/m1/pane%3Aw1")).toBe("terminal");
    expect(navKindForPath("/extension/demo/page")).toBe("extension");
    expect(navKindForPath("/inbox")).toBe("page");
  });
});
