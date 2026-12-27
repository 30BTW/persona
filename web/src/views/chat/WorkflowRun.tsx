// A workflow run's detail (WorkflowCard.tsx says what each part shows): the Background tasks panel's card
// (WorkflowCard) and what opens below a Workflow call's card in the chat (WorkflowRunInline). A chunk of its own: the
// chat's first screen draws only the call's card, and the panel's chunk or the tap that opens a run brings this. So
// does a card drawn with Settings › Labs "Workflow progress by phase" on: the card's bars (WorkflowPhaseBars) and what
// the lab draws in the detail are all here, off the first screen (src/startup-preload.ts FIRST_SCREEN_BUDGET).
import { useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { useWorkflowPhaseBarsLab } from "../../lib/labs";
import type { Workflow, WorkflowAgent } from "../../lib/types";
import {
  agentDetail,
  agentElapsed,
  agentLabel,
  agentNow,
  agentRunState,
  failedAgents,
  phaseCount,
  phaseRows,
  phaseTally,
  phaseTitle,
  tallyParts,
  workflowCounts,
  workflowCurrent,
  workflowElapsed,
  workflowName,
  workflowPhaseBlocks,
  workflowStatus,
  workflowTally,
  type AgentRunState,
  type PhaseBlock,
  type PhaseState,
  type WorkflowStatus,
  type WorkflowTally,
} from "../../lib/workflows";
import { Collapse, cx, useNow } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { fadeInStyle, useFlash } from "../../ui/motion";
import { useArrivals } from "../../ui/use-arrivals";
import { Fading, Rolling } from "../../ui/Rolling";
import { StatusMark } from "../../ui/StatusMark";
import { useExpanded } from "./expanded";
import { MOVE, PART } from "./WorkflowCard";

const CHIP: Record<WorkflowStatus, string> = {
  running: "bg-ai-tint text-ai",
  completed: "bg-green-tint text-green",
  failed: "bg-red-tint text-red",
  killed: "bg-red-tint text-red",
  stalled: "bg-orange-tint text-orange",
};

/** A run's detail in the Background tasks panel (BackgroundPanel.tsx): always open. `onJump`: "Show in chat", to the
 *  call that launched it. */
export function WorkflowCard({ run, scope, onJump }: { run: Workflow; scope: string; onJump?: (call: string) => void }) {
  const now = useNow(1000, run.running);
  const status = workflowStatus(run);
  return (
    <div data-workflow-card={status} data-workflow-task={run.task_id} className="@container flex flex-col overflow-hidden rounded-card bg-surface shadow-hairline">
      <div className="flex min-w-0 items-center gap-2 px-3 pt-2.5 pb-1">
        <Head run={run} now={now} />
      </div>
      <div className="flex min-w-0 items-start gap-2 pr-3 pb-2 pl-10">
        <div className="flex min-w-0 flex-1 flex-col">
          <Sub run={run} />
        </div>
        {onJump && run.tool_use_id && (
          <button
            type="button"
            onClick={() => onJump(run.tool_use_id!)}
            className="flex h-5 shrink-0 items-center gap-1 rounded-[6px] text-[12px] font-medium whitespace-nowrap text-accent-ink hover:underline"
            data-workflow-jump
          >
            {t("lib-workflows.show_in_chat")}
            <Icon name="chevronRight" size={12} stroke={2.2} />
          </button>
        )}
      </div>
      <Body run={run} scope={scope} now={now} />
    </div>
  );
}

/** Its status, in its color: a new one fades in and the color goes over (completed green, failed red). */
function StatusChip({ status }: { status: WorkflowStatus }) {
  return (
    <span data-workflow-status={status} className={cx("inline-flex h-5 shrink-0 items-center rounded-full px-2 text-[11px] font-medium whitespace-nowrap transition-colors", CHIP[status])} style={MOVE}>
      <Fading text={t(`lib-workflows.status_${status}`)} />
    </span>
  );
}

/** The head's pieces: the mark, the name, the status, the counts and the time. */
function Head({ run, now }: { run: Workflow; now: number }) {
  const elapsed = workflowElapsed(run, now);
  return (
    <>
      <span className="inline-flex size-5 shrink-0 items-center justify-center rounded-full bg-ai-tint text-ai">
        <Icon name="workflow" size={12} stroke={2.1} />
      </span>
      <span className="min-w-0 flex-1 truncate text-[length:var(--chat-secondary)] leading-[1.428571] font-medium text-ink" title={run.summary}>
        {workflowName(run)}
      </span>
      <StatusChip status={workflowStatus(run)} />
      <span
        data-workflow-counts
        title={t("lib-workflows.agents_progress", { done: run.agents_done ?? 0, started: run.agents_started ?? 0 })}
        className="shrink-0 text-[12px] whitespace-nowrap text-ink-2 tabular-nums"
      >
        <Rolling value={workflowCounts(run)} />
      </span>
      {elapsed && (
        <span data-workflow-elapsed className="shrink-0 text-[12px] whitespace-nowrap text-ink-3 tabular-nums">
          <Rolling value={elapsed} />
        </span>
      )}
    </>
  );
}

/** The line under the head: where it is now while it runs; once ended, what it was for and why it stopped. */
function Sub({ run }: { run: Workflow }) {
  const now = workflowCurrent(run);
  if (!now) return <About run={run} />;
  const text = now.phase && now.agent
    ? t("lib-workflows.now_phase_agent", { phase: now.phase, agent: now.agent })
    : now.phase
      ? t("lib-workflows.now_phase", { phase: now.phase })
      : t("lib-workflows.now_agent", { agent: now.agent });
  return (
    <p className="truncate text-[12.5px] leading-5 text-ink-2" data-workflow-now title={text}>
      <Fading text={text} />
    </p>
  );
}

/** What the run is for (unless `summary` is false), and once it has ended without completing why it stopped, whole (a
 *  touch screen has no hover for a title). */
function About({ run, summary = true }: { run: Workflow; summary?: boolean }) {
  const status = workflowStatus(run);
  const error = status !== "completed" && status !== "running" ? (run.error ?? "") : "";
  const about = summary ? (run.summary ?? "") : "";
  if (!about && !error) return null;
  const fit = "break-words whitespace-pre-line";
  return (
    <>
      {about && (
        <p className={cx(fit, "text-[12.5px] leading-5 text-ink-2")} data-workflow-summary title={about}>
          <Fading text={about} />
        </p>
      )}
      {error && (
        <p className={cx(fit, "text-[12px] leading-5 text-red")} data-workflow-error title={error}>
          <Fading text={error} />
        </p>
      )}
    </>
  );
}

/** A tally as a bar in parts (done, running, failed, stopped), each part moved by transform as the panel's bar is:
 *  Settings › Labs "Workflow progress by phase". `label` makes it a progress bar a screen reader reads; without it the
 *  bar is decoration beside counts that say the same. */
function TallyBar({ tally, label, run }: { tally: WorkflowTally; label?: string; run?: boolean }) {
  const parts = tallyParts(tally);
  return (
    <span
      {...(label
        ? { role: "progressbar", "aria-label": label, "aria-valuemin": 0, "aria-valuemax": tally.started, "aria-valuenow": tally.done }
        : { "aria-hidden": true })}
      data-workflow-bar={run ? "run" : "phase"}
      className={cx("relative block min-w-0 flex-1 overflow-hidden rounded-full bg-field", run ? "h-1.5" : "h-1")}
    >
      {parts.map((p) => (
        <span
          key={p.key}
          data-part={p.key}
          className={cx("absolute inset-y-0 left-0 w-full origin-left transition-transform", PART[p.key])}
          style={{ ...MOVE, transform: `translateX(${(p.from * 100).toFixed(3)}%) scaleX(${p.size.toFixed(5)})` }}
        />
      ))}
    </span>
  );
}

/** The chat card's bars in Settings › Labs "Workflow progress by phase", in place of its line and strip: a thin bar per
 *  phase with its own done/started, the phase the run is in in the ai color, then the whole run's bar with the run's
 *  done/started — the same counts the Background tasks panel shows, so one run reads one number everywhere. The card
 *  (WorkflowCard.tsx) loads this chunk for them only while the lab is on. */
export function WorkflowPhaseBars({ run }: { run: Workflow }) {
  const blocks = workflowPhaseBlocks(run);
  const row = "flex min-w-0 items-center gap-2 text-submeta leading-4 tabular-nums";
  return (
    <span className="mt-1 flex flex-col gap-1" data-workflow-phase-bars>
      {blocks.map((b, i) => (
        <span key={`${i}:${b.title}`} className={row} data-phase-bar={b.title}>
          <span className={cx("w-16 shrink-0 truncate", b.current ? "font-medium text-ai" : "text-ink-3")}>{phaseTitle(b)}</span>
          <TallyBar tally={phaseTally(b, run.running)} />
          <span className="min-w-12 shrink-0 text-right whitespace-nowrap text-ink-3">
            {b.started ? phaseCount(b) : <><span aria-hidden>–</span><span className="sr-only">{t("lib-workflows.phase_not_started")}</span></>}
          </span>
        </span>
      ))}
      <span className={cx(row, "font-medium")} data-run-bar>
        <span className="w-16 shrink-0 truncate text-ink-2">{t("lib-workflows.all_agents")}</span>
        <TallyBar tally={workflowTally(run)} run />
        <span className="min-w-12 shrink-0 text-right whitespace-nowrap text-ink-2">{workflowCounts(run)}</span>
      </span>
    </span>
  );
}

/** What opens below the head: the progress bar and the phases. With Settings › Labs "Workflow progress by phase" on:
 *  the failed agents first, then the phases each with its own bar, then the whole run's bar last. */
function Body({ run, scope, now }: { run: Workflow; scope: string; now: number }) {
  const bars = useWorkflowPhaseBarsLab();
  if (bars) {
    return (
      <div className="flex flex-col" data-workflow-body data-workflow-phase-bars>
        <Failed run={run} now={now} />
        <Phases run={run} scope={scope} now={now} bars />
        <Progress run={run} last />
      </div>
    );
  }
  return (
    <div className="flex flex-col" data-workflow-body>
      <Progress run={run} />
      <Phases run={run} scope={scope} now={now} />
    </div>
  );
}

/** The lab's first block: the run's failed agents the hub lists, newest first, each with its phase and what it said
 *  last — so a failure is read before the phases, not found in start order or under "n more". Its rows stay in their
 *  phase below too: this block is where to look, the phases are the record. */
function Failed({ run, now }: { run: Workflow; now: number }) {
  const failed = failedAgents(run);
  if (!failed.length) return null;
  return (
    <section data-workflow-failed className="border-t border-line">
      <p className="flex h-8 min-w-0 items-center gap-2 px-3 text-tree-row font-medium text-red [@media(pointer:coarse)]:h-10">
        <span className="flex size-4 shrink-0 items-center justify-center"><Icon name="x" size={13} stroke={2.4} /></span>
        <span className="min-w-0 truncate">{t("lib-workflows.failed_group", { count: failed.length })}</span>
      </p>
      <ul className="flex flex-col pb-1">
        {failed.map((a) => <AgentRowNow key={a.id} a={a} now={now} fresh={false} phase={a.phase} />)}
      </ul>
    </section>
  );
}

/** The run's agents as a bar in parts, done first; each part moves by transform (scaleX from its start), so a change
 *  is one composited move and the first draw does not move at all. Under it, what each part counts. */
function Progress({ run, last }: { run: Workflow; last?: boolean }) {
  const tally = workflowTally(run);
  if (!tally.started) return null;
  const parts = tallyParts(tally);
  return (
    <div className={cx("flex flex-col gap-1.5 px-3 pb-2.5", last && "border-t border-line pt-2.5")} data-workflow-run-bar={last || undefined}>
      {last && (
        <div className="flex min-w-0 items-center gap-2 text-tree-row font-medium text-ink tabular-nums">
          <span className="min-w-0 flex-1 truncate">{t("lib-workflows.all_agents")}</span>
          <span className="shrink-0 text-label text-ink-2"><Rolling value={workflowCounts(run)} /></span>
        </div>
      )}
      <div
        role="progressbar"
        aria-label={t("lib-workflows.agents_progress", { done: tally.done, started: tally.started })}
        aria-valuemin={0}
        aria-valuemax={tally.started}
        aria-valuenow={tally.done}
        className="relative h-1.5 overflow-hidden rounded-full bg-field"
        data-workflow-progress
      >
        {parts.map((p) => (
          <span
            key={p.key}
            data-part={p.key}
            className={cx("absolute inset-y-0 left-0 w-full origin-left transition-transform", PART[p.key])}
            style={{ ...MOVE, transform: `translateX(${(p.from * 100).toFixed(3)}%) scaleX(${p.size.toFixed(5)})` }}
          />
        ))}
      </div>
      <div className="flex min-w-0 items-center gap-3 overflow-hidden text-[11.5px] whitespace-nowrap text-ink-3 tabular-nums">
        {parts
          .filter((p) => tally[p.key] > 0)
          .map((p) => (
            <span key={p.key} className="flex shrink-0 items-center gap-1" data-tally={p.key}>
              <span aria-hidden className={cx("size-1.5 rounded-full", PART[p.key])} />
              <Rolling value={t(`lib-workflows.tally_${p.key}`, { count: tally[p.key] })} />
            </span>
          ))}
        {(run.calls ?? 0) > 0 && (
          <span className="ml-auto hidden shrink-0 @min-[480px]:inline" data-workflow-calls>
            <Rolling value={t("lib-workflows.calls", { count: run.calls ?? 0 })} />
          </span>
        )}
      </div>
    </div>
  );
}

/** One block per phase. */
function Phases({ run, scope, now, bars }: { run: Workflow; scope: string; now: number; bars?: boolean }) {
  const blocks = workflowPhaseBlocks(run);
  if (!blocks.length) return null;
  return (
    <div className="flex flex-col border-t border-line" data-workflow-phases>
      {blocks.map((b, i) => (
        <PhaseView key={`${i}:${b.title}`} b={b} run={run} scope={scope} now={now} bars={bars} />
      ))}
    </div>
  );
}

/** A phase: its head (lit while the run is in it), and its agents. Open while the run is in it or any of them runs
 *  (not folding between one agent and the next of a phase that runs them one at a time), folded once it is behind the
 *  run with all back; a phase the reader opened or folded stays so. */
function PhaseView({ b, run, scope, now, bars }: { b: PhaseBlock; run: Workflow; scope: string; now: number; bars?: boolean }) {
  const [open, setOpen] = useExpanded(`${scope}workflow:${run.task_id}:phase:${b.title}`, b.running > 0 || b.current);
  const [all, setAll] = useState(false);
  const opens = b.agents.length > 0;
  const { rows, folded, breakAt, unlisted } = phaseRows(b, all);
  const fewer = all && phaseRows(b).folded > 0;
  // a new agent fades in where it started (in start order: nothing above it moves)
  const fresh = useArrivals(rows.map((a) => a.id));
  const row = (a: WorkflowAgent) => bars ? <AgentRowNow key={a.id} a={a} now={now} fresh={fresh.has(a.id)} /> : <AgentRow key={a.id} a={a} now={now} fresh={fresh.has(a.id)} />;
  return (
    <section data-phase={b.title} data-phase-state={b.state} data-phase-current={b.current || undefined} className="border-t border-line first:border-t-0">
      <button
        type="button"
        disabled={!opens}
        onClick={() => setOpen((o) => !o)}
        aria-expanded={opens ? open : undefined}
        className={cx("flex h-8 w-full min-w-0 items-center gap-2 px-3 text-left transition-colors [@media(pointer:coarse)]:h-10", b.current ? "bg-ai-tint" : "enabled:hover:bg-hover")}
        style={MOVE}
      >
        <PhaseMark state={b.state} current={b.current} failed={b.failed > 0} />
        <span className={cx("min-w-0 truncate text-[12.5px] transition-colors", b.state === "next" ? "text-ink-3" : "font-medium", b.current ? "text-ai" : b.state !== "next" && "text-ink")} style={MOVE}>
          {phaseTitle(b)}
        </span>
        {b.failed > 0 && <span className="shrink-0 text-[11.5px] whitespace-nowrap text-red">{t("lib-workflows.phase_failed", { count: b.failed })}</span>}
        <span className="flex-1" />
        {b.started > 0 && (
          <span data-phase-count className="shrink-0 text-[12px] whitespace-nowrap text-ink-2 tabular-nums">
            <Rolling value={phaseCount(b)} />
          </span>
        )}
        {opens && <Icon name="chevronRight" size={12} stroke={2.2} className="shrink-0 text-ink-3 transition-transform duration-150 motion-reduce:transition-none" style={{ transform: open ? "rotate(90deg)" : "none" }} />}
      </button>
      {bars && (
        <div className="flex px-3 pb-2 pl-9" data-phase-bar={b.title}>
          <TallyBar tally={phaseTally(b, run.running)} label={t("lib-workflows.phase_bar", { phase: phaseTitle(b), done: b.done, started: b.started })} />
        </div>
      )}
      {opens && (
        <Collapse open={open} lazy>
          <ul className="flex flex-col pb-1" data-phase-agents>
            {unlisted > 0 && (
              <li className="flex h-7 min-w-0 items-center pr-3 pl-9" data-phase-unlisted>
                <span className="min-w-0 truncate text-[12px] text-ink-3">{t("lib-workflows.unlisted_agents", { count: unlisted })}</span>
              </li>
            )}
            {rows.slice(0, breakAt).map(row)}
            {folded > 0 && (
              <li className="flex h-7 items-center pr-3 pl-9">
                <button type="button" onClick={() => setAll(true)} className="text-[12px] font-medium whitespace-nowrap text-accent-ink hover:underline" data-phase-more>
                  {t("lib-workflows.more_agents", { count: folded })}
                </button>
              </li>
            )}
            {rows.slice(breakAt).map(row)}
            {fewer && (
              <li className="flex h-7 items-center pr-3 pl-9">
                <button type="button" onClick={() => setAll(false)} className="text-[12px] font-medium whitespace-nowrap text-accent-ink hover:underline" data-phase-fewer>
                  {t("lib-workflows.fewer_agents")}
                </button>
              </li>
            )}
          </ul>
        </Collapse>
      )}
    </section>
  );
}

/** Where a phase stands: ✓ done (fading in when it just got there; a red ✕ instead when some of its agents failed), a
 *  dot in the ai color while the run is in it, a ring before it starts, a square when the run ended with some of its
 *  agents not back. */
function PhaseMark({ state, current, failed }: { state: PhaseState; current: boolean; failed: boolean }) {
  const flash = useFlash(state);
  const label = current ? "current" : state === "done" && failed ? "done_failed" : state;
  return (
    <span role="img" aria-label={t(`lib-workflows.phase_${label}`)} data-phase-mark={label} className="flex size-4 shrink-0 items-center justify-center">
      {state === "done" ? (
        <span key={flash} className={cx("flex", failed ? "text-red" : "text-green")} style={flash ? fadeInStyle() : undefined}>
          <Icon name={failed ? "x" : "check"} size={13} stroke={2.4} />
        </span>
      ) : state === "current" ? (
        <span className={cx("size-2 rounded-full", current ? "bg-ai" : "bg-ai/50")} />
      ) : state === "stopped" ? (
        <span className="size-2 rounded-[2px] bg-ink-3/60" />
      ) : (
        <span className="size-2 rounded-full border-[1.5px] border-line-strong" />
      )}
    </span>
  );
}

const AGENT_MARK: Record<Exclude<AgentRunState, "failed">, "working" | "idle" | "offline"> = { running: "working", done: "idle", stopped: "offline" };

/** An agent: how it stands, its label, (wide) its model and latest tool, how long it ran; its last words on hover. Only
 *  a line to read (as in cindy's workflow tree): a workflow agent does not open as a conversation of its own. */
function AgentRow({ a, now, fresh }: { a: WorkflowAgent; now: number; fresh: boolean }) {
  const state = agentRunState(a);
  const label = agentLabel(a);
  const detail = agentDetail(a);
  const took = agentElapsed(a, now);
  return (
    <li
      data-agent={a.id}
      data-agent-state={state}
      title={a.last_text?.trim() || label}
      style={fresh ? fadeInStyle() : undefined}
      className="flex h-7 w-full min-w-0 items-center gap-2 pr-3 pl-9"
    >
      <span className="flex size-3 shrink-0 items-center justify-center">
        {state === "failed" ? <span role="img" aria-label={t("lib-workflows.agent_failed")} className="size-1.5 rounded-full bg-red" /> : <StatusMark state={AGENT_MARK[state]} size="sm" />}
      </span>
      <span className={cx("min-w-0 flex-1 truncate text-[12.5px]", state === "running" ? "text-ink" : "text-ink-2")}>{label}</span>
      {detail && <span className="hidden max-w-[45%] min-w-0 truncate text-[11.5px] text-ink-3 @min-[520px]:inline" data-agent-detail>{detail}</span>}
      {took && <span className="shrink-0 text-[11.5px] whitespace-nowrap text-ink-3 tabular-nums">{took}</span>}
    </li>
  );
}

/** An agent in the workflow-progress lab: the row as AgentRow draws it (mark, label, how long), and under it at any width
 *  what it is doing (a running agent's latest tool) or what it said last (a failed one) — on a phone the one-line row
 *  drops that below 520 px. `phase`: the failed block names the phase too. */
function AgentRowNow({ a, now, fresh, phase }: { a: WorkflowAgent; now: number; fresh: boolean; phase?: string }) {
  const state = agentRunState(a);
  const label = agentLabel(a);
  const doing = agentNow(a);
  const took = agentElapsed(a, now);
  return (
    <li
      data-agent={a.id}
      data-agent-state={state}
      title={a.last_text?.trim() || label}
      style={fresh ? fadeInStyle() : undefined}
      className="flex w-full min-w-0 flex-col py-1 pr-3 pl-9"
    >
      <span className="flex min-h-5 min-w-0 items-center gap-2">
        <span className="flex size-3 shrink-0 items-center justify-center">
          {state === "failed" ? <span role="img" aria-label={t("lib-workflows.agent_failed")} className="size-1.5 rounded-full bg-red" /> : <StatusMark state={AGENT_MARK[state]} size="sm" />}
        </span>
        <span className={cx("min-w-0 flex-1 truncate text-tree-row", state === "running" || state === "failed" ? "text-ink" : "text-ink-2")}>{label}</span>
        {phase !== undefined && <span className="shrink-0 text-submeta whitespace-nowrap text-ink-3">{phase || t("lib-workflows.phase_untitled")}</span>}
        {took && <span className="shrink-0 text-submeta whitespace-nowrap text-ink-3 tabular-nums">{took}</span>}
      </span>
      {doing && <span className={cx("min-w-0 truncate pl-5 text-submeta leading-4", state === "failed" ? "text-red" : "text-ink-3")} data-agent-now>{doing}</span>}
    </li>
  );
}

/** What opens below a Workflow call's card in the chat (WorkflowCallCard): what the run is for, then its progress and
 *  phases. */
export function WorkflowRunInline({ run, scope, now }: { run: Workflow; scope: string; now: number }): ReactNode {
  return (
    <>
      <div className="flex flex-col px-3 pb-2 empty:hidden">
        {/* a run without a name has its summary for a title already */}
        <About run={run} summary={Boolean(run.name?.trim())} />
      </div>
      <Body run={run} scope={scope} now={now} />
    </>
  );
}
