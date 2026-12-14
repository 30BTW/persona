// A task's collaboration-role stage pipeline (Labs: collaboration_roles): one calm stepper line in the chat header,
// with progressive disclosure for the contracts, receipts, rework and hot-swap history. Loaded only when the Labs
// switch is on; off, this component renders nothing and makes no request.
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { announceRolePipelineChange, ROLE_PIPELINE_CHANGED_EVENT } from "../../lib/role-pipeline";
import { useStore } from "../../lib/store";
import {
  cancelRolePipeline, hotSwapRole, readCollaborationRoles, readRolePipeline, shortHead,
  type CollaborationRole, type RolePipeline, type RolePipelineStage,
} from "../../lib/role-pipeline";
import { Button, Loading, Menu, useMenu, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

const RolePipelineStageComposer = lazy(() => import("./RolePipelineStageComposer"));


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

const stateKey: Record<RolePipeline["state"], string> = {
  ready: "role-pipeline.state_ready",
  running: "role-pipeline.state_running",
  rework: "role-pipeline.state_rework",
  pending_review: "role-pipeline.state_pending_review",
  completed: "role-pipeline.state_completed",
  needs_user: "role-pipeline.state_needs_user",
  cancelled: "role-pipeline.state_cancelled",
};

function stateLabel(p: RolePipeline): string {
  if (p.state === "rework") return t("role-pipeline.rework_count", { count: p.rework_rounds, max: p.max_rework_rounds });
  return t(stateKey[p.state]);
}

/** The short commit a completed pipeline can name beside its state; shown where there is room, disclosed in Details
 *  on a phone where the single stepper line keeps the stages legible. */
function stateHead(p: RolePipeline): string {
  if (p.state !== "pending_review") return "";
  const head = p.stage_heads?.filter(Boolean).at(-1) ?? p.attempts?.findLast((a) => a.accepted)?.head;
  return shortHead(head);
}

export default function RolePipelineRail({ todoId, manager, title, mid, sid }: { todoId?: string; manager?: string; title?: string; mid?: string; sid?: string }) {
  const on = useStore((s) => s.assistant?.collaboration_roles === true);
  // On a standalone Agent page the caller names the session, not a to-do: the rail resolves the open task it belongs to.
  const sessionTodo = useStore((s) => !todoId && mid && sid
    ? s.todos.find((todo) => !todo.done_at && todo.agents?.some((agent) => agent.machine_id === mid && agent.session_id === sid && !agent.released_at && !agent.dismissed_at))
    : undefined);
  const taskId = todoId ?? sessionTodo?.id ?? "";
  const taskManager = manager ?? sessionTodo?.manager;
  const [pipeline, setPipeline] = useState<RolePipeline | null>(null);
  const [loaded, setLoaded] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [roles, setRoles] = useState<CollaborationRole[]>([]);
  const [details, setDetails] = useState(false);
  const swap = useMenu();
  const alive = useRef(true);

  const refresh = useCallback(async () => {
    try {
      const p = await readRolePipeline(taskId, taskManager);
      if (!alive.current) return;
      setPipeline(p);
      setLoaded(true);
      setError("");
    } catch (e) {
      if (alive.current) setError(errorText(e));
    }
  }, [taskId, taskManager]);

  useEffect(() => {
    alive.current = true;
    if (!on || !taskId) { setPipeline(null); setLoaded(false); return () => { alive.current = false; }; }
    setLoaded(false);
    void refresh();
    return () => { alive.current = false; };
  }, [on, refresh]);

  // A running pipeline changes on each stage receipt; the task panel polls while it is open (the switch is off for
  // everyone else, so this costs nothing there).
  useEffect(() => {
    if (!on || !pipeline || (pipeline.state !== "running" && pipeline.state !== "rework")) return;
    const id = window.setInterval(() => void refresh(), 5000);
    return () => window.clearInterval(id);
  }, [on, pipeline, refresh]);

  // The standalone Agent page and the TaskPanel render two rails for one task: a local change in either refreshes both
  // at once instead of waiting for the next poll.
  useEffect(() => {
    if (!on || !taskId) return;
    const sync = (e: Event) => {
      if ((e as CustomEvent<{ todoId?: string }>).detail?.todoId === taskId) void refresh();
    };
    window.addEventListener(ROLE_PIPELINE_CHANGED_EVENT, sync);
    return () => window.removeEventListener(ROLE_PIPELINE_CHANGED_EVENT, sync);
  }, [on, taskId, refresh]);

  useEffect(() => {
    if (!on) return;
    let cancelled = false;
    void readCollaborationRoles(taskManager).then((list) => { if (!cancelled) setRoles(list); }).catch(() => {});
    return () => { cancelled = true; };
  }, [on, taskManager]);

  const start = useCallback(async (stages: RolePipelineStage[]) => {
    setBusy(true);
    try {
      const p = await (await import("../../lib/role-pipeline")).startRolePipeline(taskId, taskManager, stages, 2);
      setPipeline(p);
      announceRolePipelineChange(taskId);
      toast(t("role-pipeline.started"), "ok");
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  }, [taskId, taskManager]);

  const swapTo = useCallback(async (role: string) => {
    swap.close();
    setBusy(true);
    try {
      setPipeline(await hotSwapRole(taskId, taskManager, role, t("role-pipeline.hot_swap_reason")));
      announceRolePipelineChange(taskId);
      toast(t("role-pipeline.hot_swapped", { role }), "ok");
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  }, [taskId, taskManager, swap]);

  const cancel = useCallback(async () => {
    setBusy(true);
    try {
      setPipeline(await cancelRolePipeline(taskId, taskManager));
      announceRolePipelineChange(taskId);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  }, [taskId, taskManager]);

  const attempts = useMemo(() => pipeline?.attempts ?? [], [pipeline]);
  const lastRework = pipeline?.reworks?.at(-1);
  if (!on || !taskId) return null;
  if (!loaded && !error) return <div className="shrink-0 border-b border-line px-4 py-2"><Loading /></div>;
  if (error) {
    return <div role="alert" className="shrink-0 border-b border-line px-4 py-2 text-meta text-ink-2">{t("role-pipeline.load_failed")} {error}</div>;
  }
  if (!pipeline) {
    return (
      <section data-role-pipeline="none" aria-label={t("role-pipeline.title")} className="shrink-0 border-b border-line bg-surface px-4 py-3">
        <div className="flex items-start gap-2.5">
          <Icon name="workflow" size={15} className="mt-0.5 shrink-0 text-ink-3" />
          <div className="min-w-0 flex-1">
            <div className="text-meta font-medium text-ink">{t("role-pipeline.start_title")}</div>
            <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("role-pipeline.start_hint")}</div>
          </div>
        </div>
        <div className="mt-2">
          <Suspense fallback={<Loading />}>
            <RolePipelineStageComposer manager={taskManager} onStart={(stages) => void start(stages)} busy={busy} />
          </Suspense>
        </div>
      </section>
    );
  }

  const active = pipeline.state === "running" || pipeline.state === "rework" || pipeline.state === "ready";
  const rework = pipeline.state === "rework" || pipeline.state === "needs_user";
  const statusTone = pipeline.state === "rework" || pipeline.state === "needs_user"
    ? "bg-orange-tint/70 text-orange"
    : pipeline.state === "pending_review" || pipeline.state === "completed" ? "bg-green-tint text-green"
      : pipeline.state === "cancelled" ? "bg-field text-ink-3" : "bg-field text-ink-2";
  const currentAttempt = attempts.findLast((a) => a.stage_index === pipeline.current && a.accepted);
  return (
    <section data-role-pipeline={pipeline.state} aria-label={title || t("role-pipeline.title")} className="shrink-0 border-b border-line bg-surface">
      <div className="flex min-h-12 min-w-0 items-center gap-1.5 px-3 py-1.5 sm:gap-2 sm:px-4">
        <Icon name="workflow" size={14} className="hidden shrink-0 text-ink-3 sm:block" />
        <div data-role-pipeline-rail className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto whitespace-nowrap [scrollbar-width:none]">
          {pipeline.stages.map((stage, i) => {
            const accepted = attempts.some((a) => a.stage_index === i && a.accepted);
            const current = i === pipeline.current && active;
            const sentBack = rework && lastRework?.from_stage === i;
            const glyph = sentBack ? "!" : accepted ? "✓" : current ? "●" : "○";
            const glyphTone = sentBack ? "text-orange" : accepted ? "text-green" : current ? (rework ? "text-orange" : "text-accent-ink") : "text-ink-3";
            return (
              <span key={stage.id} className="flex shrink-0 items-center gap-1">
                <span data-role-stage={i} data-role-stage-current={current || undefined} className="inline-flex items-center gap-1 text-[11.5px]">
                  <span className={`text-[10px] ${glyphTone}`} aria-hidden>{glyph}</span>
                  <span className={current ? "font-medium text-ink" : accepted ? "text-ink-2" : "text-ink-3"}>{stage.role}</span>
                </span>
                {i < pipeline.stages.length - 1 && <span className="text-[11px] text-ink-3" aria-hidden>›</span>}
              </span>
            );
          })}
        </div>
        <span data-role-pipeline-state={pipeline.state} data-role-pipeline-passed={pipeline.state === "pending_review" || undefined}
          className={`inline-flex shrink-0 items-center gap-1 rounded-full px-2 py-0.5 text-[10.5px] ${statusTone}`}>
          {(pipeline.state === "running" || pipeline.state === "pending_review" || pipeline.state === "completed") && <span aria-hidden className={`size-1.5 rounded-full ${pipeline.state === "running" ? "bg-accent-ink" : "bg-green"}`} />}
          <span className="truncate">{stateLabel(pipeline)}</span>
          {stateHead(pipeline) && <span className="hidden sm:inline"> · {stateHead(pipeline)}</span>}
        </span>
        {active && (
          <button type="button" data-testid="role-pipeline-hotswap" disabled={busy || roles.length === 0 || Boolean(swap.anchor)}
            onClick={swap.open} aria-label={t("role-pipeline.hot_swap")}
            className="touch-hit shrink-0 rounded-full bg-field px-1.5 py-0.5 text-[11px] text-ink-2 hover:bg-hover disabled:opacity-50">
            <Icon name="arrowLeftRight" size={11} />
          </button>
        )}
        <button type="button" data-role-pipeline-details-toggle aria-expanded={details}
          aria-label={t(details ? "role-pipeline.collapse" : "role-pipeline.details")}
          onClick={() => setDetails((v) => !v)}
          className="touch-hit shrink-0 rounded-full px-1 py-0.5 text-[10.5px] text-ink-2 hover:bg-hover sm:px-1.5">
          <span className="hidden sm:inline">{t(details ? "role-pipeline.collapse" : "role-pipeline.details")} </span><span aria-hidden>{details ? "▴" : "▾"}</span>
        </button>
      </div>
      {swap.anchor && (
        <Menu anchor={swap.anchor} onClose={swap.close} width={260} items={roles.map((r) => ({
          key: r.role,
          label: `${r.role} · ${r.name}`,
          detail: r.purpose,
          checked: pipeline.stages[pipeline.current]?.role === r.role,
          onSelect: () => void swapTo(r.role),
        }))} />
      )}
      {rework && lastRework && (lastRework.findings.length > 0 || lastRework.head) && (
        <div data-role-pipeline-findings className="flex min-w-0 items-center gap-1.5 px-4 pb-1.5 text-[10.5px] text-orange">
          {lastRework.head && <span className="shrink-0 font-mono text-ink-3">{shortHead(lastRework.head)}</span>}
          {lastRework.findings[0] && <span className="min-w-0 truncate">{lastRework.findings[0]}</span>}
        </div>
      )}
      {details && (
        <div data-role-pipeline-details className="bg-inset px-4 py-2.5 text-[11px]">
          <div className="flex min-w-0 flex-col gap-1">
            {pipeline.stages.map((stage, i) => (
              <div key={stage.id} data-role-pipeline-detail-stage={i} className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
                <span className="shrink-0 font-medium text-ink">{i + 1}. {stage.role}</span>
                <span className="min-w-0 text-ink-3">{[t(`role-pipeline.kind_${stage.kind}`), stage.runtime, stage.model].filter(Boolean).join(" · ")}</span>
                <span className="text-ink-3">{contractLabels(stage).join(" · ")}</span>
                {stage.prompt && <span className="w-full min-w-0 text-ink-3 [overflow-wrap:anywhere]">{stage.prompt}</span>}
              </div>
            ))}
          </div>
          {currentAttempt && (
            <div data-role-pipeline-receipt className="mt-2 min-w-0 text-ink-2">
              <span className="text-ink-3">{t("role-pipeline.receipt")}: </span>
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
          {active && (
            <div className="mt-2 flex justify-end">
              <Button size="sm" tone="quiet" disabled={busy} onClick={() => void cancel()}>{t("role-pipeline.cancel")}</Button>
            </div>
          )}
        </div>
      )}
    </section>
  );
}
