// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { beforeAll, afterEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { TodoTraceFlowSection } from "../traceflow";
import { richTraceFlowGraph } from "../traceflow/traceflow-fixtures";
import { TodoJourneySummary, focusJourneyTarget } from "./TodoJourneySummary";
import { TodoJourneyTimeline } from "./TodoJourneyTimeline";
import { VisualCanvas } from "./VisualCanvas";
import { journeyFixture } from "./journey-fixtures";
import type { TodoJourneyEvent } from "./journey-client";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | undefined;
let host: HTMLDivElement | undefined;

beforeAll(async () => { await initI18n("en"); });
afterEach(async () => {
  if (root) await act(async () => root!.unmount());
  root = undefined;
  host?.remove();
  host = undefined;
  document.body.innerHTML = "";
});

async function render(node: React.ReactNode) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root!.render(node));
  return host;
}

const click = async (element: Element | null | undefined) => {
  expect(element).toBeTruthy();
  await act(async () => element!.dispatchEvent(new MouseEvent("click", { bubbles: true })));
};

describe("todo journey components", () => {
  it("renders the server action and focuses the existing plan control", async () => {
    const onFocus = vi.fn(() => true);
    const view = await render(<TodoJourneySummary journey={journeyFixture()} onFocus={onFocus} />);
    expect(view.querySelector("[data-action='start_or_plan']")).toBeTruthy();
    expect(view.querySelectorAll("[data-stage]")).toHaveLength(6);
    await click(view.querySelector("[data-testid='todo-journey-action']"));
    expect(onFocus).toHaveBeenCalledWith("plan");
  });

  it("scroll-focuses an existing decision control with the decisions fallback", () => {
    const button = document.createElement("button");
    button.dataset.testid = "todo-decisions";
    button.scrollIntoView = vi.fn();
    document.body.append(button);
    expect(focusJourneyTarget("decision")).toBe(true);
    expect(button.scrollIntoView).toHaveBeenCalled();
    expect(document.activeElement).toBe(button);
  });

  it("opens linked sessions and safe evidence without rendering unsafe URLs", async () => {
    const open = vi.fn();
    const events: TodoJourneyEvent[] = [
      { id: "run", at: "2026-12-05T08:00:00Z", category: "run", code: "run_started", params: { machine_id: "m", session_id: "s" } },
      { id: "pr", at: "2026-12-05T08:01:00Z", category: "pr", code: "pr_observed", params: {}, url: "https://example.com/pr/1" },
      { id: "bad", at: "2026-12-05T08:02:00Z", category: "pr", code: "pr_observed", params: {}, url: "javascript:alert(1)" },
    ];
    const view = await render(<TodoJourneyTimeline events={events} onOpenSession={open} />);
    await click(view.querySelector("[data-testid='todo-journey-event-session']"));
    expect(open).toHaveBeenCalledWith("m", "s");
    expect(view.querySelectorAll("[data-testid='todo-journey-event-link']")).toHaveLength(1);
    expect(view.querySelector("[data-event-code='bad'] a")).toBeNull();
  });

  it("bounds, collapses and expands the factual canvas", async () => {
    const journey = journeyFixture();
    const view = await render(<VisualCanvas journey={journey} personal={false} />);
    expect(view.querySelector("[data-testid='todo-visual-canvas-body']")?.className).toContain("max-h-[280px]");
    await click(view.querySelector("[data-testid='todo-visual-canvas-toggle']"));
    expect(view.querySelector("[data-testid='todo-visual-canvas-body']")).toBeNull();
    await click(view.querySelector("[data-testid='todo-visual-canvas-toggle']"));
    await click(view.querySelector("[aria-label='Expand progress canvas']"));
    expect(document.querySelector("[role='dialog']")).toBeTruthy();
  });

  it("switches between timeline and relationship content inside the same canvas", async () => {
    const journey = journeyFixture({ graph: richTraceFlowGraph("todo-1") });
    const view = await render(
      <VisualCanvas journey={journey} personal={false}>
        <TodoTraceFlowSection graph={journey.graph} todoId={journey.todo_id} />
      </VisualCanvas>,
    );
    const canvas = view.querySelector("[data-testid='todo-visual-canvas']")!;
    expect(canvas.getAttribute("data-mode")).toBe("facts");
    expect(view.querySelector("[data-testid='todo-traceflow-graph']")).toBeNull();

    await click(view.querySelector("[data-testid='todo-visual-canvas-mode-relationships']"));
    expect(view.querySelector("[data-testid='todo-visual-canvas']")).toBe(canvas);
    expect(canvas.getAttribute("data-mode")).toBe("relationships");
    expect(view.querySelector("[data-testid='todo-traceflow-graph']")).not.toBeNull();
    expect(view.querySelector("[data-node-id='todo-1']")?.getAttribute("data-current")).toBe("true");

    await click(view.querySelector("[data-testid='todo-visual-canvas-mode-facts']"));
    expect(canvas.getAttribute("data-mode")).toBe("facts");
    expect(view.querySelector("[data-testid='todo-traceflow-graph']")).toBeNull();
  });

  it("suppresses a created-only personal canvas even with relationship content, but keeps a work-goal canvas", async () => {
    const minimal = await render(
      <VisualCanvas journey={journeyFixture()} personal>
        <div data-testid="relationship-content" />
      </VisualCanvas>,
    );
    expect(minimal.querySelector("[data-testid='todo-visual-canvas']")).toBeNull();
    await act(async () => root!.render(<VisualCanvas journey={journeyFixture()} personal={false} />));
    expect(minimal.querySelector("[data-testid='todo-visual-canvas']")).toBeTruthy();
  });
});
