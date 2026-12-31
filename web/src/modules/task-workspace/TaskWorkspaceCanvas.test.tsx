// @vitest-environment jsdom
// Single-row h-14 canvas header, Display Options popover persistence, and non-clipping CSS guards (#51271).
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as placements from "../../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../../lib/ui-placements-wire";
import { TaskWorkspaceCanvas } from "./TaskWorkspaceCanvas";
import { KANBAN_NESTING_MODE_STORAGE_KEY } from "./TaskWorkspaceDirectionKanban";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const OVERVIEW_MODE_STORAGE_KEY = "persona.task-workspace.overview-mode";

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function makeBoardWithEmptyDirection() {
  return {
    status_groups: [],
    direction_groups: [
      {
        direction_id: "dir_active",
        label: "Active Track",
        counts: { open: 1, done: 0, needs_you: 0, working: 1 },
        entries: [{ todo_id: "todo_1" }],
      },
      {
        direction_id: "dir_empty",
        label: "Empty Backlog",
        counts: { open: 0, done: 0, needs_you: 0, working: 0 },
        entries: [],
      },
    ],
    project_groups: [],
    pending_decisions: [],
    counts: {
      needs_you: 0,
      can_wait: 0,
      in_progress: 1,
      pending_review: 0,
      waiting: 0,
      todo: 0,
      someday: 0,
      done: 0,
      cancelled: 0,
      open_total: 1,
    },
  } as never;
}

describe("TaskWorkspaceCanvas single h-14 header & Display Options popover", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    localStorage.clear();
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
  });

  function renderCanvas(overrides: Partial<Parameters<typeof TaskWorkspaceCanvas>[0]> = {}) {
    const noop = vi.fn();
    act(() => {
      root.render(
        <TaskWorkspaceCanvas
          manager="team-mgr"
          owner="owner"
          canWrite={true}
          loading={false}
          board={makeBoardWithEmptyDirection()}
          directionHistory={null}
          onShowDirectionHistory={noop}
          activeTab="overview"
          onSelectTab={noop}
          directionFilter=""
          onSelectDirection={noop}
          scopedTaskIds={null}
          scopedConflicts={[]}
          conflictsLoading={false}
          conflictsError={null}
          pendingDecisionCount={0}
          mergeTrainCount={0}
          refreshTick={0}
          openTaskById={
            new Map([
              [
                "todo_1",
                {
                  id: "todo_1",
                  title: "Ship release",
                  bucket: "in_progress",
                  directionId: "dir_active",
                  directionLabel: "Active Track",
                } as never,
              ],
            ])
          }
          taskById={new Map()}
          hydratedTitles={{}}
          directionByTask={new Map([["todo_1", { id: "dir_active", label: "Active Track" }]])}
          directionOptions={[
            { id: "dir_active", label: "Active Track", count: 1 },
            { id: "dir_empty", label: "Empty Backlog", count: 0 },
          ]}
          workspaceTaskOptions={[]}
          resolveTitle={(id) => id}
          onSelectTask={noop}
          onRefresh={noop}
          onRefreshConflicts={noop}
          onDecisionCountChange={noop}
          onMergeTrainCountChange={noop}
          {...overrides}
        />,
      );
    });
  }

  it("renders a single h-14 header bar with inline cockpit tabs and Display Options trigger", async () => {
    renderCanvas();
    await flush();

    const headers = host.querySelectorAll("header");
    expect(headers).toHaveLength(1);
    const header = headers[0]!;
    expect(header.className).toContain("tw-canvas-header");
    expect(header.className).toContain("h-14");
    expect(header.className).toContain("px-3");
    expect(header.className).toContain("sm:px-4");

    // Legacy double-row wrappers are gone; tabs and Display Options sit in the single header
    expect(header.querySelector(".tw-canvas-title-row")).toBeNull();
    expect(header.querySelector(".tw-canvas-nav-row")).toBeNull();
    expect(header.querySelector('[data-testid="tw-cockpit-bar"]')).not.toBeNull();
    expect(header.querySelector('[data-testid="tw-display-options-trigger"]')).not.toBeNull();
    expect(header.querySelector('[data-testid="tw-display-options-badge"]')).toBeNull();
  });

  it("persists Display Options toggles, tracks active count badge, resets defaults, and dismisses on Escape / outside click", async () => {
    renderCanvas();
    await flush();

    const trigger = () => host.querySelector<HTMLButtonElement>('[data-testid="tw-display-options-trigger"]')!;
    const badge = () => host.querySelector<HTMLElement>('[data-testid="tw-display-options-badge"]');

    // Open popover
    expect(trigger().getAttribute("aria-expanded")).toBe("false");
    act(() => trigger().click());
    await flush();
    expect(trigger().getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector('[role="dialog"][data-testid="tw-display-options-popover"]')).not.toBeNull();

    // Switch overview mode to board -> badge becomes 1 and persists
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-overview-mode-board"]')!.click());
    await flush();
    expect(localStorage.getItem(OVERVIEW_MODE_STORAGE_KEY)).toBe("board");
    expect(badge()?.textContent).toBe("1");
    expect(trigger().getAttribute("data-active")).toBe("true");

    // Toggle grouped-by-parent -> badge becomes 2 and persists
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-nesting-toggle"]')!.click());
    await flush();
    expect(localStorage.getItem(KANBAN_NESTING_MODE_STORAGE_KEY)).toBe("grouped");
    expect(badge()?.textContent).toBe("2");

    // Toggle empty directions visible -> badge becomes 3
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-toggle-empty"]')!.click());
    await flush();
    expect(badge()?.textContent).toBe("3");

    // Escape closes popover without losing selections
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-display-options-popover"]')).toBeNull();
    expect(badge()?.textContent).toBe("3");

    // Remount preserves persisted overview mode & nesting mode (active count = 2)
    act(() => root.unmount());
    root = createRoot(host);
    renderCanvas();
    await flush();
    expect(host.querySelector('[data-testid="tw-direction-kanban"]')).not.toBeNull();
    expect(badge()?.textContent).toBe("2");

    // Reopen popover and click outside to dismiss
    act(() => trigger().click());
    await flush();
    expect(host.querySelector('[data-testid="tw-display-options-popover"]')).not.toBeNull();
    act(() => {
      document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true }));
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-display-options-popover"]')).toBeNull();

    // Reopen and reset all display options to defaults
    act(() => trigger().click());
    await flush();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-display-options-reset"]')!.click());
    await flush();
    expect(localStorage.getItem(OVERVIEW_MODE_STORAGE_KEY)).toBeNull();
    expect(localStorage.getItem(KANBAN_NESTING_MODE_STORAGE_KEY)).toBe("auto");
    expect(badge()).toBeNull();
    expect(host.querySelector('[data-testid="tw-direction-kanban"]')).toBeNull();
  });

  it("keeps narrow scoped-direction header actions shrinkable, icon-collapsible, and anchors the Display Options popover to the header (#51305)", async () => {
    const onBack = vi.fn();
    const onNewTask = vi.fn();
    const onSelectDirection = vi.fn();
    const placementsSpy = vi.spyOn(placements, "usePublicUIPlacements").mockReturnValue({
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("team-mgr") },
        revision: uIPlacementRevision("r1"),
        baseline: [],
        overrides: [],
      },
      recommendation: { digest: "test", baseline: [] },
      resolved: ["web:regular", "web:compact"].map((scope) => ({
        scope: uIPlacementScope(scope),
        region_id: uIPlacementRegionID("core/tasks.board-toolbar"),
        count_rule: "none",
        entries: [{ id: uIPlacementID("module/task-workspace/panorama"), visibility: "pinned", source: "override" }],
      })),
    });

    try {
      renderCanvas({
        directionFilter: "dir_active",
        directionLabel: "Very Long Scoped Direction Title For Narrow Mobile Header",
        onBack,
        onNewTask,
        onSelectDirection,
      });
      await flush();

      const header = host.querySelector<HTMLElement>("header.tw-canvas-header")!;
      expect(header).not.toBeNull();
      expect(header.className).toContain("h-14");

      // Title group must be shrinkable (not shrink-0) so narrow headers never push trailing actions out
      const titleGroup = header.querySelector<HTMLElement>(".tw-canvas-title-group")!;
      expect(titleGroup.className).toContain("min-w-0");
      expect(titleGroup.className).toContain("shrink");
      expect(titleGroup.className).not.toMatch(/\bshrink-0\b/);

      // Back, Breadcrumb-All, and New task wrap text in narrow-collapsible label spans while preserving aria-label & title
      const backBtn = header.querySelector<HTMLButtonElement>('[data-testid="tw-canvas-back"]')!;
      expect(backBtn.getAttribute("aria-label")).toBeTruthy();
      expect(backBtn.getAttribute("title")).toBeTruthy();
      expect(backBtn.querySelector(".tw-canvas-action-label")).not.toBeNull();

      const breadcrumbAll = header.querySelector<HTMLButtonElement>('[data-testid="tw-canvas-breadcrumb-all"]')!;
      expect(breadcrumbAll.getAttribute("aria-label")).toBeTruthy();
      expect(breadcrumbAll.getAttribute("title")).toBeTruthy();
      expect(breadcrumbAll.querySelector(".tw-canvas-breadcrumb-label")).not.toBeNull();

      const newTaskBtn = header.querySelector<HTMLButtonElement>('[data-testid="tw-canvas-new-task"]')!;
      expect(newTaskBtn.getAttribute("aria-label")).toBeTruthy();
      expect(newTaskBtn.getAttribute("title")).toBeTruthy();
      expect(newTaskBtn.querySelector(".tw-canvas-action-label")).not.toBeNull();

      // Clicking narrow controls still works
      act(() => backBtn.click());
      act(() => breadcrumbAll.click());
      act(() => newTaskBtn.click());
      expect(onBack).toHaveBeenCalledTimes(1);
      expect(onSelectDirection).toHaveBeenCalledWith("");
      expect(onNewTask).toHaveBeenCalledTimes(1);

      // Display Options popover must anchor to .tw-canvas-header (not a position:relative trigger wrapper)
      const trigger = header.querySelector<HTMLButtonElement>('[data-testid="tw-display-options-trigger"]')!;
      expect(trigger.parentElement?.className).not.toMatch(/\brelative\b/);
      expect(header.querySelector<HTMLElement>(".tw-canvas-actions")?.className).not.toMatch(/\brelative\b/);

      act(() => trigger.click());
      await flush();
      const popover = header.querySelector<HTMLElement>('[role="dialog"][data-testid="tw-display-options-popover"]');
      expect(popover).not.toBeNull();
      expect(popover?.querySelector('[data-testid="tw-overview-mode-panorama"]')).not.toBeNull();
    } finally {
      placementsSpy.mockRestore();
    }
  });
});

describe("Large Text non-clipping CSS and layout guards (#51271)", () => {
  const webRoot = resolve(__dirname, "../..");

  it("unifies task-workspace.css card radii to --radius-card and removes fixed pixel heights on controls", () => {
    const css = readFileSync(resolve(__dirname, "task-workspace.css"), "utf8");
    expect(css).not.toMatch(/border-radius:\s*12px\s*;/);
    expect(css).not.toContain(".tw-canvas-nav-row");
    expect(css).toContain("var(--radius-card)");
    // No fixed 15px-34px heights on interactive/text controls
    expect(css).not.toMatch(/(?<!min-)(?<!max-)(?<!line-)height:\s*(?:1[5-9]|2\d|3[0-4])px\s*;/);

    // Narrow header & popover anchoring invariants (#51305, #51330)
    // Title group stays unclipped so .touch-hit::before 44px targets and focus rings are never cut off.
    const titleGroupBlock = css.match(/\.tw-canvas-title-group\s*\{[^}]*\}/s)?.[0] ?? "";
    expect(titleGroupBlock).toContain("flex: 0 1 auto;");
    expect(titleGroupBlock).toContain("min-width: 0;");
    expect(titleGroupBlock).not.toMatch(/\boverflow\s*:\s*(?:hidden|clip)\b/);
    expect(css).toMatch(/\.tw-canvas-tabs\s+\[role="tablist"\]\s*\{[^}]*min-width:\s*0;/s);

    const narrowContainerBlock = css.match(/@container\s*\(max-width:\s*34rem\)\s*\{[\s\S]*?\n\}/)?.[0] ?? "";
    expect(narrowContainerBlock).toContain(".tw-canvas-action-label");
    expect(narrowContainerBlock).toContain("min-width: calc(var(--spacing) * 14);");
    expect(narrowContainerBlock).not.toMatch(/\b\d+px\b/);

    const popoverBlock = css.match(/\.tw-display-options-popover\s*\{[^}]*\}/s)?.[0] ?? "";
    expect(popoverBlock).toContain("right: calc(var(--spacing) * 3);");
    expect(popoverBlock).toContain("width: min(calc(var(--spacing) * 75), calc(100% - var(--spacing) * 6));");
    expect(popoverBlock).toContain("max-width: calc(100vw - var(--spacing) * 6);");
    expect(popoverBlock).toContain("max-height: min(calc(var(--spacing) * 115), calc(100dvh - var(--spacing) * 24));");
    expect(popoverBlock.replace(/border:\s*1px\s+solid\s+var\(--line\);/, "")).not.toMatch(/\b\d+px\b/);
  });

  it("uses min-height on UsageMap, Fleet, and TerminalPanel text-bearing controls", () => {
    const usageCss = readFileSync(resolve(webRoot, "views/machines/usage-map.css"), "utf8");
    expect(usageCss).not.toMatch(/(?<!min-)(?<!max-)(?<!line-)height:\s*(?:1[5-9]|2\d|3[0-4])px\s*;/);
    expect(usageCss).toMatch(/\.umap-badge\s*\{[^}]*min-height:\s*18px/);

    const fleetCss = readFileSync(resolve(webRoot, "views/machines/fleet.css"), "utf8");
    expect(fleetCss).toMatch(/\.fl-seg-btn\s*\{[^}]*min-height:\s*24px/);
    expect(fleetCss).toMatch(/\.fl-live-toggle\s*\{[^}]*min-height:\s*24px/);
    expect(fleetCss).not.toMatch(/\.fl-seg-btn\s*\{[^}]*(?<!min-)height:\s*\d+px/);
    expect(fleetCss).not.toMatch(/\.fl-live-toggle\s*\{[^}]*(?<!min-)height:\s*\d+px/);

    const terminalTsx = readFileSync(resolve(webRoot, "views/session/TerminalPanel.tsx"), "utf8");
    expect(terminalTsx).not.toMatch(/(?<!min-)\bh-(?:6|7)\b/);
    expect(terminalTsx).toContain("min-h-6");
    expect(terminalTsx).toContain("min-h-7");
  });

  it("upgrades layout-workbench inputs/controls to min-height and --text-label", () => {
    const stylesDir = resolve(webRoot, "views/settings-v2/layout-workbench/styles");
    const inspectorCss = readFileSync(resolve(stylesDir, "inspector-feed.css"), "utf8");
    const toolbarCss = readFileSync(resolve(stylesDir, "toolbar.css"), "utf8");
    const overlaysCss = readFileSync(resolve(stylesDir, "overlays.css"), "utf8");
    const sidebarEditor = readFileSync(resolve(webRoot, "views/settings-v2/layout-workbench/SidebarPagesEditor.tsx"), "utf8");

    expect(inspectorCss).toMatch(/\.uil-new-group-input\s*\{[^}]*min-height:\s*32px/);
    expect(inspectorCss).toMatch(/\.uil-new-group-input\s*\{[^}]*font-size:\s*var\(--text-label\)/);
    expect(toolbarCss).toMatch(/\.uil-search-field\s*\{[^}]*min-height:\s*32px/);
    expect(overlaysCss).toMatch(/\.uil-float-group-select\s*\{[^}]*min-height:\s*32px/);
    expect(overlaysCss).toMatch(/\.uil-transfer-scope-select\s*\{[^}]*min-height:\s*32px/);
    expect(sidebarEditor).not.toContain("uil-new-group-input h-5");
  });
});
