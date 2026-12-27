// A workflow's strip, counts and times, as the background panel and the workflow card draw them.
import { t } from "../i18n";
import type { Workflow, WorkflowAgent } from "./types";
import type { AgentStatus } from "./work-groups";
import { ms, STRIP_CELLS, type WorkflowStatus, type AgentRunState, type WorkflowTally, type StripCell } from "./workflow-reads";

export function workflowStatus(w: Workflow): WorkflowStatus {
  if (w.running) return "running";
  return (["failed", "killed", "stalled"] as const).find((s) => s === w.status) ?? "completed";
}

export function agentRunState(a: WorkflowAgent): AgentRunState {
  if (a.running) return "running";
  if (a.status === "failed") return "failed";
  if (a.status === "stopped") return "stopped";
  return "done";
}

export function agentLabel(a: WorkflowAgent): string {
  return a.label?.trim() || t("lib-workflows.agent");
}

export function workflowTally(w: Workflow): WorkflowTally {
  const started = Math.max(0, w.agents_started ?? 0);
  const done = Math.min(started, Math.max(0, w.agents_done ?? 0));
  const running = w.running ? Math.min(started - done, Math.max(0, w.agents_running ?? 0)) : 0;
  const failed = Math.min(started - done - running, Math.max(0, w.agents_failed ?? 0));
  // the ones not back when it ended (while it runs, the rest is not known yet: a hub before #5511 counts failures as done)
  const stopped = w.running ? 0 : started - done - running - failed;
  return { started, done, running, failed, stopped };
}

// ── the run's card in the chat (#5030, after cindy's AgentTaskCard) ──

/** The task card's status word for a run: killed (stopped by hand) and stalled (no word from it for 30 minutes, its
 *  claude gone) both read Stopped; neither is known to have failed, and only a failure is red. */
export function workflowTaskStatus(w: Workflow): AgentStatus {
  const s = workflowStatus(w);
  return s === "killed" || s === "stalled" ? "stopped" : s;
}

/** How long an ended run ran (ms), to its end or its last sign of life; null while it runs or when the hub does not say. */
export function workflowDurationMs(w: Workflow): number | null {
  const start = ms(w.started_at);
  const end = w.running ? null : (ms(w.ended_at) ?? ms(w.updated_at));
  return start === null || end === null ? null : Math.max(0, end - start);
}

/** The card's progress line: its agents back (done or failed) of those started, and the phase it is in while it runs. */
export function workflowProgress(w: Workflow): { phase: string; done: number; total: number } | null {
  const c = workflowTally(w);
  if (!c.started) return null;
  return { phase: w.running ? (w.phase?.trim() ?? "") : "", done: c.done + c.failed, total: c.started };
}

/**
 * The card's strip: one square per agent in the order they started, the first `max` of them, and how many more. The
 * hub lists only the run's newest agents: the earlier ones it leaves out are squares too, their states what the run's
 * counts leave over once the listed ones are counted (done first: the oldest are the likeliest back).
 */
export function workflowStrip(w: Workflow, max = STRIP_CELLS): { cells: StripCell[]; more: number } {
  const listed = w.agents ?? [];
  const tally = workflowTally(w);
  const total = Math.max(tally.started, listed.length);
  const cells: StripCell[] = [];
  let unlisted = total - listed.length;
  if (unlisted > 0) {
    const seen = { done: 0, running: 0, failed: 0, stopped: 0 };
    for (const a of listed) seen[agentRunState(a)]++;
    for (const s of ["done", "failed", "stopped", "running"] as const) {
      const n = Math.min(unlisted, Math.max(0, tally[s] - seen[s]));
      for (let i = 0; i < n && cells.length < max; i++) cells.push({ state: s });
      unlisted -= n;
    }
    for (let i = 0; i < unlisted && cells.length < max; i++) cells.push({ state: "unknown" });
  }
  for (const a of listed) {
    if (cells.length >= max) break;
    cells.push({ state: agentRunState(a), label: agentLabel(a) });
  }
  return { cells, more: total - cells.length };
}
