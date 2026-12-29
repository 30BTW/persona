// @vitest-environment jsdom
// Settings › Labs "Workflow progress by phase" (#30401), control: the bars' import succeeds, but the bars throw while
// drawing. The fix handles only the import's failure, so this error must still reach the real PageBoundary, which
// shows its alert in place of everything under it (the sibling too), consults chunk recovery once, does not reload for
// an error that is not a chunk's, and reports it once as its own. Its own file, so its module registry is cold: nothing
// here imports ./WorkflowRun or calls loadPages. Chunk recovery is intercepted where PageBoundary consumes it, as in
// WorkflowCard.bars-rejected.test.tsx, whose control shows the counter sees PageBoundary's own call. What is counted is
// the request for the module in this registry, not a network fetch or a chunk's bytes. Readiness is the mock's own
// promises and React's act, never a timer. It passes the same before and after the fix (VERIFY.md).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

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
  const renderError = new Error("WorkflowPhaseBars failed while drawing (render-failure control)");
  return {
    calls: 0, asked: deferred(), held: deferred(), served: deferred(), renderError,
    // the module's bars, standing in for a bug in them: the import works, drawing throws
    Broken: (): never => {
      throw renderError;
    },
    reports: [] as { error: unknown; boundary: string; chunk: boolean }[],
    recoveryCalls: 0, reloads: 0,
  };
});

// The request for WorkflowRun: counted, held until the test releases it, then a module whose bars throw when drawn.
vi.mock("./WorkflowRun", async () => {
  gate.calls += 1;
  gate.asked.settle();
  await gate.held.promise;
  gate.served.settle();
  return { WorkflowPhaseBars: gate.Broken };
});
// The reporting seam, recorded in place: no sink, nothing leaves the test.
vi.mock("../../lib/error-hook", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/error-hook")>();
  return { ...actual, reportBoundary: (error: unknown, boundary: string, chunk: boolean) => void gate.reports.push({ error, boundary, chunk }) };
});
// What PageBoundary calls on an error: the real decision and its bookkeeping, counted, with a counter for the reload.
vi.mock("../../lib/chunk-recovery", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/chunk-recovery")>();
  return {
    ...actual,
    reloadIfStaleBuild: (error: unknown, _reload?: () => void, match?: (e: unknown) => boolean, onSkip?: () => void) => {
      gate.recoveryCalls += 1;
      return actual.reloadIfStaleBuild(error, () => void (gate.reloads += 1), match, onSkip);
    },
  };
});

import { writeWorkflowPhaseBarsLab } from "../../lib/labs-workflow-phase-bars";
import { reset, upsertSession } from "../../lib/store";
import { emptyTaskIndex } from "../../lib/tasks";
import type { Session, Workflow, WorkflowAgent } from "../../lib/types";
import type { ToolStep } from "../../lib/work-groups";
import { PageBoundary } from "../PageBoundary";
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
// The ended run of WorkflowCard.bars-cold.test.tsx, and the same run with newer counts.
const RUN: Workflow = {
  task_id: "w12", run_id: "wf_12", name: "release-check", status: "completed", running: false, tool_use_id: "call-wf",
  phases: ["Scan", "Verify", "Report"], phase_index: 3, phase_count: 3,
  phase_stats: [scanStats, verifyStats, { title: "Report", started: 0, done: 0, running: 0 }],
  agents_started: 12, agents_done: 10, agents_running: 0, agents_failed: 2, started_at: at(5), ended_at: at(90),
  agents: [...scan, ...verify],
};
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
const ctx: ChatContextValue = { tasks: emptyTaskIndex(), subagents: [], scope: "c:", embedded: false };

let host: HTMLDivElement;
let root: Root;
// Every error React reports outside act lands here; the test says what it expects there.
const errors = { uncaught: [] as unknown[], caught: [] as unknown[], recoverable: [] as unknown[] };
beforeEach(() => {
  consoleError.mockClear();
  for (const list of Object.values(errors)) list.length = 0;
  sessionStorage.clear(); // chunk recovery's own record of its last reload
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
  sessionStorage.clear();
});

const showRun = (run: Workflow) =>
  act(async () => {
    upsertSession({ machine_id: "m", session_id: "s", status: "working", state: "working", workflows: [run] } as Session);
  });
/** The chat under the real PageBoundary, as the route's or the side panel's: a sibling for the rest of it, and the card. */
async function drawChat() {
  await showRun(RUN);
  await act(async () => {
    root.render(
      <PageBoundary page="chat-under-test">
        <ChatContext.Provider value={ctx}>
          <p data-chat-sibling>the rest of the chat</p>
          <WorkflowCallCard step={call} mid="m" sid="s" scope="c:" />
        </ChatContext.Provider>
      </PageBoundary>,
    );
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
  sibling: q("[data-chat-sibling]") !== null,
  alert: q('[role="alert"]') !== null,
});

it("control: an error while drawing the loaded bars still reaches the real PageBoundary, reported once, no reload", async () => {
  await drawChat();
  expect(view()).toEqual({ requests: 0, card: true, opens: "panel", inline: false, line: expect.stringContaining("12/12"), strip: true, bars: [], run: null, sibling: true, alert: false });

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
    await gate.served.promise; // settled just before the mock returns the module
  });
  if (readFailure) throw readFailure.error;
  expect(held).toEqual({ requests: 1, card: true, opens: "panel", inline: false, line: expect.stringContaining("12/12"), strip: true, bars: [], run: null, sibling: true, alert: false });

  // the boundary's own handling: its alert in place of everything under it, the sibling included
  const caught = { requests: 1, card: false, opens: null, inline: false, line: null, strip: false, bars: [], run: null, sibling: false, alert: true };
  expect(view()).toEqual(caught);
  expect(gate.reports.map(({ boundary, chunk }) => ({ boundary, chunk }))).toEqual([{ boundary: "page_boundary", chunk: false }]);
  expect(gate.reports[0].error).toBe(gate.renderError);
  expect({ recoveryCalls: gate.recoveryCalls, reloads: gate.reloads }).toEqual({ recoveryCalls: 1, reloads: 0 });
  expect(errors.caught).toHaveLength(1);
  expect(errors.caught[0]).toBe(gate.renderError);
  expect({ uncaught: errors.uncaught, recoverable: errors.recoverable }).toEqual({ uncaught: [], recoverable: [] });

  // a newer run changes nothing under the alert, and asks for nothing
  await showRun(RUN2);
  expect(view()).toEqual(caught);
  expect(gate.reports).toHaveLength(1);
  expect(consoleError.mock.calls).toEqual([]);
}, 60_000); // a bound for a failure, not a wait
