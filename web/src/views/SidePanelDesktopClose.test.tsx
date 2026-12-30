// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { handleDesktopCloseRequest } from "../lib/desktop-close";
import { getLayout, toggleMaximized } from "../lib/layout";
import { closePanel, getPanel, openPanel } from "../lib/panel";
import { navigate } from "../lib/router";
import { collectPanes, getSplitStageState, resetSplitStageForTests } from "../lib/split-stage";
import { getState } from "../lib/store";
import type { Session } from "../lib/types";
import { resetWorkspace, workspaceOf, WORKSPACE_LAB_KEY } from "../lib/workspace";
import { SidePanel } from "./shell/overlays/SidePanel";
import { SplitStage } from "./shell/overlays/SplitStage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  if (typeof globalThis.ResizeObserver === "undefined") {
    vi.stubGlobal("ResizeObserver", class {
      observe() {}
      unobserve() {}
      disconnect() {}
    });
  }
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  localStorage.removeItem(WORKSPACE_LAB_KEY);
  resetWorkspace();
  resetSplitStageForTests();
  getState().sessions = {};
  if (getLayout().maximized) act(() => toggleMaximized());
  act(() => closePanel());
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("SidePanel macOS Cmd+W close request handling", () => {
  it("closes an open right-hand side panel (file or subagent) first, then lets the next press close the window", () => {
    act(() => {
      root.render(
        <SidePanel
          deps={{
            narrow: false,
            room: 1200,
            renderPanel: (panel) => <div data-testid={`panel-${panel.kind}`}>{panel.kind}</div>,
          }}
        />,
      );
    });

    expect(handleDesktopCloseRequest()).toBe(false);

    act(() => openPanel({ kind: "file", mid: "m1", path: "/repo/a.ts" }, { push: false }));
    expect(getPanel()?.kind).toBe("file");

    let handled = false;
    act(() => {
      handled = handleDesktopCloseRequest();
    });
    expect(handled).toBe(true);
    expect(getPanel()).toBeNull();
    expect(handleDesktopCloseRequest()).toBe(false);

    act(() => openPanel({ kind: "subagent", mid: "m1", sid: "s1@worker" }, { push: false }));
    expect(getPanel()?.kind).toBe("subagent");
    act(() => {
      handled = handleDesktopCloseRequest();
    });
    expect(handled).toBe(true);
    expect(getPanel()).toBeNull();
    expect(handleDesktopCloseRequest()).toBe(false);
  });

  it("keeps the panel and window open when an unsaved editor cancels persona:escape-unsaved", () => {
    const cancelUnsaved = vi.fn((e: Event) => e.preventDefault());
    act(() => {
      root.render(
        <SidePanel
          deps={{
            narrow: false,
            room: 1200,
            renderPanel: () => (
              <div
                data-unsaved-edit=""
                ref={(el) => {
                  el?.addEventListener("persona:escape-unsaved", cancelUnsaved);
                }}
              >
                unsaved editor
              </div>
            ),
          }}
        />,
      );
    });

    act(() => openPanel({ kind: "file", mid: "m1", path: "/repo/edited.ts" }, { push: false }));
    let handled = false;
    act(() => {
      handled = handleDesktopCloseRequest();
    });
    expect(cancelUnsaved).toHaveBeenCalledTimes(1);
    expect(handled).toBe(true);
    expect(getPanel()?.kind).toBe("file");
  });

  it("does not silently close a panel hidden by maximized wide layout", () => {
    act(() => {
      root.render(
        <SidePanel
          deps={{
            narrow: false,
            room: 1200,
            renderPanel: (panel) => <div>{panel.kind}</div>,
          }}
        />,
      );
    });

    act(() => openPanel({ kind: "file", mid: "m1", path: "/repo/a.ts" }, { push: false }));
    act(() => toggleMaximized());
    expect(getLayout().maximized).toBe(true);

    let handled = true;
    act(() => {
      handled = handleDesktopCloseRequest();
    });
    expect(handled).toBe(false);
    expect(getPanel()?.kind).toBe("file");
  });

  it("ignores controlled preview instances so workbench previews never intercept window close", () => {
    const onClose = vi.fn();
    act(() => {
      root.render(
        <SidePanel
          deps={{
            panel: { kind: "file", mid: "m1", path: "/repo/preview.ts" },
            narrow: false,
            room: 1200,
            closePanel: onClose,
            renderPanel: () => <div>preview</div>,
          }}
        />,
      );
    });

    expect(handleDesktopCloseRequest()).toBe(false);
    expect(onClose).not.toHaveBeenCalled();
  });

  it("closes an active workspace temporary tab before closing the side panel", () => {
    localStorage.setItem(WORKSPACE_LAB_KEY, "1");
    resetWorkspace();
    history.replaceState(null, "", "/s/m1/s1");
    getState().sessions.m1 = [{
      machine_id: "m1",
      session_id: "s1",
      cwd: "/repo",
      status: "idle",
      title: "Main agent",
    } as Session];

    act(() => {
      root.render(
        <SidePanel
          deps={{
            narrow: false,
            room: 1200,
            renderPanel: (panel) => <div>{panel.kind}</div>,
          }}
        />,
      );
    });

    // Open fixed Files tab, then open a temporary File preview tab.
    act(() => openPanel({ kind: "files", mid: "m1", sid: "s1", cwd: "/repo" }, { push: false }));
    act(() => openPanel({ kind: "file", mid: "m1", path: "/repo/a.ts" }, { push: false }));
    expect(getPanel()?.kind).toBe("file");

    // First Cmd+W closes the temporary tab and returns to the fixed Files tab.
    let handled = false;
    act(() => {
      handled = handleDesktopCloseRequest();
    });
    expect(handled).toBe(true);
    expect(getPanel()?.kind).toBe("files");

    // Second Cmd+W closes the side panel itself.
    act(() => {
      handled = handleDesktopCloseRequest();
    });
    expect(handled).toBe(true);
    expect(getPanel()).toBeNull();

    // Third Cmd+W falls through to close the window.
    expect(handleDesktopCloseRequest()).toBe(false);
  });

  it("closes an ownerless link panel on Cmd+W after navigating to an Agent chat with no active workspace tab", () => {
    localStorage.setItem(WORKSPACE_LAB_KEY, "1");
    resetWorkspace();
    navigate({ name: "session", mid: "m1", sid: "s1" });
    getState().sessions.m1 = [
      { machine_id: "m1", session_id: "s1", cwd: "/repo", status: "idle", title: "Agent A" } as Session,
      { machine_id: "m1", session_id: "s2", cwd: "/repo", status: "idle", title: "Agent B" } as Session,
    ];

    act(() => {
      root.render(
        <SidePanel
          deps={{
            narrow: false,
            room: 1200,
            renderPanel: (panel) => <div>{panel.kind}</div>,
          }}
        />,
      );
    });

    // Open an ownerless link panel on Agent A, then navigate to Agent B which has no stored panel.
    act(() => openPanel({ kind: "link", url: "https://example.com" }, { push: false }));
    expect(workspaceOf({ mid: "m1", sid: "s1" }).active).toBe("temp");

    act(() => navigate({ name: "session", mid: "m1", sid: "s2" }));
    expect(getPanel()?.kind).toBe("link");
    expect(workspaceOf({ mid: "m1", sid: "s2" }).active).toBeUndefined();

    // First Cmd+W must close the visible link panel instead of swallowing the shortcut.
    let handled = false;
    act(() => {
      handled = handleDesktopCloseRequest();
    });
    expect(handled).toBe(true);
    expect(getPanel()).toBeNull();

    // Next Cmd+W falls through to close the window.
    expect(handleDesktopCloseRequest()).toBe(false);
  });

  it("closes SidePanel before SplitStage panes, and closes focused SplitStage pane until one remains", () => {
    resetSplitStageForTests();
    expect(collectPanes(getSplitStageState().layout).length).toBe(2);

    act(() => {
      root.render(
        <>
          <SplitStage onToggleSidebar={() => {}} />
          <SidePanel
            deps={{
              narrow: false,
              room: 1200,
              renderPanel: (panel) => <div>{panel.kind}</div>,
            }}
          />
        </>,
      );
    });

    // With both SidePanel and 2 SplitStage panes open, SidePanel closes first.
    act(() => openPanel({ kind: "file", mid: "m1", path: "/repo/a.ts" }, { push: false }));
    let handled = false;
    act(() => {
      handled = handleDesktopCloseRequest();
    });
    expect(handled).toBe(true);
    expect(getPanel()).toBeNull();
    expect(collectPanes(getSplitStageState().layout).length).toBe(2);

    // Next Cmd+W closes one SplitStage pane.
    act(() => {
      handled = handleDesktopCloseRequest();
    });
    expect(handled).toBe(true);
    expect(collectPanes(getSplitStageState().layout).length).toBe(1);

    // With only one pane left and no SidePanel, Cmd+W lets desktop close the window.
    expect(handleDesktopCloseRequest()).toBe(false);
  });
});
