import { formatDate, t } from "../../../i18n";
import { TODO_STAGES, todoStageIndex } from "../../../lib/todo-stage";
import type { TodoJourney, TodoJourneyAction, TodoJourneyEvent, TodoJourneyFreshnessSignal, TodoJourneyProgress, TodoJourneyTarget } from "./journey-client";

export type JourneyTone = "accent" | "green" | "orange" | "red" | "muted";

export interface JourneyEventView {
  id: string;
  at: string;
  text: string;
  detail?: string;
  tone: JourneyTone;
  url?: string;
  session?: { machineID: string; sessionID: string };
}

function eventVars(event: TodoJourneyEvent): Record<string, string | number> {
  const out: Record<string, string | number> = {};
  for (const [key, value] of Object.entries(event.params)) {
    if (typeof value === "string" || typeof value === "number") out[key] = value;
  }
  out.state = event.params.lifecycle_state || t("todo-journey.state_unknown");
  out.count = event.params.review_count ?? 0;
  return out;
}

/** Pure code-to-copy mapping. Aggregation, ordering and next-action selection remain server-side. */
export function journeyEventText(event: TodoJourneyEvent): string {
  const vars = eventVars(event);
  switch (event.code) {
    case "created": return t("todo-journey.event_created", vars);
    case "reopened": return t("todo-journey.event_reopened", vars);
    case "seen": return t("todo-journey.event_seen", vars);
    case "start_error": return t("todo-journey.event_start_error", vars);
    case "cancelled": return t("todo-journey.event_cancelled", vars);
    case "completed": return t("todo-journey.event_completed", vars);
    case "queued": return t("todo-journey.event_queued", vars);
    case "queued_blocker": return t("todo-journey.event_queued_blocker", vars);
    case "queued_placement": return t("todo-journey.event_queued_placement", vars);
    case "queued_workspace": return t("todo-journey.event_queued_workspace", vars);
    case "queued_request_gate": return t("todo-journey.event_queued_request_gate", vars);
    case "blocker_added": return t("todo-journey.event_blocker_added", vars);
    case "blocker_resolved": return t("todo-journey.event_blocker_resolved", vars);
    case "blocker_cancelled": return t("todo-journey.event_blocker_cancelled", vars);
    case "recovery_checkpoint": return t("todo-journey.event_recovery_checkpoint", vars);
    case "recovery_attempted": return t("todo-journey.event_recovery_attempted", vars);
    case "review": return t("todo-journey.event_review", vars);
    case "review_accepted": return t("todo-journey.event_review_accepted", vars);
    case "review_rework": return t("todo-journey.event_review_rework", vars);
    case "parked": return t("todo-journey.event_parked", vars);
    case "needs_user": return t("todo-journey.event_needs_user", vars);
    case "decision_recorded": return t("todo-journey.event_decision_recorded", vars);
    case "pr_observed": return t("todo-journey.event_pr_observed", vars);
    case "pr_merged": return t("todo-journey.event_pr_merged", vars);
    case "pr_conflict": return t("todo-journey.event_pr_conflict", vars);
    case "lifecycle_observed": return t("todo-journey.event_lifecycle_observed", vars);
    case "run_started": return t("todo-journey.event_run_started", vars);
    case "run_failed": return t("todo-journey.event_run_failed", vars);
    case "run_finished": return t("todo-journey.event_run_finished", vars);
    default: return event.params.verdict ? t("todo-journey.event_review", vars) : t("todo-journey.event_unknown", vars);
  }
}

export function journeyEventDetail(event: TodoJourneyEvent): string | undefined {
  if (event.code === "decision_recorded" || event.code === "lifecycle_observed") return undefined;
  const p = event.params;
  const detail = [p.error, p.note, p.reason, p.queue_reason, p.waiting_on, p.pr_title, p.target_ref]
    .find((value) => typeof value === "string" && value.trim());
  return detail?.trim() || undefined;
}

export function journeyEventView(event: TodoJourneyEvent): JourneyEventView {
  const p = event.params;
  return {
    id: event.id,
    at: event.at,
    text: journeyEventText(event),
    detail: journeyEventDetail(event),
    tone: journeyEventTone(event),
    url: event.url,
    ...(p.machine_id && p.session_id ? { session: { machineID: p.machine_id, sessionID: p.session_id } } : {}),
  };
}

export function journeyEventTone(event: TodoJourneyEvent): JourneyTone {
  if (["start_error", "run_failed", "pr_conflict"].includes(event.code)) return "red";
  if (["blocker_added", "needs_user", "review_rework", "parked"].includes(event.code)) return "orange";
  if (["completed", "review_accepted", "pr_merged", "run_finished", "blocker_resolved"].includes(event.code)) return "green";
  if (["created", "run_started", "recovery_attempted"].includes(event.code)) return "accent";
  return "muted";
}

export function journeyReasonText(reason: string): string {
  switch (reason) {
    case "lifecycle_recipient_invalid": return t("todo-journey.reason_recipient_invalid");
    case "lifecycle_expired": return t("todo-journey.reason_expired");
    case "accepted_user_check": return t("todo-journey.reason_user_check");
    case "owner_decision_pending": return t("todo-journey.reason_decision");
    case "active_blocker": return t("todo-journey.reason_blocker");
    case "lifecycle_needs_recheck": return t("todo-journey.reason_needs_recheck");
    case "supervision_parked": return t("todo-journey.reason_parked");
    case "task_waiting": return t("todo-journey.reason_waiting");
    case "agent_running": return t("todo-journey.reason_running");
    case "start_failed": return t("todo-journey.reason_start_failed");
    case "execution_queued": return t("todo-journey.reason_queued");
    case "open_without_active_run": return t("todo-journey.reason_open_idle");
    case "cancelled": return t("todo-journey.reason_cancelled");
    case "completed": return t("todo-journey.reason_completed");
    default: return t("todo-journey.reason_unknown");
  }
}

export function journeyWaitDetail(wait: TodoJourney["next_action"]["wait"]): string | undefined {
  if (!wait) return undefined;
  const parts = [wait.reason?.trim(), wait.target?.trim()].filter((value): value is string => Boolean(value));
  if (wait.wake_at) {
    const wake = new Date(wait.wake_at);
    if (!Number.isNaN(wake.valueOf())) parts.push(t("todo-journey.wait_wake", { time: formatDate(wake, { dateStyle: "medium", timeStyle: "short" }) }));
  }
  return parts.length > 0 ? parts.join(" · ") : undefined;
}

export function journeyActionText(action: TodoJourneyAction): string {
  switch (action) {
    case "recipient_invalid": return t("todo-journey.action_recipient_invalid");
    case "expired": return t("todo-journey.action_expired");
    case "verify_work": return t("todo-journey.action_verify_work");
    case "answer_decision": return t("todo-journey.action_answer_decision");
    case "unblock": return t("todo-journey.action_unblock");
    case "recheck_stale": return t("todo-journey.action_recheck_stale");
    case "review_wait": return t("todo-journey.action_review_wait");
    case "monitor_running": return t("todo-journey.action_monitor_running");
    case "start_or_plan": return t("todo-journey.action_start_or_plan");
    case "closed": return t("todo-journey.action_closed");
    default: return t("todo-journey.action_unknown");
  }
}

export function journeyActionTone(action: TodoJourneyAction): JourneyTone {
  if (action === "recipient_invalid" || action === "expired") return "red";
  if (action === "answer_decision" || action === "unblock" || action === "recheck_stale") return "orange";
  if (action === "closed" || action === "review_wait") return "muted";
  return "accent";
}

export function journeyAgeText(seconds: number): string {
  const safe = Math.max(0, Math.floor(seconds));
  if (safe < 60) return t("todo-journey.age_now");
  if (safe < 3600) return t("todo-journey.age_minutes", { count: Math.floor(safe / 60) });
  if (safe < 86400) return t("todo-journey.age_hours", { count: Math.floor(safe / 3600) });
  return t("todo-journey.age_days", { count: Math.floor(safe / 86400) });
}

export interface JourneyStageStep {
  stage: string;
  state: "done" | "current" | "ahead";
}

export function journeyStageSteps(progress: TodoJourneyProgress): JourneyStageStep[] {
  const current = todoStageIndex(progress.stage);
  return TODO_STAGES.map((stage, index) => ({
    stage,
    state: progress.stage_done || current >= 0 && index < current ? "done" : index === current ? "current" : "ahead",
  }));
}

/** Latest material fact only; no polling, recency inference or completion judgment is added in the client. */
export function latestJourneyFreshnessSignal(journey: TodoJourney): TodoJourneyFreshnessSignal | undefined {
  return [...(journey.freshness_signals ?? [])]
    .filter((signal) => Number.isFinite(Date.parse(signal.material_changed_at)) && Number.isFinite(Date.parse(signal.observed_at)))
    .sort((a, b) => Date.parse(b.material_changed_at) - Date.parse(a.material_changed_at) ||
      Date.parse(b.observed_at) - Date.parse(a.observed_at) || a.source_kind.localeCompare(b.source_kind) ||
      a.source_ref.localeCompare(b.source_ref))[0];
}

/** Visibility-only presentation rule for the zero-noise personal-todo case; it never chooses an action. */
export function isMinimalJourney(journey: TodoJourney, personal: boolean, adaptiveVisual = false): boolean {
  const codes = new Set(journey.events.map((event) => event.code));
  return personal && !adaptiveVisual && journey.graph.edges.length === 0 && journey.progress.runs.total === 0 &&
    [...codes].every((code) => code === "created") &&
    !["verify_work", "answer_decision", "unblock", "recheck_stale", "review_wait", "monitor_running"].includes(journey.next_action.action);
}

export function journeyTarget(target: TodoJourneyTarget): string | undefined {
  switch (target) {
    case "verification": return "todo-verification";
    case "decision": return "todo-ask-panel";
    case "blockers": return "todo-detail-focus-banner";
    case "wait": return "todo-detail-focus-chip-wait";
    case "agents": return "todo-current-agents";
    case "plan": return "todo-plan";
    default: return undefined;
  }
}
