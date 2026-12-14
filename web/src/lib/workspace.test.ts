// @vitest-environment jsdom
// The right-hand workspace's filing of panels under tabs (#30419, lib/workspace.ts).
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { closePanel, getPanel, getPanelHistory, openPanel, type Panel } from "./panel";
import { getState } from "./store";
import type { Session } from "./types";
import { chooseTab, closeTempTab, homeTab, pageOfRoute, resetWorkspace, watchWorkspace, WORKSPACE_LAB_KEY, workspaceOf } from "./workspace";

const page = { mid: "m1", sid: "s1" };
const files: Panel = { kind: "files", mid: "m1", sid: "s1", cwd: "/code" };
const git: Panel = { kind: "git", mid: "m1", sid: "s1", cwd: "/code" };
const terminal: Panel = { kind: "terminal", mid: "m1", sid: "s1" };
const screen: Panel = { kind: "screen", mid: "m1" };
const link: Panel = { kind: "link", url: "https://example.com/doc" };
const file: Panel = { kind: "file", mid: "m1", path: "/code/a.ts" };
const own = (tab: string): Panel | undefined => (tab === "files" ? files : tab === "terminal" ? terminal : tab === "screen" ? screen : undefined);

beforeEach(() => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  history.replaceState(null, "", "/s/m1/s1");
  Object.assign(getState(), { sessions: { m1: [{ machine_id: "m1", session_id: "s1", cwd: "/code" } as Session] } });
  closePanel();
  resetWorkspace();
  watchWorkspace();
});

afterEach(() => {
  closePanel();
  localStorage.removeItem(WORKSPACE_LAB_KEY);
  history.replaceState(null, "", "/");
});

describe("workspace", () => {
  it("is an Agent chat's page, a subagent link's parent", () => {
    expect(pageOfRoute({ name: "session", mid: "m1", sid: "s1" })).toEqual(page);
    expect(pageOfRoute({ name: "session", mid: "m1", sid: "s1@worker" })).toEqual(page);
    expect(pageOfRoute({ name: "tab", mid: "m1", space: "w1", slot: "w1:t1", sid: "s1" })).toEqual(page);
    expect(pageOfRoute({ name: "tab", mid: "m1", space: "w1", slot: "w1:t1" })).toBeNull();
    expect(pageOfRoute({ name: "persona" })).toBeNull();
  });

  it("files a panel opened from outside under its kind's tab", () => {
    expect(homeTab(page, files)).toBe("files");
    expect(homeTab(page, git)).toBe("files");
    expect(homeTab(page, terminal)).toBe("terminal");
    expect(homeTab(page, screen)).toBe("screen");
    expect(homeTab(page, { kind: "terminal", mid: "m1", sid: "other" })).toBe("temp");
    expect(homeTab(page, { kind: "screen", mid: "m2" })).toBe("temp");
    expect(homeTab(page, link)).toBe("temp");
    openPanel(files);
    expect(workspaceOf(page).active).toBe("files");
    openPanel(terminal, { push: false });
    expect(workspaceOf(page).active).toBe("terminal");
  });

  it("keeps one temporary tab, which the next one replaces", () => {
    openPanel(link);
    expect(workspaceOf(page)).toEqual({ active: "temp", temp: link });
    openPanel(file, { push: false });
    expect(workspaceOf(page)).toEqual({ active: "temp", temp: file });
  });

  it("keeps a panel drilled into in the tab it was opened from", () => {
    openPanel(files);
    openPanel(git, { push: true });
    expect(workspaceOf(page).active).toBe("files");
    openPanel(file, { push: true });
    expect(workspaceOf(page)).toEqual({ active: "files", temp: undefined });
  });

  it("puts each tab's panels and back stack back when it is chosen again", () => {
    openPanel(files);
    openPanel(file, { push: true });
    chooseTab(page, "terminal", terminal);
    expect(getPanel()).toEqual(terminal);
    expect(getPanelHistory()).toEqual([]);
    chooseTab(page, "files", files);
    expect(getPanel()).toEqual(file);
    expect(getPanelHistory()).toEqual([files]);
    expect(workspaceOf(page).active).toBe("files");
  });

  it("moves a terminal opened from inside another tab to its own tab", () => {
    const agent: Panel = { kind: "agent", mid: "m2", sid: "a1" };
    openPanel(agent);
    expect(workspaceOf(page).active).toBe("temp");
    openPanel(terminal, { push: true });
    expect(workspaceOf(page).active).toBe("terminal");
    expect(getPanelHistory()).toEqual([]);
    chooseTab(page, "temp");
    expect(getPanel()).toEqual(agent);
  });

  it("closes the temporary tab with the panel, and goes back to the last fixed tab when it is closed", () => {
    openPanel(files);
    openPanel(link, { push: false });
    closeTempTab(page, own);
    expect(getPanel()).toEqual(files);
    expect(workspaceOf(page)).toEqual({ active: "files", temp: undefined });
    openPanel(link, { push: false });
    closePanel();
    expect(workspaceOf(page)).toEqual({ active: "files", temp: undefined });
  });

  it("closes the panel when the temporary tab was all there was", () => {
    openPanel(link);
    closeTempTab(page, () => undefined);
    expect(getPanel()).toBeNull();
  });

  it("files nothing while the trial is off", () => {
    localStorage.removeItem(WORKSPACE_LAB_KEY);
    openPanel(link);
    expect(workspaceOf(page)).toEqual({ active: undefined, temp: undefined });
  });
});
