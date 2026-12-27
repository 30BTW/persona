// @vitest-environment jsdom
// Settings › Labs "Workflow progress by phase" (#30401), the success path from a cold start, in this file's own module
// registry: nothing here imports ./WorkflowRun or calls loadPages, so the module arrives only because the card asks.
// An Agent's own chat, where the card opens the Background tasks panel and has no inline detail, so the only request
// for WorkflowRun is the bars'. Off: the line and the strip, no request. The production switch: one request, held, with
// the line and the strip in place. Released: the real WorkflowPhaseBars, still one request; a newer run redrawn without
// another. No report and no error anywhere. What is counted is the request for the module in this registry (the mock
// factory running), not a network fetch or a chunk's bytes. Readiness is the mock's own promises and React's act,
// never a timer. It passes the same before and after the fix (VERIFY.md).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { beforeEach, afterEach, expect, it, vi } from "vitest";

const gate = vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia = ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia;
  const deferred = () => {
    let settle!: () => void;
    const promise = new Promise<void>((r) => (settle = r));
    return { promise, settle };
  };
  return { calls: 0, asked: deferred(), held: deferred(), loaded: deferred(), reports: [] as { error: unknown; boundary: string; chunk: boolean }[] };
});

// The request for WorkflowRun: counted, held until the test releases it, then the real module. Nothing in here asserts:
// with the fix, an error thrown here would only turn into the card's own progress.
vi.mock("./WorkflowRun", async (importOriginal) => {
  gate.calls += 1;
  gate.asked.settle();
  await gate.held.promise;
  try {
    return await importOriginal<Record<string, unknown>>();
  } finally {
    gate.loaded.settle();
  }
});
// The reporting seam, recorded in place: no sink, nothing leaves the test.
vi.mock("../../lib/error-hook", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/error-hook")>();
  return { ...actual, reportBoundary: (error: unknown, boundary: string, chunk: boolean) => void gate.reports.push({ error, boundary, chunk }) };
});

import { writeWorkflowPhaseBarsLab } from "../../lib/labs-workflow-phase-bars";
import { reset, upsertSession } from "../../lib/store";
import { emptyTaskIndex } from "../../lib/tasks";
import type { Session, Workflow, WorkflowAgent } from "../../lib/types";
import type { ToolStep } from "../../lib/work-groups";
import { ChatContext, type ChatContextValue } from "./chat-context";
import { WorkflowCallCard } from "./WorkflowCard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const consoleError = vi.spyOn(console, "error"); // calls through: every warning still prints, and fails the test

const at = (s: number) => new Date(Date.parse("2026-11-06T10:00:00Z") + s * 1000).toISOString();
const agent = (id: string, phase: string, status: "done" | "failed"): WorkflowAgent => ({
  id, session_id: `s@${id}`, label: `${phase.toLowerCase()}:${id}`, phase, running: false, status, started_at: at(10), ended_at: at(60),
});
const scan = [...["s1", "s2", "s3", "s4", "s5"].map((id) => agent(id, "Scan", "done")), agent("s6", "Scan", "failed")];
const verify = [...["v1", "v2", "v3", "v4", "v5"].map((id) => agent(id, "Verify", "done")), agent("v6", "Verify", "failed")];
const scanStats = { title: "Scan", started: 6, done: 5, running: 0, failed: 1 };
const verifyStats = { title: "Verify", started: 6, done: 5, running: 0, failed: 1 };
// A run that has ended, so nothing on the card keeps a clock: Scan and Verify 5 done and 1 failed each, Report not started.
const RUN: Workflow = {
  task_id: "w12", run_id: "wf_12", name: "release-check", status: "completed", running: false, tool_use_id: "call-wf",
  phases: ["Scan", "Verify", "Report"], phase_index: 3, phase_count: 3,
  phase_stats: [scanStats, verifyStats, { title: "Report", started: 0, done: 0, running: 0 }],
  agents_started: 12, agents_done: 10, agents_running: 0, agents_failed: 2, started_at: at(5), ended_at: at(90),
  agents: [...scan, ...verify],
};
// The same run with newer counts: one more agent, done in Report.
const RUN2: Workflow = {
  ...RUN,
  phase_stats: [scanStats, verifyStats, { title: "Report", started: 1, done: 1, running: 0 }],
  agents_started: 13, agents_done: 11, agents: [...scan, ...verify, agent("r1", "Report", "done")],
};
const call = {
  kind: "tool", id: "call-wf#0",
  use: { id: "call-wf#0", seq: 7, ts: at(5), role: "assistant", kind: "tool_use", tool_name: "Workflow", tool_use_id: "call-wf", tool_input: { name: "release-check" } },
  result: { id: "call-wf-r#0", seq: 8, ts: at(5), role: "user", kind: "tool_result", tool_use_id: "call-wf", text: "Workflow launched in background" },
  images: [],
} as ToolStep;
// An Agent's own chat (not embedded): the card's head opens the Background tasks panel, so it has no inline detail.
const ctx: ChatContextValue = { tasks: emptyTaskIndex(), subagents: [], scope: "c:", embedded: false };

let host: HTMLDivElement;
let root: Root;
// Every error React reports outside act lands here and must stay empty: nothing is swallowed.
const errors = { uncaught: [] as unknown[], caught: [] as unknown[], recoverable: [] as unknown[] };
beforeEach(() => {
  consoleError.mockClear();
  for (const list of Object.values(errors)) list.length = 0;
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host, {
    onUncaughtError: (e) => void errors.uncaught.push(e),
    onCaughtError: (e) => void errors.caught.push(e),
    onRecoverableError: (e) => void errors.recoverable.push(e),
  });
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  reset();
  localStorage.clear();
});

const showRun = (run: Workflow) =>
  act(async () => {
    upsertSession({ machine_id: "m", session_id: "s", status: "working", state: "working", workflows: [run] } as Session);
  });
async function drawChat() {
  await showRun(RUN);
  await act(async () => {
    root.render(<ChatContext.Provider value={ctx}><WorkflowCallCard step={call} mid="m" sid="s" scope="c:" /></ChatContext.Provider>);
  });
}
const q = (sel: string) => host.querySelector<HTMLElement>(sel);
/** What the test reads: plain values, so reading never asserts. */
const view = () => ({
  requests: gate.calls,
  card: q("[data-workflow-call]") !== null,
  opens: q("[data-workflow-opens]")?.dataset.workflowOpens ?? null,
  inline: q("[data-workflow-inline]") !== null,
  line: q("[data-workflow-progress-line]")?.textContent ?? null,
  strip: q("[data-workflow-strip]") !== null,
  bars: [...host.querySelectorAll<HTMLElement>("[data-phase-bar]")].map((r) => r.dataset.phaseBar),
  run: q("[data-run-bar]")?.textContent ?? null,
});

it("asks for the bars once the lab turns on, keeps the line and strip while held, then redraws a newer run without asking again", async () => {
  await drawChat();
  expect(view()).toEqual({ requests: 0, card: true, opens: "panel", inline: false, line: expect.stringContaining("12/12"), strip: true, bars: [], run: null });

  // the production switch, in an awaited act: its storage event reaches the card, which asks for the module
  let wrote = false;
  await act(async () => {
    wrote = writeWorkflowPhaseBarsLab(true);
  });
  expect(wrote).toBe(true);
  await gate.asked.promise; // the request itself: this waits on the mock, not on React or a timer

  // the held moment, read inside a try so the release below happens whatever the read does
  let held: ReturnType<typeof view> | null = null;
  let readFailure: { error: unknown } | null = null;
  try {
    held = view();
  } catch (error) {
    readFailure = { error };
  }
  await act(async () => {
    gate.held.settle();
    await gate.loaded.promise; // settled once the real module is in, just before the mock returns it
  });
  if (readFailure) throw readFailure.error;
  expect(held).toEqual({ requests: 1, card: true, opens: "panel", inline: false, line: expect.stringContaining("12/12"), strip: true, bars: [], run: null });

  // released: the real bars in place of the line and the strip, and still the one request
  expect(view()).toEqual({ requests: 1, card: true, opens: "panel", inline: false, line: null, strip: false, bars: ["Scan", "Verify", "Report"], run: expect.stringContaining("10/12") });
  // a newer run: the bars follow it, with no second request
  await showRun(RUN2);
  expect(view()).toEqual({ requests: 1, card: true, opens: "panel", inline: false, line: null, strip: false, bars: ["Scan", "Verify", "Report"], run: expect.stringContaining("11/13") });

  expect(gate.reports).toEqual([]);
  expect(errors).toEqual({ uncaught: [], caught: [], recoverable: [] });
  expect(consoleError.mock.calls).toEqual([]);
}, 60_000); // a bound for a failure (the release transforms WorkflowRun cold), not a wait
