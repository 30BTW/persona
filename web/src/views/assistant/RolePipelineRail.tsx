// A task's collaboration-role stage pipeline (Labs: collaboration_roles): one calm stepper line in the chat header,
// with progressive disclosure for the contracts, receipts, rework and hot-swap history. Loaded only when the Labs
// switch is on; off, this component renders nothing and makes no request.
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { announceRolePipelineChange, ROLE_PIPELINE_CHANGED_EVENT } from "../../lib/role-pipeline";
import { refreshTodos, useStore } from "../../lib/store";
import {
  cancelRolePipeline, dispatchRoleAgent, hotSwapRole, newRolePipelineKey, readCollaborationRoles, readRolePipeline, resumeRolePipeline, shortHead,
  type CollaborationRole, type RolePipeline, type RolePipelineEffectiveState, type RolePipelineStage,
} from "../../lib/role-pipeline";
import { Button, Loading, Menu, useMenu, toast } from "../../ui/atoms";
import { DisclosureButton } from "../../ui/Disclosure";
import { Icon } from "../../ui/icons";
import {
  matchingRolePipelineSummary, rolePipelineAttention, rolePipelineEffectiveState, rolePipelineResumeLabelKey,
  rolePipelineStateWord, rolePipelineTone, useStoppedStage, type StoppedStage,
} from "./role-pipeline-status";
import { PipelineAttentionSummary, PipelineRecoveryActions, PipelineTechnicalDetails, rolePipelineRecoveryError } from "./role-pipeline-recovery";
import { VerifySeatPills } from "./role-pipeline-seats";
import RolePipelineWorkflow, { WorkflowHeading, type TaskWorkflow } from "./RolePipelineWorkflow";


function contractLabels(stage: RolePipelineStage): string[] {
  const out: string[] = [];
  if (stage.contract.commit) out.push(t("role-pipeline.contract_commit"));
  if (stage.contract.artifact) out.push(t("role-pipeline.contract_artifact"));
  if (stage.contract.verdict) out.push(t("role-pipeline.contract_verdict"));
  if (stage.contract.summary) out.push(t("role-pipeline.contract_summary"));
  if (stage.worktree) out.push(t("role-pipeline.worktree"));
  if (stage.readonly) out.push(t("role-pipeline.readonly"));
  return out;
}

function stateLabel(p: RolePipeline, state: RolePipelineEffectiveState, stopped?: StoppedStage): string {
  if (stopped) return stopped.label;
  if (p.personal_turn) {
    if (!p.personal_turn.id) return t("role-pipeline.awaiting_send");
    if (p.personal_turn.waiting) return t("role-pipeline.awaiting_agent");
    if (!p.personal_turn.session_key) return t("role-pipeline.sending");
  }
  if (state === "rework") return t("role-pipeline.rework_count", { count: p.rework_rounds, max: p.max_rework_rounds });
  return rolePipelineStateWord(state);
}

/** The short commit a completed pipeline can name beside its state; shown where there is room, disclosed in Details
 *  on a phone where the single stepper line keeps the stages legible. */
function stateHead(p: RolePipeline, state: RolePipelineEffectiveState): string {
  if (state !== "pending_review") return "";
  const head = p.stage_heads?.filter(Boolean).at(-1) ?? p.attempts?.findLast((a) => a.accepted)?.head;
  return shortHead(head);
}

export default function RolePipelineRail({ todoId, manager, title, mid, sid, workflow }: { workflow?: TaskWorkflow; todoId?: string; manager?: string; title?: string; mid?: string; sid?: string }) {
  const on = useStore((s) => s.assistant?.collaboration_roles === true);
  // On a standalone Agent page the caller names the session, not a to-do: the rail resolves the open task it belongs to.
  // The store's task also tells us it has no pipeline before the read returns, so an ordinary single-Agent task never
  // flashes a loading strip (or anything else) at the top of its chat.
  const storeTodo = useStore((s) => todoId
    ? s.todos.find((todo) => todo.id === todoId)
    : mid && sid
      ? s.todos.find((todo) => !todo.done_at && todo.agents?.some((agent) => agent.machine_id === mid && agent.session_id === sid && !agent.released_at && !agent.dismissed_at))
      : undefined);
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const taskId = todoId ?? storeTodo?.id ?? "";
  const taskManager = manager ?? storeTodo?.manager;
  const scopeKey = JSON.stringify([owner, taskId, taskManager ?? ""]);
  // The Tasks detail can receive approval before the chat store. Re-read once when
  // its projection changes, including pending_review where polling has stopped.
  // The detail can receive fresh objects with the same projection. Only a change
  // to its bounded contents (including a seat or round change) needs a new GET.
  const summaryKey = JSON.stringify([workflow?.summary, storeTodo?.role_pipeline]);
  const knownNoPipeline = !workflow && storeTodo !== undefined && !storeTodo.role_pipeline;
  const [pipelineState, setPipelineState] = useState<{ scope: string; value: RolePipeline | null }>({ scope: scopeKey, value: null });
  const [loadedState, setLoadedState] = useState<{ scope: string; value: boolean }>({ scope: scopeKey, value: knownNoPipeline });
  const [busyState, setBusyState] = useState<{ scope: string; value: boolean }>({ scope: scopeKey, value: false });
  const [errorState, setErrorState] = useState<{ scope: string; value: string }>({ scope: scopeKey, value: "" });
  const [rolesState, setRolesState] = useState<{ scope: string; value: CollaborationRole[] }>({ scope: scopeKey, value: [] });
  const [detailsState, setDetailsState] = useState<{ scope: string; value: boolean }>({ scope: scopeKey, value: false });
  const pipeline = pipelineState.scope === scopeKey ? pipelineState.value : null;
  const loaded = loadedState.scope === scopeKey ? loadedState.value : knownNoPipeline;
  const busy = busyState.scope === scopeKey ? busyState.value : false;
  const error = errorState.scope === scopeKey ? errorState.value : "";
  const roles = rolesState.scope === scopeKey ? rolesState.value : [];
  const details = detailsState.scope === scopeKey ? detailsState.value : false;
  const swap = useMenu();
  const swapRef = useRef(swap);
  swapRef.current = swap;
  const reading = useRef<AbortController | null>(null);
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const readSeqRef = useRef(0);
  const rolesSeqRef = useRef(0);
  const mutSeqRef = useRef(0);
  const busyRef = useRef(false);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      readSeqRef.current += 1;
      rolesSeqRef.current += 1;
      busyRef.current = false;
      reading.current?.abort();
      reading.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    scopeEpochRef.current += 1;
    readSeqRef.current += 1;
    rolesSeqRef.current += 1;
    busyRef.current = false;
    reading.current?.abort();
    reading.current = null;
    swapRef.current.close();
  }, [scopeKey]);

  const refresh = useCallback(async (poll = false) => {
    const reqOwner = credentialOwner();
    if (reqOwner !== owner) return;
    // A poll can wait for a slow read. A fresh task projection or a local write
    // supersedes it, including late responses from transports that ignore abort.
    if (poll && reading.current) return;
    reading.current?.abort();
    const request = new AbortController();
    reading.current = request;
    const reqEpoch = scopeEpochRef.current;
    const reqSeq = ++readSeqRef.current;
    const reqScope = scopeKey;
    const isCurrent = () =>
      mountedRef.current &&
      !request.signal.aborted &&
      scopeEpochRef.current === reqEpoch &&
      readSeqRef.current === reqSeq &&
      credentialOwner() === reqOwner;
    try {
      const p = await readRolePipeline(taskId, taskManager, request.signal);
      if (!isCurrent() || (p && p.todo_id !== taskId)) return;
      setPipelineState((prev) => {
        const previous = prev.scope === reqScope ? prev.value : null;
        const next = previous?.revision && p?.revision && previous.created_at === p.created_at &&
          previous.revision > p.revision ? previous : p;
        return { scope: reqScope, value: next };
      });
      setLoadedState({ scope: reqScope, value: true });
      setErrorState({ scope: reqScope, value: "" });
    } catch (e) {
      if (!isCurrent() || isAbort(e)) return;
      setErrorState({ scope: reqScope, value: errorText(e) });
    } finally {
      if (reading.current === request) reading.current = null;
    }
  }, [owner, scopeKey, taskId, taskManager]);

  useEffect(() => {
    setPipelineState({ scope: scopeKey, value: null });
    setErrorState({ scope: scopeKey, value: "" });
    setLoadedState({ scope: scopeKey, value: knownNoPipeline });
    return () => { reading.current?.abort(); };
  }, [on, refresh, scopeKey, knownNoPipeline]);

  // Preserve the open receipt and keyboard focus during the approval refresh.
  useEffect(() => {
    if (on && taskId && !knownNoPipeline) void refresh();
  }, [on, taskId, knownNoPipeline, refresh, summaryKey]);

  // A running pipeline changes on each stage receipt; the task panel polls while it is open (the switch is off for
  // everyone else, so this costs nothing there).
  useEffect(() => {
    if (!on || !pipeline || (pipeline.state !== "running" && pipeline.state !== "rework")) return;
    const id = window.setInterval(() => void refresh(true), 5000);
    return () => window.clearInterval(id);
  }, [on, pipeline, refresh]);

  // The standalone Agent page and the TaskPanel render two rails for one task: a local change in either refreshes both
  // at once instead of waiting for the next poll.
  useEffect(() => {
    if (!on || !taskId) return;
    const sync = (e: Event) => {
      if (credentialOwner() !== owner) return;
      if ((e as CustomEvent<{ todoId?: string }>).detail?.todoId === taskId) void refresh();
    };
    window.addEventListener(ROLE_PIPELINE_CHANGED_EVENT, sync);
    return () => window.removeEventListener(ROLE_PIPELINE_CHANGED_EVENT, sync);
  }, [on, owner, taskId, refresh]);

  // The hot-swap menu is the only reader of the role catalog, and it exists only while a pipeline runs.
  useEffect(() => {
    if (!on || !pipeline || (pipeline.state !== "running" && pipeline.state !== "rework" && pipeline.state !== "ready")) return;
    const reqOwner = credentialOwner();
    if (reqOwner !== owner) return;
    const reqEpoch = scopeEpochRef.current;
    const reqSeq = ++rolesSeqRef.current;
    const reqScope = scopeKey;
    let cancelled = false;
    void readCollaborationRoles(taskManager).then((list) => {
      if (
        cancelled ||
        !mountedRef.current ||
        scopeEpochRef.current !== reqEpoch ||
        rolesSeqRef.current !== reqSeq ||
        credentialOwner() !== reqOwner
      ) return;
      setRolesState({ scope: reqScope, value: list });
    }).catch(() => {});
    return () => {
      cancelled = true;
      if (rolesSeqRef.current === reqSeq) rolesSeqRef.current += 1;
    };
  }, [on, owner, scopeKey, pipeline, taskManager]);

  const runMutation = useCallback(async (
    work: () => Promise<RolePipeline>,
    opts: { refreshTodos?: boolean; successToast?: string; recovery?: boolean; refreshOnError?: boolean },
  ) => {
    const reqOwner = credentialOwner();
    if (!mountedRef.current || busyRef.current || reqOwner !== owner) return;
    const reqEpoch = scopeEpochRef.current;
    const reqMutSeq = ++mutSeqRef.current;
    const reqScope = scopeKey;
    const reqTaskId = taskId;
    busyRef.current = true;
    setBusyState({ scope: reqScope, value: true });
    try {
      const next = await work();
      if (credentialOwner() !== reqOwner) return;
      // Same-owner reconciliation survives local unmounts or task switches; only local UI state is fenced by mount/epoch.
      announceRolePipelineChange(reqTaskId);
      if (opts.refreshTodos) void refreshTodos();
      if (mountedRef.current && scopeEpochRef.current === reqEpoch) {
        if (!next || next.todo_id === reqTaskId) setPipelineState({ scope: reqScope, value: next });
        if (opts.successToast) toast(opts.successToast, "ok");
      }
    } catch (e) {
      if (credentialOwner() !== reqOwner) return;
      if (opts.recovery) {
        const { text, refresh: shouldRefresh } = rolePipelineRecoveryError(e);
        if (shouldRefresh) {
          announceRolePipelineChange(reqTaskId);
          void refreshTodos();
        }
        if (mountedRef.current && scopeEpochRef.current === reqEpoch) toast(text, "error");
      } else if (mountedRef.current && scopeEpochRef.current === reqEpoch) {
        toast(errorText(e), "error");
        if (opts.refreshOnError) void refresh();
      }
    } finally {
      if (mutSeqRef.current === reqMutSeq && scopeEpochRef.current === reqEpoch) {
        busyRef.current = false;
        if (mountedRef.current) setBusyState({ scope: reqScope, value: false });
      }
    }
  }, [owner, scopeKey, taskId, refresh]);

  const swapTo = useCallback(async (role: CollaborationRole) => {
    swapRef.current.close();
    await runMutation(
      () => hotSwapRole(taskId, taskManager, role.role, t("role-pipeline.hot_swap_reason"), {
        runtime: role.runtime, model: role.model, launcher: role.launcher,
        expectedRevision: pipeline?.revision, idempotencyKey: newRolePipelineKey(),
      }),
      { recovery: true, successToast: t("role-pipeline.hot_swapped", { role: role.role }) },
    );
  }, [runMutation, taskId, taskManager, pipeline?.revision]);

  const cancel = useCallback(async () => {
    await runMutation(
      () => cancelRolePipeline(taskId, taskManager, { expectedRevision: pipeline?.revision, idempotencyKey: newRolePipelineKey() }),
      { recovery: true, refreshTodos: true },
    );
  }, [runMutation, taskId, taskManager, pipeline?.revision]);

  const resume = useCallback(async () => {
    await runMutation(
      () => resumeRolePipeline(taskId, taskManager),
      { recovery: true, refreshTodos: true },
    );
  }, [runMutation, taskId, taskManager]);

  const attempts = useMemo(() => pipeline?.attempts ?? [], [pipeline]);
  const lastRework = pipeline?.reworks?.at(-1);
  // The task detail, or the chat store, carries the server's unified projection. Use only a summary matching this
  // exact document snapshot; older managers without effective_state fall back to the task's own status (#33033).
  const matchedSummary = useMemo(() => {
    // The live to-do projection follows WebSocket/push events; a detail cache can lag behind it for the same
    // document snapshot. Prefer the freshest matching summary, with the store projection first.
    const candidates = [storeTodo?.role_pipeline, workflow?.summary]
      .map((summary) => matchingRolePipelineSummary(pipeline, summary));
    return candidates.find((summary) => summary?.effective_state) ?? candidates.find(Boolean);
  }, [pipeline, workflow?.summary, storeTodo?.role_pipeline]);
  const stopped = useStoppedStage(taskId, taskManager, matchedSummary ?? pipeline?.state);
  if (!on || !taskId) return null;
  // Nothing applicable: no pipeline, and the store already says so. Return null before any loading state paints.
  if (knownNoPipeline && !pipeline) { return null; }
  if (!loaded && !error) return <div className="shrink-0 border-b border-line px-4 py-2"><Loading /></div>;
  if (error) {
    return <div role="alert" className="shrink-0 border-b border-line px-4 py-2 text-meta text-ink-2">{t("role-pipeline.load_failed")} {error}</div>;
  }
  if (!pipeline) { return null; }

  const state = rolePipelineEffectiveState(matchedSummary ?? pipeline)!;
  const stoppedState = state === "receipt_missing" || state === "interrupted" || state === "usage_limit" || state === "failed";
  // Gate writes on the server's effective projection, as the dock does: a stored running document can still be
  // externally waiting or closed, which the hot-swap and cancel routes refuse.
  const storedActive = pipeline.state === "ready" || pipeline.state === "running" || pipeline.state === "rework";
  const canHotSwap = state !== "task_waiting" && state !== "closed" &&
    (state === "ready" || state === "running" || state === "rework" || (stoppedState && storedActive));
  const canCancel = state !== "pending_review" && state !== "completed" && state !== "cancelled" && state !== "task_waiting" && state !== "closed";
  const active = state === "running" || state === "rework" || state === "ready" || stoppedState;
  const rework = state === "rework" || state === "needs_user";
  const blocked = state === "blocked";
  const attentionState = rolePipelineAttention(matchedSummary ?? pipeline);
  const ownerAction = attentionState === "owner_action_required";
  const hasSuggested = (matchedSummary?.suggested_actions?.length ?? 0) > 0;
  const canResume = blocked && pipeline.state === "needs_user" && !hasSuggested;
  const attention = ownerAction || rework || blocked;
  const showStageMarker = active || attention;
  const currentStage = pipeline.stages[pipeline.current];
  const parallelCurrent = (currentStage?.parallel_roles?.length ?? 0) > 1 || (currentStage?.verify_seats?.length ?? 0) > 1;
  const stop = stopped?.stop;
  const tone = rolePipelineTone(state, stopped);
  const statusTone = tone === "red" ? "bg-red-tint text-red"
    : tone === "orange" ? "bg-orange-tint/70 text-orange"
      : tone === "green" ? "bg-green-tint text-green"
        : state === "cancelled" || state === "closed" ? "bg-field text-ink-3" : "bg-field text-ink-2";
  const currentAttempt = attempts.findLast((a) => a.stage_index === pipeline.current && (a.accepted || a.kind === "blocked"));
  const assigned = pipeline.stages[pipeline.current]?.personal_agent;
  const turn = pipeline.personal_turn;
  const send = async () => {
    if (!pipeline.revision || busyRef.current) return;
    const rev = pipeline.revision;
    await runMutation(() => dispatchRoleAgent(taskId, taskManager, rev), { refreshOnError: true });
  };
  // Older managers put unrestricted diagnostic text in last_finding.
  const attentionFinding = attention ? matchedSummary?.human_reason : undefined;
  const attentionHead = attention ? shortHead(matchedSummary?.last_head || lastRework?.head || currentAttempt?.head) : "";
  const needsInput = workflow && !stopped && (state === "needs_user" || turn?.waiting ||
    (state === "pending_review" && workflow.userCheck));
  return (
    <section data-role-pipeline={state} data-role-pipeline-attention={attentionState}
      data-role-pipeline-handler={matchedSummary?.handler?.kind}
      aria-label={title || t("role-pipeline.title")}
      className={workflow ? "min-w-0 rounded-control border border-line bg-surface" : "shrink-0 border-b border-line bg-surface"}>
      <div className="flex min-h-12 min-w-0 items-center gap-1.5 px-3 py-1.5 sm:gap-2 sm:px-4">
        {workflow ? <WorkflowHeading workflow={workflow} pipeline={pipeline} /> : <>
        <Icon name="workflow" size={14} className="hidden shrink-0 text-ink-3 sm:block" />
        <div data-role-pipeline-rail className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto whitespace-nowrap [scrollbar-width:none]">
          {pipeline.stages.map((stage, i) => {
            const projected = matchedSummary?.stages[i];
            const accepted = !!projected?.done;
            const current = showStageMarker && (projected?.current === true || (i === pipeline.current && (active || attention || stopped !== undefined)));
            const sentBack = showStageMarker && (projected ? !!projected.sent_back : rework && lastRework?.from_stage === i);
            const halted = current && stopped !== undefined;
            const glyph = sentBack || (attention && current) || halted ? "!" : accepted ? "✓" : current ? "●" : "○";
            const glyphTone = halted ? (stopped.red ? "text-red" : "text-orange") : sentBack ? "text-orange" : accepted ? "text-green"
              : current ? (attention ? "text-orange" : "text-accent-ink") : "text-ink-3";
            return (
              <span key={stage.id} className="flex shrink-0 items-center gap-1">
                <span data-role-stage={i} data-role-stage-current={current || undefined} data-role-stage-stopped={halted ? stop : undefined}
                  className="inline-flex items-center gap-1 text-xs">
                  <span className={`text-xs ${glyphTone}`} aria-hidden>{glyph}</span>
                  <span className={current ? "font-medium text-ink" : accepted ? "text-ink-2" : "text-ink-3"}>{stage.role}</span>
                </span>
                {i < pipeline.stages.length - 1 && <span className="text-xs text-ink-3" aria-hidden>›</span>}
              </span>
            );
          })}
        </div>
        </>}
        <span data-role-pipeline-state={state} data-role-pipeline-passed={state === "pending_review" || undefined}
          data-role-pipeline-stopped={stop}
          className={`inline-flex shrink-0 items-center gap-1 rounded-full px-2 py-0.5 text-xs ${needsInput ? "bg-orange-tint text-attention" : workflow && state === "pending_review" ? "bg-field text-ink-2" : statusTone}`}>
          {!workflow && !stop && (state === "running" || state === "pending_review" || state === "completed") && <span aria-hidden className={`size-1.5 rounded-full ${state === "running" ? "bg-accent-ink" : "bg-green"}`} />}
          {needsInput && <Icon name="alertCircle" size={13} />}
          <span role="status" className="truncate">{needsInput ? t("role-pipeline.awaiting_agent") : stateLabel(pipeline, state, stopped)}</span>
          {!workflow && stateHead(pipeline, state) && <span className="hidden sm:inline"> · {stateHead(pipeline, state)}</span>}
        </span>
        {canHotSwap && (
          <button type="button" data-testid="role-pipeline-hotswap" disabled={busy || parallelCurrent || Boolean(assigned && (!turn || (turn.id && !turn.session_key))) || roles.length === 0 || Boolean(swap.anchor)}
            onClick={swap.open} aria-label={t("role-pipeline.hot_swap")}
            className="touch-hit shrink-0 rounded-full bg-field px-1.5 py-0.5 text-xs text-ink-2 hover:bg-hover disabled:opacity-50">
            <Icon name="arrowLeftRight" size={11} />
          </button>
        )}
        <DisclosureButton kind="details" open={details} onToggle={() => setDetailsState((cur) => ({ scope: scopeKey, value: cur.scope === scopeKey ? !cur.value : true }))}
          data-role-pipeline-details-toggle className="shrink-0" />
      </div>
      {!workflow && matchedSummary && (
        <div className="flex min-w-0 flex-wrap items-center gap-2 px-3 pb-1.5 sm:px-4">
          <PipelineAttentionSummary summary={matchedSummary} className="text-xs" />
        </div>
      )}
      {(canResume || (hasSuggested && canCancel)) && (
        <div className="flex flex-wrap items-center justify-end gap-2 px-3 pb-2 sm:px-4" data-role-pipeline-blocked-actions>
          {canCancel && (
            <Button size="sm" tone="quiet" disabled={busy} onClick={() => void cancel()} testId="role-pipeline-cancel">
              {t("role-pipeline.cancel")}
            </Button>
          )}
          {canResume && (
            <Button size="sm" tone="secondary" busy={busy} onClick={() => void resume()} testId="role-pipeline-resume">
              {t(rolePipelineResumeLabelKey(pipeline))}
            </Button>
          )}
        </div>
      )}
      {!workflow && matchedSummary && (
        <div className="px-3 pb-2 sm:px-4">
          <PipelineRecoveryActions todoId={taskId} manager={taskManager} summary={matchedSummary}
            revision={pipeline.revision ?? matchedSummary.revision} onChanged={() => void refresh()} />
          <PipelineTechnicalDetails summary={matchedSummary} className="mt-1" />
        </div>
      )}
      {active && assigned && turn && (
        <div className="flex min-w-0 items-center gap-2 px-4 pb-1.5 text-xs text-ink-2" data-personal-stage>
          <span className="min-w-0 truncate">{assigned.name}</span>
          {!turn.id && <Button size="sm" tone="accent" busy={busy} onClick={send}>{t("role-pipeline.dispatch")}</Button>}
        </div>
      )}
      {workflow ? <RolePipelineWorkflow pipeline={pipeline}
        workflow={matchedSummary ? { ...workflow, summary: matchedSummary } : workflow} stopped={stopped}
        todoId={taskId} manager={taskManager} revision={pipeline.revision ?? matchedSummary?.revision}
        onChanged={() => void refresh()}
        currentLabel={state === "running" && !turn ? t("role-pipeline.current_stage") : stateLabel(pipeline, state)} />
        : pipeline.stages.map((stage, i) => {
          const seats = matchedSummary?.stages[i]?.verify_seats ?? stage.verify_seats;
          if ((seats?.length ?? 0) <= 1) return null;
          return (
            <div key={`seats-${stage.id}-${i}`} data-role-pipeline-seats={i}
              className="flex min-w-0 flex-wrap items-center gap-1 px-3 pb-1.5 text-xs sm:px-4">
              <span className="shrink-0 text-ink-3">{t("role-pipeline.parallel_label")}</span>
              <VerifySeatPills seats={seats!} live={(state === "running" || state === "rework") && i === pipeline.current} />
            </div>
          );
        })}
      {swap.anchor && (
        <Menu anchor={swap.anchor} onClose={swap.close} width={260} items={roles.map((r) => ({
          key: r.role,
          label: `${r.role} · ${r.name}`,
          detail: r.purpose,
          checked: pipeline.stages[pipeline.current]?.role === r.role,
          onSelect: () => void swapTo(r),
        }))} />
      )}
      {!workflow && (attentionFinding || attentionHead) && (
        <div data-role-pipeline-findings className="flex min-w-0 items-center gap-1.5 px-4 pb-1.5 text-xs text-orange">
          {attentionHead && <span className="shrink-0 font-mono text-ink-3">{attentionHead}</span>}
          {attentionFinding && <span className="min-w-0 [overflow-wrap:anywhere]">{attentionFinding}</span>}
        </div>
      )}
      {details && (
        <div data-role-pipeline-details className="bg-inset px-4 py-2.5 text-xs">
          <div className="flex min-w-0 flex-col gap-1">
            {pipeline.stages.map((stage, i) => (
              <div key={stage.id} data-role-pipeline-detail-stage={i} className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
                <span className="shrink-0 font-medium text-ink">{i + 1}. {stage.role}</span>
                <span className="min-w-0 text-ink-3">{[t(`role-pipeline.kind_${stage.kind}`), stage.personal_agent?.name ?? stage.runtime, stage.model].filter(Boolean).join(" · ")}</span>
                <span className="text-ink-3">{contractLabels(stage).join(" · ")}</span>
                {stage.prompt && <span className="w-full min-w-0 text-ink-3 [overflow-wrap:anywhere]">{stage.prompt}</span>}
              </div>
            ))}
          </div>
          {!workflow && currentAttempt && (
            <div data-role-pipeline-receipt className="mt-2 min-w-0 text-ink-2">
              <span className="text-ink-3">{t("role-pipeline.receipt")}: </span>
              {currentAttempt.summary && <span className="break-words">{currentAttempt.summary} </span>}
              {currentAttempt.head && <span className="font-mono break-all">{t("role-pipeline.receipt_commit", { head: currentAttempt.head })}</span>}
              {currentAttempt.artifact_ref && <span className="ml-2 break-all">{t("role-pipeline.receipt_artifact", { ref: currentAttempt.artifact_ref })}</span>}
              {currentAttempt.verdict && <span className={`ml-2 ${currentAttempt.verdict === "pass" ? "text-green" : "text-orange"}`}>
                {t(currentAttempt.verdict === "pass" ? "role-pipeline.receipt_pass" : "role-pipeline.receipt_changes")}
              </span>}
            </div>
          )}
          {pipeline.reworks?.length ? (
            <div data-role-pipeline-rework-history className="mt-2 flex min-w-0 flex-col gap-1 text-ink-2">
              {pipeline.reworks.map((r, i) => (
                <div key={`${r.round}-${i}`} className="flex min-w-0 flex-wrap items-baseline gap-x-2">
                  <span className="shrink-0 font-medium">{t("role-pipeline.rework_round", { round: r.round })}</span>
                  {r.head && <span className="font-mono text-ink-3">{shortHead(r.head)}</span>}
                  {r.findings.length > 0 && <span className="min-w-0 text-ink-3">{r.findings.join("; ")}</span>}
                </div>
              ))}
            </div>
          ) : null}
          {pipeline.hot_swaps?.length ? (
            <div data-role-pipeline-hotswap-receipt className="mt-2 flex min-w-0 flex-col gap-1 text-ink-2">
              {pipeline.hot_swaps.map((h, i) => (
                <div key={`${h.at}-${i}`} className="flex min-w-0 flex-wrap items-baseline gap-x-2">
                  <span>{t("role-pipeline.hot_swap_receipt", { from: h.from_role, to: h.to_role })}</span>
                  {h.handoff_sent && <span className="text-ink-3">{t("role-pipeline.handoff_sent")}</span>}
                  {h.reason && <span className="min-w-0 text-ink-3">{h.reason}</span>}
                </div>
              ))}
            </div>
          ) : null}
          {canCancel && !canResume && (
            <div className="mt-2 flex justify-end">
              <Button size="sm" tone="quiet" disabled={busy} onClick={() => void cancel()} testId="role-pipeline-details-cancel">{t("role-pipeline.cancel")}</Button>
            </div>
          )}
        </div>
      )}
    </section>
  );
}
