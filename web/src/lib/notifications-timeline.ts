// Pure unified Notifications / Needs you inbox timeline projection.
// Aggregates notify_user records, scheduled-task pushes/runs, cross-direction needs_user to-do decisions,
// and pending + resolved interactions in reverse chronological order with backend-truthful status and
// zero double-counting. Kept off the first screen (imported only by the lazy /notifications page).
import { conversationPage } from "./conversation-page";
import { conversationTitle } from "./conversations";
import { sessionTitle } from "./format";
import { homeNeedsYouDecisions } from "./home-needs-you";
import type { Route } from "./router";
import type { Run } from "./routines";
import { decisionDismissed, latestReview, reviewState } from "./supervision";
import { isCancelled, openAsk, type Todo } from "./todos";
import type { Interaction, Machine, Session } from "./types";

export type AssistantNotificationAckState = "unhandled" | "handled";

export interface AssistantNotificationAck {
  state: AssistantNotificationAckState | (string & {});
  at?: string;
}

export interface AssistantNotification {
  id: string;
  kind: "notify_user" | "routine_push" | (string & {});
  source?: string;
  title: string;
  body?: string;
  at: string;
  machine_id?: string;
  session_id?: string;
  conversation_title?: string;
  todo_id?: string;
  task_id?: string;
  task_title?: string;
  run_id?: string;
  run_status?: "ok" | "failed" | "skipped" | (string & {});
  space?: string;
  held?: boolean;
  held_reason?: string;
  ack?: AssistantNotificationAck;
}

export interface InteractionHistoryResolution {
  answered_by?: string;
  allow?: boolean;
  option?: string;
  answers?: Record<string, string>;
  reason?: string;
  dismiss?: boolean;
}

/** Who answered a card, as the manager recorded it when it took the answer (interactions.answered_via, #22663). */
export interface InteractionAnsweredVia {
  /** device | extension | token (the hub token or a pairing code: no device) | channel (a chat channel's button). */
  kind: string;
  device_id?: string;
  /** The device's name when it answered. */
  device?: string;
  platform?: string;
  role?: string;
  extension?: string;
  channel?: string;
  owner?: boolean;
}

export interface InteractionHistoryRecord {
  interaction: Interaction;
  status: string;
  resolution?: InteractionHistoryResolution;
  resolved_at?: string;
  reanswerable?: boolean;
  ended_by?: string;
  answered_via?: InteractionAnsweredVia;
}

export type UnifiedNotificationKind = "notify_user" | "needs_user" | "interaction" | "routine_push";
export type UnifiedNotificationStatus = "unhandled" | "replied";
export type UnifiedNotificationFilter = "unhandled" | "replied" | "all";
export type UnifiedNotificationTypeFilter = "all" | UnifiedNotificationKind;

export type UnifiedNotificationLinkKind = "conversation" | "session" | "todo" | "request";

export interface UnifiedNotificationLink {
  kind: UnifiedNotificationLinkKind;
  route: Route;
}

export type UnifiedNotificationOutcomeKind =
  | "answered"
  | "answered_by_assistant"
  | "allowed"
  | "declined"
  | "resolved"
  | "expired"
  | "cancelled"
  | "dismissed"
  | "accepted"
  | "done"
  | "rework"
  | "ongoing"
  | "handled";

export interface UnifiedNotificationItem {
  id: string;
  kind: UnifiedNotificationKind;
  status: UnifiedNotificationStatus;
  title: string;
  summary?: string;
  at: string;
  sourceLabel?: string;
  interactionKind?: "permission" | "question";
  runStatus?: "ok" | "failed" | "skipped";
  held?: boolean;
  heldReason?: string;
  outcomeKind?: UnifiedNotificationOutcomeKind;
  outcomeText?: string;
  /** Where a card was answered (a device, an extension, a chat channel); absent for older cards and answers given for the user. */
  answeredVia?: InteractionAnsweredVia;
  primaryLink?: UnifiedNotificationLink;
  secondaryLink?: UnifiedNotificationLink;
  ackId?: string;
  canAck?: boolean;
}

export type HeldReasonKey =
  | "held_reason_not_owner_action"
  | "held_reason_quote_unverified"
  | "held_reason_quote_used"
  | "held_reason_briefing"
  | "held_reason_silent"
  | "held_reason_dedup_12h"
  | "held_reason_fragment_batch"
  | "held_reason_immersive"
  | "held_reason_quiet"
  | "held_reason_deep_deferred"
  | "held_reason_generic";

/** Maps a held notification's wire held_reason to a localized plain-language notifications.* key. */
export function notificationHeldReasonKey(held: boolean | undefined, reason: string | undefined): HeldReasonKey | undefined {
  if (!held) return undefined;
  switch (reason?.trim()) {
    case "decision_gate_not_owner_action":
      return "held_reason_not_owner_action";
    case "decision_gate_quote_unverified":
      return "held_reason_quote_unverified";
    case "decision_gate_quote_used":
      return "held_reason_quote_used";
    case "ln_p1_held":
      return "held_reason_briefing";
    case "ln_p2_silent":
      return "held_reason_silent";
    case "ln_dedup_12h":
      return "held_reason_dedup_12h";
    case "attn_fragment_batch":
      return "held_reason_fragment_batch";
    case "attn_immersive_held":
      return "held_reason_immersive";
    case "attn_quiet_held":
      return "held_reason_quiet";
    case "attn_deep_deferred":
      return "held_reason_deep_deferred";
    default:
      return "held_reason_generic";
  }
}

export interface UnifiedNotificationCounts {
  unhandled: number;
  replied: number;
  all: number;
  byKind: Record<UnifiedNotificationKind, number>;
}

export interface BuildUnifiedNotificationsInput {
  notifications: readonly AssistantNotification[];
  pendingInteractions: readonly Interaction[];
  interactionHistory: readonly InteractionHistoryRecord[];
  todos: readonly Todo[];
  conversations?: readonly Session[];
  agentSessions?: readonly Session[];
  machines?: readonly Machine[];
  directionNames?: ReadonlyMap<string, string>;
  assistantMachineId?: string;
  assistantMainId?: string;
  manager?: string;
  ackSupported?: boolean;
}

/** Converts `/assistant/runs` into fallback notification records when connected to an older hub without `/assistant/notifications`. */
export function runsToFallbackNotifications(runs: readonly Run[]): AssistantNotification[] {
  const out: AssistantNotification[] = [];
  for (const r of runs) {
    const extra = r as Run & { condition_skipped?: boolean; ended?: boolean };
    if (!r.id || r.owner_skipped || r.quiet || extra.condition_skipped || extra.ended) continue; // quiet: nothing to report (#20495)
    if (!r.session_id && r.status !== "failed") continue;
    out.push({
      id: `run:${r.id}`,
      kind: "routine_push",
      source: "schedule_run",
      title: r.title,
      body: r.error || undefined,
      at: r.at || r.due || "",
      machine_id: r.machine_id,
      session_id: r.session_id,
      task_id: r.ref_id,
      task_title: r.title,
      run_id: r.id,
      run_status: r.status,
      ack: { state: "unhandled" },
    });
  }
  return out;
}

function parseTimestamp(ts: string | undefined): number {
  if (!ts) return Number.NEGATIVE_INFINITY;
  const parsed = Date.parse(ts);
  return Number.isNaN(parsed) ? Number.NEGATIVE_INFINITY : parsed;
}

function machineLabel(machines: readonly Machine[] | undefined, mid: string | undefined): string | undefined {
  if (!mid || !machines?.length) return undefined;
  return machines.find((m) => m.id === mid)?.name?.trim() || undefined;
}

function findConversation(conversations: readonly Session[] | undefined, sid: string | undefined): Session | undefined {
  if (!sid || !conversations?.length) return undefined;
  return conversations.find((c) => c.session_id === sid);
}

function findAgentSession(sessions: readonly Session[] | undefined, mid: string | undefined, sid: string | undefined): Session | undefined {
  if (!sid || !sessions?.length) return undefined;
  return sessions.find((s) => s.session_id === sid && (!mid || s.machine_id === mid));
}

function isAssistantConversation(
  sid: string | undefined,
  mid: string | undefined,
  conversations: readonly Session[] | undefined,
  assistantMainId: string | undefined,
  assistantMachineId: string | undefined,
  agentSession: Session | undefined,
): boolean {
  if (!sid) return false;
  if (assistantMainId && sid === assistantMainId) return true;
  if (findConversation(conversations, sid)) return true;
  if (agentSession?.assistant) return true;
  if (!agentSession && assistantMachineId && mid === assistantMachineId) return false;
  return false;
}

function interactionTitle(ix: Interaction): string {
  const firstQuestion = ix.questions?.[0];
  const header = firstQuestion?.header?.trim();
  const question = firstQuestion?.question?.trim();
  if (header) return header;
  if (question) return question;
  if (ix.tool_name?.trim()) return ix.tool_name.trim();
  return "";
}

function interactionSummary(ix: Interaction): string | undefined {
  const firstQuestion = ix.questions?.[0];
  if (firstQuestion?.question?.trim() && firstQuestion.question.trim() !== interactionTitle(ix)) {
    return firstQuestion.question.trim();
  }
  if (ix.tool_input && typeof ix.tool_input === "object") {
    const input = ix.tool_input as Record<string, unknown>;
    for (const key of ["command", "description", "file_path", "path", "url", "prompt"]) {
      const value = input[key];
      if (typeof value === "string" && value.trim()) return value.trim();
    }
  }
  return undefined;
}

function formatResolutionAnswer(res: InteractionHistoryResolution | undefined): string | undefined {
  if (!res) return undefined;
  if (res.option?.trim()) return res.option.trim();
  if (res.answers && typeof res.answers === "object") {
    const vals = Object.values(res.answers)
      .map((v) => v?.trim())
      .filter((v): v is string => Boolean(v));
    if (vals.length > 0) return vals.join(", ");
  }
  if (res.reason?.trim()) return res.reason.trim();
  return undefined;
}

function interactionOutcome(rec: InteractionHistoryRecord): { kind: UnifiedNotificationOutcomeKind; text?: string } {
  const status = rec.status?.toLowerCase() ?? "";
  if (status === "expired") return { kind: "expired" };
  if (status === "cancelled" || status === "canceled") return { kind: "cancelled" };
  if (rec.resolution?.dismiss) return { kind: "dismissed", text: rec.resolution.reason?.trim() || undefined };
  const answer = formatResolutionAnswer(rec.resolution);
  if (answer) {
    return {
      kind: rec.resolution?.answered_by === "assistant" ? "answered_by_assistant" : "answered",
      text: answer,
    };
  }
  if (typeof rec.resolution?.allow === "boolean" && !rec.resolution.answered_by) {
    return { kind: rec.resolution.allow ? "allowed" : "declined" };
  }
  return { kind: "resolved" };
}

function interactionLink(
  ix: Interaction,
  pending: boolean,
  conversations: readonly Session[] | undefined,
  agentSessions: readonly Session[] | undefined,
  assistantMainId: string | undefined,
  assistantMachineId: string | undefined,
  manager: string | undefined,
): UnifiedNotificationLink | undefined {
  const agentSession = findAgentSession(agentSessions, ix.machine_id, ix.session_id);
  const conv = findConversation(conversations, ix.session_id);
  if (ix.session_id && isAssistantConversation(ix.session_id, ix.machine_id, conversations, assistantMainId, assistantMachineId, agentSession)) {
    const space = conv?.space || agentSession?.space;
    return {
      kind: "conversation",
      route: space
        ? { name: "track", slug: space, sid: ix.session_id }
        : conversationPage(ix.session_id, ix.machine_id, ix.manager || manager, undefined, Boolean(ix.machine_id)),
    };
  }
  if (ix.machine_id && ix.session_id) {
    return {
      kind: "session",
      route: { name: "session", mid: ix.machine_id, sid: ix.session_id },
    };
  }
  if (pending && ix.id) {
    return { kind: "request", route: { name: "request", id: ix.id } };
  }
  return undefined;
}

function todoDirectionName(
  todo: Todo,
  directionNames: ReadonlyMap<string, string> | undefined,
  conversations: readonly Session[] | undefined,
): string | undefined {
  const explicit = todo.effective_direction_name?.trim();
  if (explicit) return explicit;
  const id = todo.effective_direction_id?.trim() || todo.direction_id?.trim() || todo.supervision?.supervisor?.trim() || todo.origin?.trim() || "";
  if (!id) return undefined;
  const cached = directionNames?.get(id)?.trim();
  if (cached) return cached;
  const conv = findConversation(conversations, id);
  return conv ? conversationTitle(conv) : undefined;
}

function todoOutcome(todo: Todo): UnifiedNotificationOutcomeKind {
  if (isCancelled(todo)) return "cancelled";
  if (decisionDismissed(todo)) return "dismissed";
  const latest = latestReview(todo.supervision)?.verdict;
  if (latest === "accepted") return "accepted";
  if (latest === "rework") return "rework";
  if (todo.done_at) return "done";
  const state = todo.supervision?.state;
  if (state === "pending_review" || state === "user_check" || state === "parked") return "ongoing";
  return "resolved";
}

function normalizeRunStatus(status: string | undefined): "ok" | "failed" | "skipped" | undefined {
  if (status === "ok" || status === "failed" || status === "skipped") return status;
  return undefined;
}

export function buildUnifiedNotifications(input: BuildUnifiedNotificationsInput): {
  items: UnifiedNotificationItem[];
  counts: UnifiedNotificationCounts;
} {
  const {
    notifications,
    pendingInteractions,
    interactionHistory,
    todos,
    conversations,
    agentSessions,
    machines,
    directionNames,
    assistantMachineId,
    assistantMainId,
    manager,
    ackSupported = true,
  } = input;

  const items: UnifiedNotificationItem[] = [];

  // 1. Pending interactions (already filtered to user-visible cards).
  const pendingInteractionIds = new Set<string>();
  for (const ix of pendingInteractions) {
    if (!ix.id || pendingInteractionIds.has(ix.id)) continue;
    pendingInteractionIds.add(ix.id);
    const agentSession = findAgentSession(agentSessions, ix.machine_id, ix.session_id);
    const conv = findConversation(conversations, ix.session_id);
    const sourceLabel =
      (conv ? conversationTitle(conv) : undefined) ||
      (agentSession ? sessionTitle(agentSession) : undefined) ||
      machineLabel(machines, ix.machine_id);
    items.push({
      id: `ix:${ix.id}`,
      kind: "interaction",
      status: "unhandled",
      title: interactionTitle(ix),
      summary: interactionSummary(ix),
      at: ix.created_at || "",
      sourceLabel,
      interactionKind: ix.kind === "question" ? "question" : "permission",
      primaryLink: interactionLink(ix, true, conversations, agentSessions, assistantMainId, assistantMachineId, manager),
    });
  }

  // 2. Resolved interaction history (deduplicated against pending interaction IDs).
  const seenHistoryIds = new Set<string>();
  for (const rec of interactionHistory) {
    const ix = rec.interaction;
    if (!ix?.id || pendingInteractionIds.has(ix.id) || seenHistoryIds.has(ix.id)) continue;
    seenHistoryIds.add(ix.id);
    const agentSession = findAgentSession(agentSessions, ix.machine_id, ix.session_id);
    const conv = findConversation(conversations, ix.session_id);
    const sourceLabel =
      (conv ? conversationTitle(conv) : undefined) ||
      (agentSession ? sessionTitle(agentSession) : undefined) ||
      machineLabel(machines, ix.machine_id);
    const outcome = interactionOutcome(rec);
    items.push({
      id: `ix:${ix.id}`,
      kind: "interaction",
      status: "replied",
      title: interactionTitle(ix),
      summary: interactionSummary(ix),
      at: rec.resolved_at || ix.created_at || "",
      sourceLabel,
      interactionKind: ix.kind === "question" ? "question" : "permission",
      outcomeKind: outcome.kind,
      outcomeText: outcome.text,
      answeredVia: rec.answered_via,
      primaryLink: interactionLink(ix, false, conversations, agentSessions, assistantMainId, assistantMachineId, manager),
    });
  }

  // 3. Cross-direction needs_user to-do decisions (open + resolved, matching homeNeedsYouDecisions).
  const openDecisions = homeNeedsYouDecisions(todos);
  const openDecisionIds = new Set<string>();
  for (const todo of openDecisions) {
    openDecisionIds.add(todo.id);
    const ask = openAsk(todo);
    const review = latestReview(todo.supervision);
    const todoRoute: Route = { name: "todos", id: todo.id, ...(todo.manager ? { manager: todo.manager } : {}) };
    const originLink: UnifiedNotificationLink | undefined = todo.origin
      ? {
          kind: "conversation",
          route: conversationPage(todo.origin, assistantMachineId, todo.manager || manager, undefined, Boolean(assistantMachineId)),
        }
      : undefined;
    items.push({
      id: `todo:${todo.id}`,
      kind: "needs_user",
      status: "unhandled",
      title: todo.title,
      summary: ask?.question?.trim() || ask?.verdict?.trim() || review?.reason?.trim() || review?.note?.trim() || undefined,
      at: ask?.asked_at || review?.at || todo.updated_at || todo.created_at,
      sourceLabel: todoDirectionName(todo, directionNames, conversations),
      primaryLink: { kind: "todo", route: todoRoute },
      secondaryLink: originLink,
    });
  }

  for (const todo of todos) {
    if (openDecisionIds.has(todo.id)) continue;
    const reviews = todo.supervision?.reviews ?? [];
    const lastNeedsUserReview = [...reviews].reverse().find((r) => r.verdict === "needs_user");
    const hadNeedsUser = Boolean(lastNeedsUserReview || todo.decision_review?.dismissal_id);
    if (!hadNeedsUser) continue;
    // Exclude items still pending under agent_asks or held for_briefing — only resolved/answered ones belong in Replied.
    const resolved =
      Boolean(todo.done_at) ||
      isCancelled(todo) ||
      decisionDismissed(todo) ||
      (reviewState(todo) !== "needs_user" && Boolean(reviews.at(-1)));
    if (!resolved) continue;
    const latest = latestReview(todo.supervision);
    const todoRoute: Route = { name: "todos", id: todo.id, ...(todo.manager ? { manager: todo.manager } : {}) };
    const originLink: UnifiedNotificationLink | undefined = todo.origin
      ? {
          kind: "conversation",
          route: conversationPage(todo.origin, assistantMachineId, todo.manager || manager, undefined, Boolean(assistantMachineId)),
        }
      : undefined;
    items.push({
      id: `todo:${todo.id}`,
      kind: "needs_user",
      status: "replied",
      title: todo.title,
      summary: lastNeedsUserReview?.reason?.trim() || lastNeedsUserReview?.note?.trim() || latest?.note?.trim() || undefined,
      at: latest?.at || todo.done_at || todo.cancelled_at || todo.updated_at || todo.created_at,
      sourceLabel: todoDirectionName(todo, directionNames, conversations),
      outcomeKind: todoOutcome(todo),
      primaryLink: { kind: "todo", route: todoRoute },
      secondaryLink: originLink,
    });
  }

  // 4. Persisted notify_user alerts and scheduled-task push/run records.
  const seenNotifIds = new Set<string>();
  for (const rec of notifications) {
    if (!rec.id || seenNotifIds.has(rec.id)) continue;
    seenNotifIds.add(rec.id);
    const kind: UnifiedNotificationKind = rec.kind === "routine_push" ? "routine_push" : "notify_user";
    const conv = findConversation(conversations, rec.session_id);
    const agentSession = findAgentSession(agentSessions, rec.machine_id, rec.session_id);
    const sourceLabel =
      rec.task_title?.trim() ||
      rec.conversation_title?.trim() ||
      (conv ? conversationTitle(conv) : undefined) ||
      (agentSession ? sessionTitle(agentSession) : undefined) ||
      machineLabel(machines, rec.machine_id);
    const sessionLink: UnifiedNotificationLink | undefined = rec.session_id
      ? {
          kind: "conversation",
          route: rec.space
            ? { name: "track", slug: rec.space, sid: rec.session_id }
            : conversationPage(rec.session_id, rec.machine_id || assistantMachineId, manager, undefined, Boolean(rec.machine_id || assistantMachineId)),
        }
      : undefined;
    const todoLink: UnifiedNotificationLink | undefined = rec.todo_id
      ? { kind: "todo", route: { name: "todos", id: rec.todo_id, ...(manager ? { manager } : {}) } }
      : undefined;
    const handled = rec.ack?.state === "handled";
    items.push({
      id: `ntf:${rec.id}`,
      kind,
      status: handled ? "replied" : "unhandled",
      title: rec.title?.trim() || rec.task_title?.trim() || rec.conversation_title?.trim() || "",
      summary: rec.body?.trim() || undefined,
      at: rec.at || "",
      sourceLabel,
      runStatus: normalizeRunStatus(rec.run_status),
      held: Boolean(rec.held),
      heldReason: rec.held ? rec.held_reason?.trim() || undefined : undefined,
      outcomeKind: handled ? "handled" : undefined,
      primaryLink: sessionLink ?? todoLink,
      secondaryLink: sessionLink && todoLink ? todoLink : undefined,
      ackId: rec.id,
      canAck: ackSupported,
    });
  }

  // Strict reverse-chronological sort with deterministic ID tie-break.
  items.sort((a, b) => parseTimestamp(b.at) - parseTimestamp(a.at) || b.id.localeCompare(a.id));

  const counts: UnifiedNotificationCounts = {
    unhandled: 0,
    replied: 0,
    all: items.length,
    byKind: {
      notify_user: 0,
      needs_user: 0,
      interaction: 0,
      routine_push: 0,
    },
  };
  for (const item of items) {
    if (item.status === "unhandled") counts.unhandled++;
    else counts.replied++;
    counts.byKind[item.kind]++;
  }

  return { items, counts };
}

export function filterUnifiedNotifications(
  items: readonly UnifiedNotificationItem[],
  statusFilter: UnifiedNotificationFilter,
  typeFilter: UnifiedNotificationTypeFilter = "all",
): UnifiedNotificationItem[] {
  return items.filter((item) => {
    if (statusFilter !== "all" && item.status !== statusFilter) return false;
    if (typeFilter !== "all" && item.kind !== typeFilter) return false;
    return true;
  });
}
