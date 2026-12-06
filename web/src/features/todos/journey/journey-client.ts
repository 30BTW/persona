import { api, ApiError, enc } from "../../../lib/api";
import { ownerHeaders } from "../../../lib/manager-choice";
import type { UIView } from "../../../lib/extension-ui";

export type TodoJourneyEventCode =
  | "created" | "reopened" | "seen" | "start_error" | "cancelled" | "completed"
  | "queued" | "queued_blocker" | "queued_placement" | "queued_workspace" | "queued_request_gate"
  | "blocker_added" | "blocker_resolved" | "blocker_cancelled" | "recovery_checkpoint" | "recovery_attempted"
  | "review" | "review_accepted" | "review_rework" | "parked" | "needs_user" | "decision_recorded"
  | "pr_observed" | "pr_merged" | "pr_conflict" | "lifecycle_observed" | "run_started" | "run_failed" | "run_finished"
  | (string & {});

export interface TodoJourneyEventParams {
  error?: string;
  reason?: string;
  done_by?: string;
  done_reason?: string;
  queue_key?: string;
  queue_reason?: string;
  attempts?: number;
  blocker_kind?: string;
  target_ref?: string;
  machine_id?: string;
  session_id?: string;
  boot_epoch?: string;
  round?: number;
  verdict?: string;
  note?: string;
  waiting_on?: string;
  source?: string;
  question?: string;
  choice?: string;
  pr_title?: string;
  pr_state?: string;
  checks?: string;
  review?: string;
  user_check?: boolean;
  lifecycle_state?: string;
  review_count?: number;
  review_interval_sec?: number;
}

export interface TodoJourneyEvent {
  id: string;
  at: string;
  category: "lifecycle" | "queue" | "blocker" | "recovery" | "supervision" | "pr" | "run" | (string & {});
  code: TodoJourneyEventCode;
  params: TodoJourneyEventParams;
  ref?: string;
  url?: string;
  deep_link?: string;
}

export type TodoJourneyAction = "recipient_invalid" | "expired" | "verify_work" | "answer_decision" | "unblock" | "recheck_stale" | "review_wait" | "monitor_running" | "start_or_plan" | "closed" | (string & {});
export type TodoJourneyTarget = "verification" | "decision" | "blockers" | "wait" | "agents" | "plan" | undefined;

export interface TodoJourneyProgress {
  stage?: string;
  stage_kind?: string;
  stage_done: boolean;
  runs: { total: number; active: number; unreleased?: number; succeeded: number; failed: number };
  reviews: number;
  decisions: number;
}

export interface TodoAdaptiveVisual {
  view: UIView;
  summary: string;
  stale: boolean;
  updated_at: string;
  sensitivity: "sensitive" | "non_sensitive" | (string & {});
}

export type TodoJourneyFreshnessSource = "pr_status" | "external_run" | "blocker_resolved" | "machine_online" | (string & {});

/** Public sidecar shape only: the server's fingerprint and raw payload deliberately have no client fields. */
export interface TodoJourneyFreshnessSignal {
  source_kind: TodoJourneyFreshnessSource;
  source_ref: string;
  summary: string;
  observed_at: string;
  material_changed_at: string;
}

export interface TodoJourney {
  todo_id: string;
  title: string;
  events: TodoJourneyEvent[];
  count: number;
  lifecycle: {
    state?: "active" | "needs_recheck" | "expired" | "recipient_invalid" | (string & {});
    last_reviewed_at?: string;
    review_count: number;
    review_at?: string;
    expires_at?: string;
    review_interval_sec?: number;
  };
  progress: TodoJourneyProgress;
  next_action: {
    action: TodoJourneyAction;
    reason: string;
    target?: TodoJourneyTarget;
    since?: string;
    age_seconds: number;
    ref?: string;
    wait?: { reason?: string; target?: string; wake_at?: string; until?: string };
  };
  graph: {
    nodes: { id: string; kind: "todo" | "conversation" | "pr" | "session" | (string & {}); label: string; status?: string; deep_link?: string }[];
    edges: { from: string; to: string; relation: "part_of" | "after" | "split_from" | "merged_into" | "origin" | "pr" | "run" | (string & {}) }[];
    truncated: boolean;
  };
  history_limits: string[];
  adaptive_visual?: TodoAdaptiveVisual;
  /** Undefined means omitted for a nonfull role, an old server or degraded sidecar; [] is a successful empty read. */
  freshness_signals?: TodoJourneyFreshnessSignal[];
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function normalizeEvent(value: unknown): TodoJourneyEvent | null {
  if (!isRecord(value) || typeof value.id !== "string" || typeof value.at !== "string" || typeof value.code !== "string") return null;
  return {
    id: value.id,
    at: value.at,
    code: value.code,
    category: typeof value.category === "string" ? value.category : "lifecycle",
    params: (isRecord(value.params) ? value.params : {}) as TodoJourneyEventParams,
    ...(typeof value.ref === "string" ? { ref: value.ref } : {}),
    ...(typeof value.url === "string" ? { url: value.url } : {}),
    ...(typeof value.deep_link === "string" ? { deep_link: value.deep_link } : {}),
  };
}

function normalizeAdaptiveVisual(value: unknown): TodoAdaptiveVisual | undefined {
  if (!isRecord(value) || !isRecord(value.view) || !Array.isArray(value.view.sections) || typeof value.summary !== "string" ||
    !value.summary.trim() || typeof value.stale !== "boolean" || typeof value.updated_at !== "string" || typeof value.sensitivity !== "string") return undefined;
  return { view: value.view as unknown as UIView, summary: value.summary, stale: value.stale, updated_at: value.updated_at, sensitivity: value.sensitivity };
}

function normalizeFreshnessSignals(value: unknown): TodoJourneyFreshnessSignal[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const out = value.map((entry): TodoJourneyFreshnessSignal | null => {
    if (!isRecord(entry) || typeof entry.source_kind !== "string" || typeof entry.source_ref !== "string" ||
      typeof entry.summary !== "string" || !entry.summary.trim() || typeof entry.observed_at !== "string" ||
      typeof entry.material_changed_at !== "string" || !Number.isFinite(Date.parse(entry.observed_at)) ||
      !Number.isFinite(Date.parse(entry.material_changed_at))) return null;
    return { source_kind: entry.source_kind, source_ref: entry.source_ref.trim(), summary: entry.summary.trim(),
      observed_at: entry.observed_at, material_changed_at: entry.material_changed_at };
  }).filter((entry): entry is TodoJourneyFreshnessSignal => entry !== null && entry.source_ref !== "");
  // A malformed nonempty response is unknown, not evidence that no source exists.
  return value.length === 0 || out.length > 0 ? out : undefined;
}

/** Loads the additive journey read model only when the lazy detail section asks for it. */
export async function fetchTodoJourney(id: string, signal?: AbortSignal, manager?: string): Promise<TodoJourney | null> {
  try {
    const raw = await api<unknown>(`/todos/${enc(id)}/journey`, { headers: ownerHeaders(manager), signal });
    if (!isRecord(raw) || typeof raw.todo_id !== "string" || !isRecord(raw.lifecycle) || !isRecord(raw.progress) ||
      !isRecord(raw.progress.runs) || !isRecord(raw.next_action) || typeof raw.next_action.action !== "string" ||
      typeof raw.next_action.reason !== "string" || !isRecord(raw.graph) || !Array.isArray(raw.graph.nodes) || !Array.isArray(raw.graph.edges)) return null;
    const events = Array.isArray(raw.events) ? raw.events.map(normalizeEvent).filter((event): event is TodoJourneyEvent => event !== null) : [];
    const adaptiveVisual = normalizeAdaptiveVisual(raw.adaptive_visual);
    const freshnessSignals = normalizeFreshnessSignals(raw.freshness_signals);
    return {
      todo_id: raw.todo_id,
      title: typeof raw.title === "string" ? raw.title : "",
      events,
      count: events.length,
      lifecycle: raw.lifecycle as TodoJourney["lifecycle"],
      progress: raw.progress as unknown as TodoJourneyProgress,
      next_action: {
        action: raw.next_action.action,
        reason: raw.next_action.reason,
        age_seconds: typeof raw.next_action.age_seconds === "number" ? raw.next_action.age_seconds : 0,
        ...(typeof raw.next_action.target === "string" ? { target: raw.next_action.target as TodoJourneyTarget } : {}),
        ...(typeof raw.next_action.since === "string" ? { since: raw.next_action.since } : {}),
        ...(typeof raw.next_action.ref === "string" ? { ref: raw.next_action.ref } : {}),
        ...(isRecord(raw.next_action.wait) ? { wait: {
          ...(typeof raw.next_action.wait.reason === "string" ? { reason: raw.next_action.wait.reason } : {}),
          ...(typeof raw.next_action.wait.target === "string" ? { target: raw.next_action.wait.target } : {}),
          ...(typeof raw.next_action.wait.wake_at === "string" ? { wake_at: raw.next_action.wait.wake_at } : {}),
          ...(typeof raw.next_action.wait.until === "string" ? { until: raw.next_action.wait.until } : {}),
        } } : {}),
      },
      graph: {
        nodes: raw.graph.nodes as TodoJourney["graph"]["nodes"],
        edges: raw.graph.edges as TodoJourney["graph"]["edges"],
        truncated: raw.graph.truncated === true,
      },
      history_limits: Array.isArray(raw.history_limits) ? raw.history_limits.filter((value): value is string => typeof value === "string") : [],
      ...(adaptiveVisual ? { adaptive_visual: adaptiveVisual } : {}),
      ...(freshnessSignals !== undefined ? { freshness_signals: freshnessSignals } : {}),
    };
  } catch (error) {
    if (error instanceof ApiError && (error.status === 404 || error.status === 501)) return null;
    throw error;
  }
}
