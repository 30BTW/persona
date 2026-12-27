// @vitest-environment jsdom
// Settings › Labs "Workflow progress by phase" (lib/labs.ts WORKFLOW_PHASE_BARS_KEY) as the web draws a workflow run
// with it: off, the chat card and the panel's detail are the ones WorkflowCard.test.tsx checks (the line and the strip;
// one bar, then the phases); on, the card draws a bar per phase and one for the run instead of the line and the strip,
// and the panel puts the failed agents first, a bar under each phase head, and the run's bar last, with what each
// running agent is doing on a second line. The card and the panel then show one count for one run.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia = ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia;
});

import { CONFIGURATION_VERSION, type ConfigurationDocument } from "../../lib/configuration/contract";
import { WORKFLOW_PHASE_BARS_KEY } from "../../lib/labs";
import { workflowPhaseBarsLabsSource, writeWorkflowPhaseBarsLab } from "../../lib/labs-workflow-phase-bars";
import { loadPages } from "../../lib/lazy-page";
import { closePanel } from "../../lib/panel";
import { reset, upsertSession } from "../../lib/store";
import { emptyTaskIndex } from "../../lib/tasks";
import type { Session, Workflow, WorkflowAgent } from "../../lib/types";
import type { ToolStep } from "../../lib/work-groups";
import { ChatContext, type ChatContextValue } from "./chat-context";
import { WorkflowCallCard } from "./WorkflowCard";
import { WorkflowCard } from "./WorkflowRun";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const T0 = Date.parse("2026-11-06T10:00:00Z");
const at = (s: number) => new Date(T0 + s * 1000).toISOString();
const agent = (id: string, phase: string, status: "done" | "running" | "failed", over: Partial<WorkflowAgent> = {}): WorkflowAgent => ({
  id, session_id: `s@${id}`, label: `${phase.toLowerCase()}:${id}`, phase, running: status === "running", status,
  started_at: at(10), ...(status === "running" ? {} : { ended_at: at(60) }), ...over,
});
// A run of twelve agents in three phases: Scan 5 done and 1 failed; Verify 1 done, 4 running and 1 failed; Report none.
const RUN: Workflow = {
  task_id: "w12", run_id: "wf_12", name: "release-check", status: "running", running: true, tool_use_id: "call-wf",
  phases: ["Scan", "Verify", "Report"], phase: "Verify", phase_index: 2, phase_count: 3,
  phase_stats: [
    { title: "Scan", started: 6, done: 5, running: 0, failed: 1 },
    { title: "Verify", started: 6, done: 1, running: 4, failed: 1 },
    { title: "Report", started: 0, done: 0, running: 0 },
  ],
  agents_started: 12, agents_done: 6, agents_running: 4, agents_failed: 2, started_at: at(5),
  agents: [
    agent("s1", "Scan", "done"), agent("s2", "Scan", "done"), agent("s3", "Scan", "done"),
    agent("s4", "Scan", "failed", { last_text: "The upload test server did not start." }),
    agent("s5", "Scan", "done"), agent("s6", "Scan", "done"),
    agent("v1", "Verify", "done"),
    agent("v2", "Verify", "running", { latest_tool: { name: "Bash", summary: "Running the refund edge cases" } }),
    agent("v3", "Verify", "running", { latest_tool: { name: "Grep" } }),
    agent("v4", "Verify", "running"), agent("v5", "Verify", "failed", { latest_tool: { name: "Bash", summary: "Running the UI tests" } }),
    agent("v6", "Verify", "running"),
  ],
};
const call: ToolStep = {
  kind: "tool", id: "call-wf#0",
  use: { id: "call-wf#0", seq: 7, ts: at(5), role: "assistant", kind: "tool_use", tool_name: "Workflow", tool_use_id: "call-wf", tool_input: { name: "release-check" } },
  result: { id: "call-wf-r#0", seq: 8, ts: at(5), role: "user", kind: "tool_result", tool_use_id: "call-wf", text: "Workflow launched in background" },
  images: [],
} as ToolStep;

let host: HTMLDivElement;
let root: Root;
let scope = 0;
beforeAll(() => loadPages());
beforeEach(() => {
  localStorage.clear();
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"] });
  vi.setSystemTime(T0 + 120_000);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  closePanel();
  reset();
  vi.useRealTimers();
  localStorage.clear();
});

const q = (sel: string) => host.querySelector<HTMLElement>(sel);
const all = (sel: string) => [...host.querySelectorAll<HTMLElement>(sel)];
const drawCard = () => {
  act(() => upsertSession({ machine_id: "m", session_id: "s", status: "working", state: "working", workflows: [RUN] } as Session));
  const sc = `l${++scope}:`;
  const ctx: ChatContextValue = { tasks: emptyTaskIndex(), subagents: [], scope: sc, embedded: false };
  act(() => root.render(<ChatContext.Provider value={ctx}><WorkflowCallCard step={call} mid="m" sid="s" scope={sc} /></ChatContext.Provider>));
};
const drawPanel = () => act(() => root.render(<WorkflowCard run={RUN} scope={`p${++scope}:`} />));
const parts = (bar: HTMLElement) => Object.fromEntries([...bar.querySelectorAll<HTMLElement>("[data-part]")].map((p) => [p.dataset.part, p.style.transform]));

describe("Labs: workflow progress by phase", () => {
  it("off, the card keeps its line and strip, and the panel its single bar before the phases", () => {
    drawCard();
    expect(q("[data-workflow-progress-line]")).not.toBeNull();
    expect(q("[data-workflow-strip]")).not.toBeNull();
    expect(q("[data-workflow-phase-bars]")).toBeNull();
    act(() => root.unmount());
    root = createRoot(host);
    drawPanel();
    expect(q("[data-workflow-failed]")).toBeNull();
    expect(q("[data-phase-bar]")).toBeNull();
    const body = q("[data-workflow-body]")!;
    expect(body.firstElementChild!.querySelector("[data-workflow-progress]")).not.toBeNull(); // the bar first
  });

  it("on, the card draws a bar per phase and one for the run instead of the line and the strip", () => {
    writeWorkflowPhaseBarsLab(true);
    drawCard();
    expect(q("[data-workflow-progress-line]")).toBeNull();
    expect(q("[data-workflow-strip]")).toBeNull();
    const rows = all("[data-phase-bar]");
    expect(rows.map((r) => r.dataset.phaseBar)).toEqual(["Scan", "Verify", "Report"]);
    expect(rows[0].textContent).toContain("5/6");
    expect(rows[1].textContent).toContain("1/6+"); // more may start in the phase it is in
    expect(rows[2].querySelector('[data-workflow-bar="phase"]')).not.toBeNull(); // an empty track for one not started
    // the Verify bar: 1 done, 4 running, 1 failed of 6, in that order along the bar
    const verify = parts(rows[1].querySelector<HTMLElement>("[data-workflow-bar]")!);
    expect(verify.done).toBe("translateX(0.000%) scaleX(0.16667)");
    expect(verify.running).toBe("translateX(16.667%) scaleX(0.66667)");
    expect(verify.failed).toBe("translateX(83.333%) scaleX(0.16667)");
    // the run's bar last, with the panel's own count
    const run = q("[data-run-bar]")!;
    expect(run.textContent).toContain("6/12+");
    expect(run.querySelector('[data-workflow-bar="run"]')).not.toBeNull();
  });

  it("a card already drawn follows the switch turned in this tab: on the bars, off the line and the strip again", () => {
    // Settings writes the switch with a storage event (lib/labs-workflow-phase-bars.ts); the card hears it as it hears
    // another tab's change
    drawCard();
    expect(q("[data-workflow-strip]")).not.toBeNull();
    act(() => {
      writeWorkflowPhaseBarsLab(true);
    });
    expect(q("[data-workflow-strip]")).toBeNull();
    expect(all("[data-phase-bar]").map((r) => r.dataset.phaseBar)).toEqual(["Scan", "Verify", "Report"]);
    act(() => {
      writeWorkflowPhaseBarsLab(false);
    });
    expect(q("[data-workflow-phase-bars]")).toBeNull();
    expect(q("[data-workflow-progress-line]")).not.toBeNull();
    expect(q("[data-workflow-strip]")).not.toBeNull();
  });

  it("on, the panel lists the failed agents first, a bar under each phase head and the run's bar last, with one count", () => {
    writeWorkflowPhaseBarsLab(true);
    drawPanel();
    const body = q("[data-workflow-body]")!;
    const blocks = [...body.children] as HTMLElement[];
    expect(blocks[0].hasAttribute("data-workflow-failed")).toBe(true);
    expect(blocks.at(-1)!.hasAttribute("data-workflow-run-bar")).toBe(true);
    // newest failure first, each with its phase and what it said last, or else its latest tool
    const failed = [...blocks[0].querySelectorAll<HTMLElement>("[data-agent]")];
    expect(failed.map((a) => a.dataset.agent)).toEqual(["v5", "s4"]);
    expect(failed[0].querySelector("[data-agent-now]")!.textContent).toBe("Running the UI tests");
    expect(failed[1].querySelector("[data-agent-now]")!.textContent).toBe("The upload test server did not start.");
    expect(failed[1].textContent).toContain("Scan");
    // each phase block has its own bar, read out as a progress bar
    expect(all("[data-phase] [data-phase-bar]").map((b) => b.dataset.phaseBar)).toEqual(["Scan", "Verify", "Report"]);
    expect(q('[data-phase-bar="Verify"] [role="progressbar"]')!.getAttribute("aria-valuenow")).toBe("1");
    // the run's count is the head's count: one definition in both places
    expect(q("[data-workflow-run-bar]")!.textContent).toContain(q("[data-workflow-counts]")!.textContent!);
    // a running agent says what it is doing at any width (its latest tool's summary, else its name)
    expect(q('[data-phase="Verify"] [data-agent="v2"] [data-agent-now]')!.textContent).toBe("Running the refund edge cases");
    expect(q('[data-phase="Verify"] [data-agent="v3"] [data-agent-now]')!.textContent).toBe("Grep");
    expect(q('[data-phase="Verify"] [data-agent="v4"] [data-agent-now]')).toBeNull(); // nothing said: no empty line
    expect(q('[data-phase="Verify"] [data-agent="v1"] [data-agent-now]')).toBeNull(); // a done one: one line
  });

  it("the switch is a browser-local Labs field, off by default, reset to off", async () => {
    const source = workflowPhaseBarsLabsSource();
    const doc = (await source.read()) as ConfigurationDocument;
    expect(doc.values.workflow_phase_bars).toBe(false);
    expect(doc.groups[0].fields[0]).toMatchObject({ id: "workflow_phase_bars", kind: "toggle", default: false });
    const on = (await source.update({ schema_version: CONFIGURATION_VERSION, id: doc.id, revision: doc.revision, changes: { workflow_phase_bars: true } })) as ConfigurationDocument;
    expect(on.values.workflow_phase_bars).toBe(true);
    expect(localStorage.getItem(WORKFLOW_PHASE_BARS_KEY)).toBe("1");
    const off = (await source.update({ schema_version: CONFIGURATION_VERSION, id: on.id, revision: on.revision, reset: ["workflow_phase_bars"] })) as ConfigurationDocument;
    expect(off.values.workflow_phase_bars).toBe(false);
    expect(localStorage.getItem(WORKFLOW_PHASE_BARS_KEY)).toBeNull();
  });
});
