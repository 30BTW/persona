import { t } from "../i18n";
import { isInternalPrerequisiteHandoff, isNotStartedTask, unmetPrerequisiteIds, type RunningItem, type RunningTask } from "./assistant-entries";
import { backgroundWorkLine, type BackgroundWork } from "./background-work";
import { startInFlight, type TaskPlan } from "./feed";
import { activityOf } from "./format";
import { taskMeter } from "./task-cards";
import { triage } from "./todo-triage";
import { waitReason } from "./todo-wait-reason";
import { isCancelled, makeSessionLookup, mostUrgentAgent, todoStatus, type SessionLookup, type Todo } from "./todos";
import type { TodoWaitKind, TodoWaitPRBlocker } from "./todo-wait-wire";
import type { PlanInfo, PlanStep, PlanStepStatus, Session } from "./types";

export type RunningTrayMode = "overview" | "details";

export const RUNNING_TRAY_MODE_KEY = "persona.assistant.runningTrayMode";

const EXTERNAL_WAIT_KINDS = new Set<TodoWaitKind>([
  "person_reply",
  "merge_review",
  "pr_merge",
  "external_event",
  "date",
  "todo_handoff",
  "usage_limit",
  "parked",
]);

const EXTERNAL_REPO_GATE_STATES = new Set<string>([
  "awaiting_review",
  "checks_pending",
  "ready",
  "blocked_conflict",
  "blocked_changes",
  "blocked_ci",
]);

const NON_QUEUED_STATUSES = new Set<string>([
  "needs_you",
  "interrupted",
  "failed",
  "usage_limit",
  "done",
]);

const MAX_SUMMARY_LEN = 96;
const MAX_OVERVIEW_PLAN_ITEMS = 12;
const PLAN_STEP_STATUSES = new Set<PlanStepStatus>(["pending", "in_progress", "done", "skipped", "failed"]);

/** Patterns that look like raw internal IDs we should never surface in concise user-facing summaries. */
const RAW_ID_PATTERN = /\b(?:ses_[a-zA-Z0-9_-]{4,}|agy-[a-zA-Z0-9_-]{4,}|todo_[a-zA-Z0-9_-]{6,}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b/gi;

export interface OverviewAgentLink {
  machineId: string;
  sessionId: string;
  live: boolean;
}

export interface OverviewProgress {
  done: number;
  total: number;
  ratio: number;
  source: "children" | "steps";
}

export interface OverviewStep {
  todoId: string;
  title: string;
  state: "done" | "working" | "queued" | "waiting" | "open";
  statusText?: string;
  waitingOnTitles: string[];
  agent?: OverviewAgentLink;
}

export interface OverviewGroup {
  key: string;
  todoId: string;
  title: string;
  isConcern: boolean;
  hasActiveAgent: boolean;
  queued: boolean;
  externalWaiting: boolean;
  waitingOnTitles: string[];
  progress?: OverviewProgress;
  summary?: string;
  agent?: OverviewAgentLink;
  steps: OverviewStep[];
  /** Live checklist steps from the bound active agent when there are no `part_of` child to-dos. */
  planItems?: PlanStep[];
}

export interface OverviewStandaloneAgent {
  key: string;
  session: Session;
  activity?: BackgroundWork;
}

export interface RunningOverview {
  active: OverviewGroup[];
  queued: OverviewGroup[];
  external: OverviewGroup[];
  standaloneAgents: OverviewStandaloneAgent[];
  notStarted: RunningTask[];
}

export interface BuildRunningOverviewInput {
  running: readonly RunningItem[];
  shelved?: readonly RunningItem[];
  todos: readonly Todo[];
  sessions: readonly Session[];
  plans?: Record<string, TaskPlan>;
  now?: number;
}

export interface QueuedRunningTask {
  item: Extract<RunningItem, { kind: "task" }>;
  waitingOnTitles: string[];
  waitingAfter?: string;
}

export interface RunningDetailsPartition {
  working: RunningItem[];
  queued: QueuedRunningTask[];
  notStarted: RunningTask[];
}

/** Reads the persisted running-tray view mode from localStorage, defaulting to "details" for backward compatibility. */
export function loadRunningTrayMode(): RunningTrayMode {
  try {
    if (typeof localStorage === "undefined") return "details";
    return localStorage.getItem(RUNNING_TRAY_MODE_KEY) === "overview" ? "overview" : "details";
  } catch {
    return "details";
  }
}

/** Persists the user's preferred running-tray view mode to localStorage without throwing in restricted environments. */
export function saveRunningTrayMode(mode: RunningTrayMode): void {
  try {
    if (typeof localStorage === "undefined") return;
    localStorage.setItem(RUNNING_TRAY_MODE_KEY, mode);
  } catch {
    // Ignore storage errors (private browsing / quota exceeded).
  }
}

/**
 * Resolves the highest open ancestor to-do ID along the `part_of` chain.
 * Returns undefined for top-level items, broken parent links, closed-only parents, self-references, or cycles.
 */
export function resolveTopLevelOpenTodoId(id: string, byId: ReadonlyMap<string, Todo>): string | undefined {
  const start = byId.get(id);
  if (!start?.part_of || start.part_of === id || !byId.has(start.part_of)) return undefined;
  const visited = new Set<string>([id]);
  let current: string | undefined = start.part_of;
  let highestOpen: string | undefined;
  while (current) {
    if (visited.has(current)) return undefined;
    visited.add(current);
    const node = byId.get(current);
    if (!node) break;
    if (!node.done_at && !isCancelled(node)) highestOpen = current;
    const next = node.part_of;
    if (!next || next === current || !byId.has(next)) break;
    current = next;
  }
  return highestOpen;
}

/** Collapses multi-line or raw markdown text into a clean single-line summary without exposing raw session IDs. */
export function sanitizeOneLine(raw: string | undefined): string | undefined {
  if (!raw) return undefined;
  const lines = raw.split(/\r?\n/);
  for (const line of lines) {
    const cleaned = line
      .replace(/^\s*(?:#{1,6}\s+|[-*•]\s+|\d+[.)]\s+)/, "")
      .replace(RAW_ID_PATTERN, "")
      .replace(/\s+/g, " ")
      .trim();
    if (!cleaned) continue;
    if (cleaned.length <= MAX_SUMMARY_LEN) return cleaned;
    return `${cleaned.slice(0, MAX_SUMMARY_LEN - 1).trimEnd()}…`;
  }
  return undefined;
}

function isTodoDone(todo: Todo): boolean {
  return Boolean(todo.done_at) || todo.view?.section === "done";
}

function findBestAgentLink(todo: Todo, lookup: SessionLookup): OverviewAgentLink | undefined {
  const valid = (todo.agents ?? []).filter((a) => !a.dismissed_at && !a.start_error && a.machine_id && a.session_id);
  if (!valid.length) return undefined;

  const urgent = mostUrgentAgent({ ...todo, agents: valid }, lookup);
  if (urgent?.agent) {
    const live = Boolean(lookup(urgent.agent.machine_id, urgent.agent.session_id));
    return { machineId: urgent.agent.machine_id, sessionId: urgent.agent.session_id, live };
  }

  // Prefer active non-released agents first, then fall back to most recently linked historical agent.
  const sorted = [...valid].sort((a, b) => {
    const aReleased = a.released_at ? 1 : 0;
    const bReleased = b.released_at ? 1 : 0;
    if (aReleased !== bReleased) return aReleased - bReleased;
    const aTime = Date.parse(a.linked_at) || 0;
    const bTime = Date.parse(b.linked_at) || 0;
    return bTime - aTime;
  });
  const chosen = sorted[0];
  return {
    machineId: chosen.machine_id,
    sessionId: chosen.session_id,
    live: Boolean(lookup(chosen.machine_id, chosen.session_id)),
  };
}

function extractPlanItems(plan: PlanInfo | undefined): PlanStep[] {
  if (!plan?.items?.length) return [];
  const out: PlanStep[] = [];
  for (const item of plan.items) {
    if (out.length >= MAX_OVERVIEW_PLAN_ITEMS) break;
    if (!item || typeof item.text !== "string") continue;
    const text = item.text.trim();
    if (!text || !PLAN_STEP_STATUSES.has(item.status)) continue;
    out.push({ text, status: item.status });
  }
  return out;
}

function liveLeadSession(todo: Todo, lookup: SessionLookup): Session | undefined {
  const valid = (todo.agents ?? []).filter((a) => !a.dismissed_at && !a.start_error && !a.released_at);
  const urgent = mostUrgentAgent({ ...todo, agents: valid }, lookup);
  if (urgent?.session) return urgent.session;
  for (const agent of valid) {
    const s = lookup(agent.machine_id, agent.session_id);
    if (s) return s;
  }
  return undefined;
}

function todoHasActiveAgent(todo: Todo, runningItem: Extract<RunningItem, { kind: "task" }> | undefined, lookup: SessionLookup): boolean {
  if (isTodoDone(todo) || isCancelled(todo)) return false;
  if (todo.view?.reason === "queued") return false;
  if (runningItem?.activity) return true;
  if (runningItem?.status === "working") return true;
  for (const agent of todo.agents ?? []) {
    if (agent.dismissed_at || agent.released_at || agent.start_error) continue;
    const session = lookup(agent.machine_id, agent.session_id);
    if (session && (activityOf(session) === "working" || session.starting)) return true;
  }
  return false;
}

/** Returns clean, deduplicated titles of unmet prerequisite to-dos blocking `todo`. */
export function unmetPrerequisiteTitles(todo: Todo, byId: ReadonlyMap<string, Todo>): string[] {
  if (isTodoDone(todo) || isCancelled(todo)) return [];
  const titles: string[] = [];
  const seen = new Set<string>();
  const add = (title: string | undefined) => {
    const clean = sanitizeOneLine(title);
    if (!clean || seen.has(clean)) return;
    seen.add(clean);
    titles.push(clean);
  };

  const depIds = todo.prerequisite_blockers ?? todo.after ?? [];
  for (const depId of depIds) {
    const dep = byId.get(depId);
    if (!dep || isTodoDone(dep) || isCancelled(dep)) continue;
    add(dep.title);
  }
  for (const blocker of todo.active_blockers ?? []) {
    if (blocker.target_title) add(blocker.target_title);
  }
  if (!titles.length && isInternalPrerequisiteHandoff(todo, byId) && todo.wait?.waiting_on) {
    add(todo.wait.waiting_on);
  }
  return titles;
}

function hasUnmetPrerequisites(todo: Todo, byId: ReadonlyMap<string, Todo>): boolean {
  return unmetPrerequisiteIds(todo, byId).length > 0 || unmetPrerequisiteTitles(todo, byId).length > 0;
}

/** Formats unmet prerequisite titles into a concise single-line waiting hint. */
export function formatWaitingAfter(titles: readonly string[]): string | undefined {
  if (!titles.length) return undefined;
  if (titles.length === 1) return t("assistant-tasks.overview_waiting_after", { title: titles[0] });
  return t("assistant-tasks.overview_waiting_after_more", { title: titles[0], count: titles.length - 1 });
}

function prBlockerText(blocker: TodoWaitPRBlocker): string {
  switch (blocker) {
    case "conflicts":
      return t("assistant-tasks.pr_blocker_conflicts");
    case "changes_requested":
      return t("assistant-tasks.pr_blocker_changes_requested");
    case "checks_failing":
      return t("assistant-tasks.pr_blocker_checks_failed");
    case "checks_pending":
      return t("assistant-tasks.pr_blocker_checks_pending");
    case "review_required":
      return t("assistant-tasks.pr_blocker_review_required");
  }
}

function externalPrOrWaitSummary(todo: Todo): string | undefined {
  if (todo.wait?.pr_blockers?.length) {
    return prBlockerText(todo.wait.pr_blockers[0]);
  }
  const gate = todo.repo_gate?.state;
  if (gate === "blocked_conflict") return t("assistant-tasks.pr_blocker_conflicts");
  if (gate === "blocked_changes") return t("assistant-tasks.pr_blocker_changes_requested");
  if (gate === "blocked_ci") return t("assistant-tasks.pr_blocker_checks_failed");
  if (gate === "awaiting_review") return t("assistant-tasks.pr_blocker_review_required");
  if (gate === "checks_pending") return t("assistant-tasks.pr_blocker_checks_pending");
  if (gate === "ready") return t("assistant-tasks.todo_waiting_merge");

  const prs = [todo.pr_status, ...(todo.other_prs ?? [])].filter((p): p is NonNullable<Todo["pr_status"]> => Boolean(p && p.state === "open"));
  for (const pr of prs) {
    if (pr.conflicts) return t("assistant-tasks.pr_blocker_conflicts");
    if (pr.review === "changes_requested") return t("assistant-tasks.pr_blocker_changes_requested");
    if (pr.checks === "failure") return t("assistant-tasks.pr_blocker_checks_failed");
    if (pr.review === "required") return t("assistant-tasks.pr_blocker_review_required");
    if (pr.checks === "pending") return t("assistant-tasks.pr_blocker_checks_pending");
    return t("assistant-tasks.todo_waiting_merge");
  }

  if (todo.wait?.reason) return sanitizeOneLine(todo.wait.reason);
  if (todo.supervision?.parked?.reason) return sanitizeOneLine(todo.supervision.parked.reason);
  if (todo.wait?.kind === "merge_review") return t("assistant-tasks.pr_blocker_review_required");
  if (todo.wait?.kind === "pr_merge") return t("assistant-tasks.todo_waiting_merge");
  if (todo.supervision?.state === "parked") return t("assistant-tasks.review_parked");
  if (todo.supervision?.state === "pending_review") return t("assistant-tasks.review_pending");
  return undefined;
}

function isNeedsStartTodo(todo: Todo, plans?: Record<string, TaskPlan>): boolean {
  if (todo.view?.reason === "steps_proposed") return true;
  if (todo.plan_id && plans?.[todo.plan_id]?.state === "open") return true;
  return false;
}

function planTaskQueue(todo: Todo, plans?: Record<string, TaskPlan>): { key?: string; reason: string } | undefined {
  if (!plans) return undefined;
  const matchInPlan = (plan: TaskPlan | undefined) => {
    if (!plan || plan.state !== "started") return undefined;
    for (const task of plan.tasks) {
      if (task.todo_id !== todo.id || task.error || !task.queue || task.queue.claimed) continue;
      if (task.queue.reason?.trim() || task.queue.key?.trim()) return task.queue;
    }
    return undefined;
  };
  if (todo.plan_id) return matchInPlan(plans[todo.plan_id]);
  for (const plan of Object.values(plans)) {
    const found = matchInPlan(plan);
    if (found) return found;
  }
  return undefined;
}

function hasLegacyExternalAgentBlock(todo: Todo, lookup?: SessionLookup): boolean {
  if (!lookup) return false;
  for (const agent of todo.agents ?? []) {
    if (agent.dismissed_at || agent.released_at || agent.start_error) continue;
    const session = lookup(agent.machine_id, agent.session_id);
    if (session?.work?.phase === "blocked" && session.work.on === "external") return true;
  }
  return false;
}

function isShelvedTodo(
  todo: Todo,
  runningItem: Extract<RunningItem, { kind: "task" }> | undefined,
  lookup: SessionLookup,
  shelvedIds?: ReadonlySet<string>,
  now = Date.now(),
): boolean {
  if (shelvedIds?.has(todo.id)) return true;
  if (runningItem) return false;
  return triage(todo, lookup, now).section === "shelved";
}

function isExternallyWaitingTodo(
  todo: Todo,
  byId: ReadonlyMap<string, Todo>,
  lookup?: SessionLookup,
  now = Date.now(),
): boolean {
  if (isTodoDone(todo) || isCancelled(todo) || todo.view?.reason === "queued") return false;
  if (hasLegacyExternalAgentBlock(todo, lookup)) return true;
  if (todo.supervision?.state === "parked" || Boolean(todo.supervision?.parked)) return true;
  if (todo.supervision?.state === "pending_review") return true;
  if (todo.pr_status?.state === "open") return true;
  if (todo.other_prs?.some((p) => p.state === "open")) return true;
  if (todo.repo_gate?.state && EXTERNAL_REPO_GATE_STATES.has(todo.repo_gate.state)) return true;
  if (todo.view?.section === "can_wait") return true;
  if (isInternalPrerequisiteHandoff(todo, byId)) return false;
  if (todo.wait && EXTERNAL_WAIT_KINDS.has(todo.wait.kind)) return true;
  if (todo.view?.section === "waiting") return true;
  if (todo.wait == null && lookup && todoStatus(todo, lookup) === "waiting" && waitReason(todo, lookup, undefined, now) === "external") {
    return true;
  }
  return false;
}

export interface QueuedCheckOptions {
  runningItem?: Extract<RunningItem, { kind: "task" }>;
  byId: ReadonlyMap<string, Todo>;
  lookup: SessionLookup;
  plans?: Record<string, TaskPlan>;
  shelvedIds?: ReadonlySet<string>;
  now?: number;
}

/**
 * Classifies whether an open to-do is natively Queued in the In progress drawer:
 * open, no active running agent, not waiting for the user to click Start (`needs_start`),
 * not parked / externally waiting / shelved, and either waiting on unmet prerequisites,
 * queued on an execution slot (`PlanTask.queue` or `view.reason === "queued"`), or a non-external `waiting` status.
 * A bare `not_started` to-do nobody dispatched is Not started, not Queued (#7552).
 */
export function isQueuedTodo(todo: Todo, { runningItem, byId, lookup, plans, shelvedIds, now }: QueuedCheckOptions): boolean {
  if (isTodoDone(todo) || isCancelled(todo)) return false;
  if (todoHasActiveAgent(todo, runningItem, lookup)) return false;
  if (isNeedsStartTodo(todo, plans)) return false;
  if (isExternallyWaitingTodo(todo, byId, lookup, now)) return false;
  if (isShelvedTodo(todo, runningItem, lookup, shelvedIds, now)) return false;

  const status = runningItem?.status ?? todoStatus(todo, lookup);
  if (NON_QUEUED_STATUSES.has(status)) return false;

  if (hasUnmetPrerequisites(todo, byId)) return true;
  if (todo.view?.reason === "queued") return true;
  if (planTaskQueue(todo, plans)) return true;
  if (plans && startInFlight(todo, plans)) return false;
  // A concern without a queue signal tracks a matter; it is not waiting for a slot.
  if (todo.kind === "concern") return false;
  // A bare not_started is a to-do nobody dispatched (todo_create, a leader's piece, one made by hand): it says Not
  // started, not Queued, since nothing will start it (#7552, docs/assistant/unified-entry.md).
  return status === "waiting";
}

function activeActivitySummary(
  todo: Todo,
  runningItem: Extract<RunningItem, { kind: "task" }> | undefined,
  lookup: SessionLookup,
  isChild: boolean,
): string | undefined {
  const progressText = sanitizeOneLine(todo.supervision?.progress?.text);
  if (progressText) return progressText;

  const lead = liveLeadSession(todo, lookup);
  const planCurrent = sanitizeOneLine(lead?.plan?.current);
  if (planCurrent) return planCurrent;

  const bgLine = backgroundWorkLine(runningItem?.activity);
  if (bgLine) return bgLine;

  if (isChild) {
    const cleanTitle = sanitizeOneLine(todo.title);
    if (cleanTitle) return t("assistant-tasks.overview_active_step", { title: cleanTitle });
  }
  return undefined;
}

function deriveStepStatusText(
  todo: Todo,
  state: OverviewStep["state"],
  waitingOnTitles: readonly string[],
  runningItem: Extract<RunningItem, { kind: "task" }> | undefined,
  lookup: SessionLookup,
): string | undefined {
  if (state === "done") return undefined;
  if (state === "working") {
    return activeActivitySummary(todo, runningItem, lookup, false);
  }
  const afterText = formatWaitingAfter(waitingOnTitles);
  if (afterText) return afterText;
  return externalPrOrWaitSummary(todo);
}

function stepOrder(state: OverviewStep["state"]): number {
  switch (state) {
    case "done":
      return 0;
    case "working":
      return 1;
    case "queued":
      return 2;
    case "waiting":
      return 3;
    case "open":
      return 4;
  }
}

/**
 * Partitions In progress Details items into working items, Queued tasks and untouched personal to-dos,
 * preserving order within each group and attaching concise unmet `after` prerequisite hints.
 */
export function partitionRunningDetails({ running, shelved, todos, sessions, plans, now }: BuildRunningOverviewInput): RunningDetailsPartition {
  const byId = new Map<string, Todo>();
  for (const td of todos) byId.set(td.id, td);
  for (const item of running) {
    if (item.kind === "task" && !byId.has(item.todo.id)) byId.set(item.todo.id, item.todo);
  }
  const shelvedIds = new Set<string>();
  for (const item of shelved ?? []) {
    if (item.kind === "task") shelvedIds.add(item.todo.id);
  }
  const lookup = makeSessionLookup([...sessions]);
  const working: RunningItem[] = [];
  const queued: QueuedRunningTask[] = [];
  const notStarted: RunningTask[] = [];

  for (const item of running) {
    if (item.kind === "agent") {
      working.push(item);
      continue;
    }
    const todo = byId.get(item.todo.id) ?? item.todo;
    if (isQueuedTodo(todo, { runningItem: item, byId, lookup, plans, shelvedIds, now })) {
      const waitingOnTitles = unmetPrerequisiteTitles(todo, byId);
      queued.push({
        item,
        waitingOnTitles,
        waitingAfter: formatWaitingAfter(waitingOnTitles),
      });
    } else if (isNotStartedTask(item, byId, plans)) {
      notStarted.push(item);
    } else {
      working.push(item);
    }
  }

  return { working, queued, notStarted };
}

/**
 * Aggregates running tray items by top-level open goal/concern (`part_of`), calculates real child-task or
 * single-agent step progress, derives a sanitized one-line status/blocker summary, separates natively queued
 * work, and separates quiet / externally waiting initiatives into a collapsible group.
 */
export function buildRunningOverview({ running, shelved, todos, sessions, plans, now }: BuildRunningOverviewInput): RunningOverview {
  const byId = new Map<string, Todo>();
  for (const td of todos) byId.set(td.id, td);

  const runningByTodoId = new Map<string, Extract<RunningItem, { kind: "task" }>>();
  const standaloneAgents: OverviewStandaloneAgent[] = [];
  const taskItems: Extract<RunningItem, { kind: "task" }>[] = [];

  for (const item of running) {
    if (item.kind === "agent") {
      standaloneAgents.push({ key: item.key, session: item.session, activity: item.activity });
      continue;
    }
    taskItems.push(item);
    runningByTodoId.set(item.todo.id, item);
    if (!byId.has(item.todo.id)) byId.set(item.todo.id, item.todo);
  }

  const shelvedIds = new Set<string>();
  for (const item of shelved ?? []) {
    if (item.kind === "task") shelvedIds.add(item.todo.id);
  }
  const lookup = makeSessionLookup([...sessions]);

  const notStarted = taskItems.filter((item) => isNotStartedTask(item, byId, plans));
  const notStartedIds = new Set(notStarted.map((item) => item.todo.id));

  // Index all non-cancelled descendant todos under their top-level open goal,
  // excluding inactive/shelved children so Overview and Details share the same entry boundary.
  const descendantsByRoot = new Map<string, Todo[]>();
  for (const td of byId.values()) {
    if (isCancelled(td)) continue;
    if (!isTodoDone(td) && isShelvedTodo(td, runningByTodoId.get(td.id), lookup, shelvedIds, now)) continue;
    const rootId = resolveTopLevelOpenTodoId(td.id, byId);
    if (!rootId || rootId === td.id) continue;
    const list = descendantsByRoot.get(rootId);
    if (list) list.push(td);
    else descendantsByRoot.set(rootId, [td]);
  }

  // Group running task items by their top-level open goal ID, preserving first-seen order.
  const groupBuckets = new Map<string, Extract<RunningItem, { kind: "task" }>[]>();
  for (const item of taskItems) {
    if (notStartedIds.has(item.todo.id)) continue;
    const rootId = resolveTopLevelOpenTodoId(item.todo.id, byId) ?? item.todo.id;
    const bucket = groupBuckets.get(rootId);
    if (bucket) bucket.push(item);
    else groupBuckets.set(rootId, [item]);
  }

  const active: OverviewGroup[] = [];
  const queuedGroups: OverviewGroup[] = [];
  const external: OverviewGroup[] = [];

  for (const [rootId, bucket] of groupBuckets) {
    const rootTodo = byId.get(rootId) ?? bucket[0].todo;
    const children = descendantsByRoot.get(rootId) ?? [];
    const openChildren = children.filter((td) => !isTodoDone(td));

    // Determine whether any task in this group currently has an active running agent.
    const activeChildren = openChildren.filter((td) => todoHasActiveAgent(td, runningByTodoId.get(td.id), lookup));
    const rootActive = todoHasActiveAgent(rootTodo, runningByTodoId.get(rootTodo.id), lookup);
    const hasActiveAgent = rootActive || activeChildren.length > 0;

    // Progress: prefer real child task completion counts; fall back to single-agent step counts and checklist items.
    let progress: OverviewProgress | undefined;
    let planItems: PlanStep[] | undefined;
    if (children.length > 0) {
      const done = children.filter(isTodoDone).length;
      const total = children.length;
      progress = { done, total, ratio: total > 0 ? done / total : 0, source: "children" };
    } else {
      const lead = liveLeadSession(rootTodo, lookup);
      const meter = taskMeter(rootTodo, lead);
      if (meter) {
        progress = { done: meter.value, total: meter.total, ratio: meter.value / meter.total, source: "steps" };
      }
      const extracted = extractPlanItems(lead?.plan);
      if (extracted.length > 0) {
        planItems = extracted;
      }
    }

    // Build expandable steps from child todos.
    const steps: OverviewStep[] = children
      .map((child): OverviewStep => {
        const childRunning = runningByTodoId.get(child.id);
        const done = isTodoDone(child);
        const working = !done && todoHasActiveAgent(child, childRunning, lookup);
        const waitingOnTitles = done ? [] : unmetPrerequisiteTitles(child, byId);
        const stepExternal = !done && !working && isExternallyWaitingTodo(child, byId, lookup, now);
        const stepQueued = !done && !working && !stepExternal && isQueuedTodo(child, { runningItem: childRunning, byId, lookup, plans, shelvedIds, now });
        const state: OverviewStep["state"] = done ? "done" : working ? "working" : stepQueued ? "queued" : stepExternal ? "waiting" : "open";
        return {
          todoId: child.id,
          title: child.title,
          state,
          statusText: deriveStepStatusText(child, state, waitingOnTitles, childRunning, lookup),
          waitingOnTitles,
          agent: findBestAgentLink(child, lookup),
        };
      })
      .sort((a, b) => {
        const orderDiff = stepOrder(a.state) - stepOrder(b.state);
        if (orderDiff !== 0) return orderDiff;
        const aTodo = byId.get(a.todoId);
        const bTodo = byId.get(b.todoId);
        const timeDiff = (Date.parse(aTodo?.created_at ?? "") || 0) - (Date.parse(bTodo?.created_at ?? "") || 0);
        return timeDiff || a.todoId.localeCompare(b.todoId);
      });

    // Collect deduplicated unmet prerequisite titles across open units and root.
    const groupWaitingOnTitles: string[] = [];
    const seenPrereqs = new Set<string>();
    const prereqCandidates = openChildren.length > 0 ? [...openChildren, rootTodo] : [rootTodo];
    for (const td of prereqCandidates) {
      for (const title of unmetPrerequisiteTitles(td, byId)) {
        if (seenPrereqs.has(title)) continue;
        seenPrereqs.add(title);
        groupWaitingOnTitles.push(title);
      }
    }

    // Derive concise one-line status/blocker following strict priority:
    // 1. Active running child/task latest activity
    // 2. Waiting on prerequisite `after` task title
    // 3. External PR waiting / conflict / review state
    // 4. First-line note summary
    let summary: string | undefined;

    for (const child of activeChildren) {
      summary = activeActivitySummary(child, runningByTodoId.get(child.id), lookup, true);
      if (summary) break;
    }
    if (!summary && rootActive) {
      summary = activeActivitySummary(rootTodo, runningByTodoId.get(rootTodo.id), lookup, false);
    }

    if (!summary && groupWaitingOnTitles.length > 0) {
      summary = formatWaitingAfter(groupWaitingOnTitles);
    }

    if (!summary) {
      for (const td of prereqCandidates) {
        summary = externalPrOrWaitSummary(td);
        if (summary) break;
      }
    }

    if (!summary) {
      summary = sanitizeOneLine(rootTodo.notes_preview ?? rootTodo.notes);
      if (!summary) {
        for (const td of openChildren) {
          summary = sanitizeOneLine(td.notes_preview ?? td.notes);
          if (summary) break;
        }
      }
    }

    // Quiet / externally waiting routing: no active agent AND every open unit is externally waiting/parked.
    const trackedChildren = openChildren.filter((child) => !notStartedIds.has(child.id));
    const openUnits = trackedChildren.length > 0 ? trackedChildren : [rootTodo];
    const externalWaiting = !hasActiveAgent && openUnits.every((td) => isExternallyWaitingTodo(td, byId, lookup, now));
    const queued =
      !hasActiveAgent &&
      !externalWaiting &&
      openUnits.some((td) => isQueuedTodo(td, { runningItem: runningByTodoId.get(td.id), byId, lookup, plans, shelvedIds, now })) &&
      openUnits.every(
        (td) =>
          isQueuedTodo(td, { runningItem: runningByTodoId.get(td.id), byId, lookup, plans, shelvedIds, now }) ||
          isExternallyWaitingTodo(td, byId, lookup, now),
      );

    const group: OverviewGroup = {
      key: `overview:${rootId}`,
      todoId: rootId,
      title: rootTodo.title,
      isConcern: rootTodo.kind === "concern",
      hasActiveAgent,
      queued,
      externalWaiting,
      waitingOnTitles: groupWaitingOnTitles,
      progress,
      summary,
      agent: findBestAgentLink(rootTodo, lookup),
      steps,
      ...(planItems ? { planItems } : {}),
    };

    if (externalWaiting) external.push(group);
    else if (queued) queuedGroups.push(group);
    else active.push(group);
  }

  // A personal to-do already accessible inside a visible group has one home in Overview.
  const folded = notStarted.filter((item) => !groupBuckets.has(resolveTopLevelOpenTodoId(item.todo.id, byId) ?? item.todo.id));
  return { active, queued: queuedGroups, external, standaloneAgents, notStarted: folded };
}
