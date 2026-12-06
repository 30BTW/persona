// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { beforeAll, afterEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { loadPages } from "../../../lib/lazy-page";
import type { UIView } from "../../../lib/extension-ui";
import { TodoTraceFlowSection } from "../traceflow";
import { richTraceFlowGraph } from "../traceflow/traceflow-fixtures";
import { TodoJourneySummary, focusJourneyTarget } from "./TodoJourneySummary";
import { TodoJourneyTimeline } from "./TodoJourneyTimeline";
import { VisualCanvas } from "./VisualCanvas";
import { journeyFixture } from "./journey-fixtures";
import type { TodoJourneyEvent } from "./journey-client";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const mocks = vi.hoisted(() => ({ density: "auto" }));
vi.mock("../../../lib/store", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../lib/store")>()),
  useStore: (select: (state: { assistant: { visual_answers_density: string } }) => unknown) => select({ assistant: { visual_answers_density: mocks.density } }),
}));

let root: Root | undefined;
let host: HTMLDivElement | undefined;

beforeAll(async () => { await initI18n("en"); await loadPages(); }, 60_000);
afterEach(async () => {
  if (root) await act(async () => root!.unmount());
  root = undefined;
  host?.remove();
  host = undefined;
  document.body.innerHTML = "";
  mocks.density = "auto";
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

function adaptiveJourney(stale = false) {
  const view = {
    model: { progress: 32 },
    sections: [{ items: [{ type: "diagram", alt: "Verification progress", view_box: [0, 0, 120, 40], nodes: [
      { kind: "rect", x: 4, y: 4, w: { $expr: ["get", "progress"] }, h: 12, fill_color: "blue" },
      { kind: "text", x: 4, y: 32, text: "Verified" },
    ] }, { type: "control_bar", kind: "pills", label: "Progress", bind: "progress", options: [
      { label: "32", value: 32 }, { label: "64", value: 64 },
    ] }] }],
  } as unknown as UIView;
  return journeyFixture({ adaptive_visual: { view, summary: "Verified conclusion", stale, updated_at: "2026-12-05T09:00:00Z", sensitivity: "sensitive" } });
}

describe("todo journey components", () => {
  it("renders the server action and focuses the existing plan control", async () => {
    const onFocus = vi.fn(() => true);
    const view = await render(<TodoJourneySummary journey={journeyFixture()} onFocus={onFocus} />);
    expect(view.querySelector("[data-action='start_or_plan']")).toBeTruthy();
    expect(view.querySelectorAll("[data-stage]")).toHaveLength(6);
    await click(view.querySelector("[data-testid='todo-journey-action']"));
    expect(onFocus).toHaveBeenCalledWith("plan");
  });

  it("renders a recorded wait with its reason and wake, and focuses the existing wait chip", async () => {
    const onFocus = vi.fn(() => true);
    const journey = journeyFixture({
      next_action: {
        action: "review_wait", reason: "supervision_parked", target: "wait", age_seconds: 93_600,
        wait: { reason: "Waiting for an upstream result", wake_at: "2026-12-06T14:00:00Z" },
      },
    });
    const view = await render(<TodoJourneySummary journey={journey} onFocus={onFocus} />);
    expect(view.querySelector("[data-action='review_wait']")).toBeTruthy();
    expect(view.textContent).toContain("Review wait");
    expect(view.querySelector("[data-testid='todo-journey-wait-detail']")?.textContent).toContain("Waiting for an upstream result");
    expect(view.querySelector("[data-testid='todo-journey-wait-detail']")?.textContent).toContain("Wake");
    await click(view.querySelector("[data-testid='todo-journey-action']"));
    expect(onFocus).toHaveBeenCalledWith("wait");

    const chip = document.createElement("button");
    chip.dataset.testid = "todo-detail-focus-chip-wait";
    chip.scrollIntoView = vi.fn();
    document.body.append(chip);
    expect(focusJourneyTarget("wait")).toBe(true);
    expect(chip.scrollIntoView).toHaveBeenCalled();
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

  it("distinguishes an empty full-role source read from role-omitted freshness", async () => {
    const view = await render(<VisualCanvas journey={journeyFixture({ freshness_signals: [] })} personal={false} />);
    expect(view.querySelector("[data-testid='todo-journey-freshness']")?.textContent).toContain("No source-backed progress recorded");
    await act(async () => root!.render(<VisualCanvas journey={journeyFixture()} personal={false} />));
    expect(view.querySelector("[data-testid='todo-journey-freshness']")).toBeNull();
    expect(view.querySelector("[data-testid='todo-journey-timeline']")).toBeTruthy();
  });

  it("shows the latest material source fact beside a stale smart view without changing close or stale behavior", async () => {
    const journey = adaptiveJourney(true);
    journey.freshness_signals = [
      { source_kind: "machine_online", source_ref: "mac-1", summary: "Machine recovered", observed_at: "2026-12-05T09:30:00Z", material_changed_at: "2026-12-05T09:30:00Z" },
      { source_kind: "external_run", source_ref: "workflow/run-2", summary: "Verification finished", observed_at: "2026-12-05T10:03:00Z", material_changed_at: "2026-12-05T10:02:00Z" },
    ];
    const view = await render(<VisualCanvas journey={journey} personal={false} />);
    const note = view.querySelector("[data-testid='todo-journey-freshness']")!;
    expect(note.getAttribute("data-source-kind")).toBe("external_run");
    expect(note.getAttribute("data-material-at")).toBe("2026-12-05T10:02:00Z");
    expect(note.getAttribute("data-observed-at")).toBe("2026-12-05T10:03:00Z");
    expect(note.textContent).toContain("Latest material change · External run");
    expect(note.textContent).toContain("Verification finished");
    expect(note.textContent).toContain("Observed");
    expect(note.textContent).not.toContain("Machine recovered");
    expect(view.querySelector("[data-testid='todo-adaptive-stale']")?.textContent).toBe("Stale");
    expect(view.querySelector("[data-testid='todo-visual-canvas']")?.getAttribute("data-mode")).toBe("facts");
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

  it("renders a fresh adaptive view through the lazy v14 dispatch and returns to facts", async () => {
    const journey = adaptiveJourney();
    const view = await render(<VisualCanvas journey={journey} personal={false}><div data-testid="relationship-content" /></VisualCanvas>);
    expect(view.querySelector("[data-testid='todo-visual-canvas']")?.getAttribute("data-mode")).toBe("adaptive");
    expect(view.querySelector("[data-testid='todo-visual-canvas-mode-relationships']")).toBeTruthy();
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(view.querySelector("[data-v14-component='diagram'] svg")).not.toBeNull();
    expect(view.querySelector("[data-v14-component='diagram'] rect")?.getAttribute("width")).toBe("32");
    await click(Array.from(view.querySelectorAll("button")).find((button) => button.textContent === "64"));
    expect(view.querySelector("[data-v14-component='diagram'] rect")?.getAttribute("width")).toBe("64");
    expect(view.textContent).toContain("AI generated");
    await click(view.querySelector("[data-testid='todo-adaptive-back-facts']"));
    expect(view.querySelector("[data-testid='todo-visual-canvas']")?.getAttribute("data-mode")).toBe("facts");
    expect(view.querySelector("[data-testid='todo-adaptive-summary']")?.textContent).toBe("Verified conclusion");
    expect(view.querySelector("[data-testid='todo-journey-timeline']")).toBeTruthy();
  });

  it("defaults a stale adaptive view to facts while keeping smart view available", async () => {
    const view = await render(<VisualCanvas journey={adaptiveJourney(true)} personal={false}><div /></VisualCanvas>);
    expect(view.querySelector("[data-testid='todo-visual-canvas']")?.getAttribute("data-mode")).toBe("facts");
    expect(view.querySelector("[data-testid='todo-adaptive-stale']")).toBeTruthy();
    expect(view.querySelector("[data-testid='todo-adaptive-visual']")).toBeNull();
    await click(view.querySelector("[data-testid='todo-visual-canvas-mode-adaptive']"));
    expect(view.querySelector("[data-testid='todo-visual-canvas']")?.getAttribute("data-mode")).toBe("adaptive");
  });

  it("degrades text_only and trivial personal todos to summary and timeline, never an empty canvas", async () => {
    mocks.density = "text_only";
    const journey = adaptiveJourney();
    journey.freshness_signals = [{ source_kind: "machine_online", source_ref: "mac-1", summary: "Machine recovered",
      observed_at: "2026-12-05T09:30:00Z", material_changed_at: "2026-12-05T09:30:00Z" }];
    const view = await render(<VisualCanvas journey={journey} personal><div data-testid="relationship-content" /></VisualCanvas>);
    expect(view.querySelector("[data-testid='todo-visual-canvas']")?.getAttribute("data-mode")).toBe("facts");
    expect(view.querySelector("[data-testid='todo-visual-canvas-mode-adaptive']")).toBeNull();
    expect(view.querySelector("[data-testid='todo-visual-canvas-mode-relationships']")).toBeTruthy();
    expect(view.querySelector("[data-testid='todo-adaptive-visual']")).toBeNull();
    expect(view.querySelector("[data-testid='todo-adaptive-summary']")?.textContent).toBe("Verified conclusion");
    expect(view.querySelector("[data-testid='todo-journey-timeline']")).toBeTruthy();
    expect(view.querySelector("[data-testid='todo-journey-freshness']")?.textContent).toContain("Machine recovered");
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
