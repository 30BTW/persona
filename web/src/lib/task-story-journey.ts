// The existing TodoJourney wire contract plus #40024's optional additive served Story.
// Older hubs omit story; the Web fallback remains in task-story.ts.
import type { CriterionArtifact } from "./criterion-evidence-wire";
import type { TodoAsk } from "./todos";
import { ApiError, enc } from "./api";
import { ownerHeaders } from "./manager-choice";
import { apiTaskTwin, taskOwnerHeaders } from "./task-twin";

export type TodoJourneyEventCode =
  | "created" | "reopened" | "seen" | "start_error" | "cancelled" | "completed"
  | "queued" | "queued_blocker" | "queued_placement" | "queued_workspace" | "queued_request_gate"
  | "blocker_added" | "blocker_resolved" | "blocker_cancelled"
  | "recovery_checkpoint" | "recovery_attempted"
  | "review" | "review_accepted" | "review_rework" | "parked" | "needs_user" | "decision_recorded"
  | "pr_observed" | "pr_merged" | "pr_conflict" | "lifecycle_observed"
  | "run_started" | "run_failed" | "run_finished" | (string & {});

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
  category: string;
  code: TodoJourneyEventCode;
  params: TodoJourneyEventParams;
  ref?: string;
  url?: string;
  deep_link?: string;
}

export interface TodoJourneyNextAction {
  action: string;
  reason: string;
  target?: string;
  since?: string;
  age_seconds: number;
  ref?: string;
  wait?: { reason?: string; target?: string; wake_at?: string; until?: string };
}

export type TodoStoryVerification = "unknown" | "reported" | "recorded" | "observed" | "verified" | (string & {});

export interface TodoStoryEvidence {
  kind: string;
  ref: string;
  url?: string;
  deep_link?: string;
}

export interface TodoStoryCriterion {
  criterion: string;
  state: "unknown" | "pending" | "unchecked" | "met" | "not_met" | "dropped" | (string & {});
  verification: TodoStoryVerification;
  evidence_text?: string;
  by?: string;
  at?: string;
  change?: string;
  changed_at?: string;
  artifacts?: CriterionArtifact[];
  evidence: TodoStoryEvidence[];
}

export interface TodoStoryChange {
  event_id?: string;
  code: TodoJourneyEventCode;
  at: string;
  params: TodoJourneyEventParams;
  text?: string;
  verification: TodoStoryVerification;
  evidence: TodoStoryEvidence[];
}

export interface TodoStoryBlocker {
  id: string;
  kind: string;
  target_ref: string;
  state: string;
  attempts: number;
  created_at?: string;
  updated_at?: string;
  evidence: TodoStoryEvidence[];
}

export interface TodoStoryDecision {
  id: string;
  question: string;
  choice: string;
  reason?: string;
  source: string;
  created_at?: string;
  in_effect: boolean;
  verification: TodoStoryVerification;
  evidence: TodoStoryEvidence[];
}

export interface TodoStoryPendingDecision {
  ask_id: string;
  asked_at: string;
  ask: TodoAsk;
  questions?: TodoAsk["questions"];
  visual_evidence?: TodoAsk["visual_evidence"];
  evidence: TodoStoryEvidence[];
}

/** Optional additive #40024 projection. Absent on older hubs; no Web status model is derived from it. */
export interface TodoServedStory {
  task: { id: string; title?: string; title_known: boolean; evidence: TodoStoryEvidence[] };
  goal?: { text?: string; known: boolean; evidence: TodoStoryEvidence[] };
  origin?: { known: boolean; reason?: string; trigger_title?: string; request?: { text?: string }; evidence: TodoStoryEvidence[] };
  current: { status: string; delivery_state: string; delivery_at?: string; evidence: TodoStoryEvidence[] };
  next_action: TodoJourneyNextAction & { evidence?: TodoStoryEvidence[] };
  criteria_known: boolean;
  criteria: TodoStoryCriterion[];
  latest_change?: TodoStoryChange | null;
  latest_verified_change?: TodoStoryChange;
  latest_report?: TodoStoryChange;
  blockers_known: boolean;
  blockers: TodoStoryBlocker[];
  pending_decision_known: boolean;
  pending_decision?: TodoStoryPendingDecision | null;
  prior_decisions_known: boolean;
  prior_decisions: TodoStoryDecision[];
  relations?: { from: string; to: string; relation: string; evidence: TodoStoryEvidence[] }[];
  relations_known?: boolean;
  relations_truncated?: boolean;
  as_of: string;
  source_revision: string;
  history_limits: string[];
}

export interface TodoJourney {
  todo_id: string;
  title: string;
  events: TodoJourneyEvent[];
  count: number;
  next_action: TodoJourneyNextAction;
  history_limits: string[];
  story?: TodoServedStory;
}

function record(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? value as Record<string, unknown>
    : undefined;
}

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

function eventOf(value: unknown): TodoJourneyEvent | undefined {
  const raw = record(value);
  if (!raw || text(raw.id) === undefined || text(raw.at) === undefined || text(raw.code) === undefined) return undefined;
  return {
    id: raw.id as string,
    at: raw.at as string,
    category: text(raw.category) ?? "",
    code: raw.code as string,
    params: (record(raw.params) ?? {}) as TodoJourneyEventParams,
    ...(text(raw.ref) !== undefined ? { ref: text(raw.ref) } : {}),
    ...(text(raw.url) !== undefined ? { url: text(raw.url) } : {}),
    ...(text(raw.deep_link) !== undefined ? { deep_link: text(raw.deep_link) } : {}),
  };
}

function storyOf(value: unknown): TodoServedStory | undefined {
  const raw = record(value);
  const task = record(raw?.task);
  const current = record(raw?.current);
  const next = record(raw?.next_action);
  if (!raw || !task || text(task.id) === undefined || !current || text(current.status) === undefined ||
    !next || text(next.action) === undefined || text(next.reason) === undefined) return undefined;
  return raw as unknown as TodoServedStory;
}

/** Keeps malformed history entries out without turning a partially readable response into an empty story. */
export function parseTodoJourney(value: unknown): TodoJourney | undefined {
  const raw = record(value);
  if (!raw || text(raw.todo_id) === undefined || text(raw.title) === undefined || !Array.isArray(raw.events)) return undefined;
  const next = record(raw.next_action);
  if (!next || text(next.action) === undefined || text(next.reason) === undefined) return undefined;
  const story = storyOf(raw.story);
  const nextWire: TodoJourneyNextAction = {
    action: next.action as string,
    reason: next.reason as string,
    target: text(next.target),
    since: text(next.since),
    age_seconds: typeof next.age_seconds === "number" && Number.isFinite(next.age_seconds) ? next.age_seconds : 0,
    ref: text(next.ref),
    wait: record(next.wait) as TodoJourneyNextAction["wait"],
  };
  return {
    todo_id: raw.todo_id as string,
    title: raw.title as string,
    events: raw.events.map(eventOf).filter((event): event is TodoJourneyEvent => event !== undefined),
    count: typeof raw.count === "number" && Number.isFinite(raw.count) ? raw.count : raw.events.length,
    next_action: nextWire,
    history_limits: Array.isArray(raw.history_limits) ? raw.history_limits.filter((item): item is string => typeof item === "string") : [],
    ...(story ? { story } : {}),
  };
}

/** On-demand only. A missing route is distinct from a readable Journey with no material events. */
export async function fetchTodoJourney(todoId: string, manager?: string, signal?: AbortSignal): Promise<TodoJourney | null> {
  const encoded = enc(todoId);
  const headers = manager ? ownerHeaders(manager) : taskOwnerHeaders(encoded);
  try {
    const raw = await apiTaskTwin<unknown>(`/tasks/${encoded}/journey`, `/todos/${encoded}/journey`, {
      signal,
      lane: "background",
      ...(headers ? { headers } : {}),
    });
    return parseTodoJourney(raw) ?? null;
  } catch (error) {
    if (error instanceof ApiError && (error.status === 404 || error.status === 501)) return null;
    throw error;
  }
}
