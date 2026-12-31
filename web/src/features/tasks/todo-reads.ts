import { useCallback, useMemo, useSyncExternalStore } from "react";
import { api, ApiError, credentialOwner, enc, onCredentialChange, subscribeCredentialOwner } from "../../lib/api";
import { defaultManager, sameManager, useKnownDefault, stampedHeaders } from "../../lib/manager-choice";
import { getState } from "../../lib/store";
import type { CriterionStatus, Supervision, TaskReview } from "../../lib/supervision";
import { timeMs } from "../../lib/times";
import { onTodoReadsChanged } from "../../lib/todo-read-changes";
import type { CoreTaskWait } from "../../lib/task-wait-wire";
import type { TodoWait } from "../../lib/todo-wait-wire";
import { isClosedForHistory, type Todo, type TodoAgent } from "../../lib/todos";
import { isLinkedAgentsProjection, taskDetailToTodoRow, taskDomainBackboneEnabled, personalItemToTodo } from "../../lib/todo-domain-wire";
import { apiTaskTwin } from "../../lib/task-twin";
import type { TargetTasksCapability } from "./target-capability";
import type { TaskDetailRow, TaskSummary } from "./types";

type Snapshot<T> = { data?: T; error?: unknown; loading: boolean };
type Loader<T> = (signal: AbortSignal) => Promise<T>;
type Entry<T> = {
  key: string;
  load: Loader<T>;
  listeners: Set<() => void>;
  snapshot: Snapshot<T>;
  controller?: AbortController;
  /** True when an in-flight or scheduled refresh was interrupted on last unsubscribe while keeping cached data. */
  stale?: boolean;
  target?: { id: string; manager?: string };
  /** The version of the card this was last read for, and the readers that name none: with one of those, a page of the task
   *  is open and the detail follows every push; without, the cards alone show it and it follows their version (#39368). */
  version?: string;
  /** Revision token for an unchanged closed Core summary: skips broadcast pushes without stamping `card_version`. */
  pinnedVersion?: string;
  live: number;
  pinned: number;
};

const subscribeAuthOwner = (listener: () => void) =>
  typeof window !== "undefined" && typeof window.addEventListener === "function"
    ? subscribeCredentialOwner(listener)
    : onCredentialChange(listener);

/** Share reads across open surfaces. Only settled results may outlive their last subscriber. */
function createTodoReadCache<T>(maxEntries: number, refreshOnUnchangedRevision = false, stamp = (data: T, _version?: string) => data) {
  const entries = new Map<string, Entry<T>>();
  const pending: Snapshot<T> = { loading: true };
  const idle: Snapshot<T> = { loading: false };
  const dirty = new Set<Entry<T>>();
  let scheduled = false;
  function publish(entry: Entry<T>, snapshot: Snapshot<T>) {
    entry.snapshot = snapshot;
    entry.listeners.forEach((listener) => listener());
  }
  function start(entry: Entry<T>) {
    dirty.delete(entry);
    entry.stale = false;
    const controller = new AbortController();
    const { version } = entry;
    entry.controller?.abort();
    entry.controller = controller;
    publish(entry, { data: entry.snapshot.data, loading: true });
    void entry.load(controller.signal).then(
      (data) => settle({ data: stamp(data, version), loading: false }),
      (error) => settle({ data: entry.snapshot.data, error, loading: false }),
    );
    function settle(snapshot: Snapshot<T>) {
      if (controller.signal.aborted || entry.controller !== controller || entries.get(entry.key) !== entry) return;
      entry.controller = undefined;
      publish(entry, snapshot);
    }
  }
  function trim() {
    for (const [key, entry] of entries) {
      if (entries.size <= maxEntries) break;
      if (!entry.listeners.size) entries.delete(key);
    }
  }
  onTodoReadsChanged((change) => {
    if (change === "detail" && !refreshOnUnchangedRevision) return;
    for (const [key, entry] of entries) {
      const watchVersion = entry.version ?? entry.pinnedVersion;
      if ((change === undefined || change === "detail") && watchVersion && entry.listeners.size && !entry.live) continue;
      if (typeof change === "object" && entry.target && (entry.target.id !== change.id ||
        (change.manager && !sameManager(entry.target.manager, change.manager)))) continue;
      if (change === "reset" || !entry.listeners.size) {
        entry.controller?.abort();
        entry.controller = undefined;
        dirty.delete(entry);
        if (!entry.listeners.size) entries.delete(key);
        else publish(entry, pending);
      } else {
        entry.controller?.abort();
        entry.controller = undefined;
        dirty.add(entry);
      }
    }
    if (scheduled || !dirty.size) return;
    scheduled = true;
    // One write can publish a receipt and refresh the list in the same turn.
    queueMicrotask(() => {
      scheduled = false;
      for (const entry of dirty) if (entry.listeners.size && entries.get(entry.key) === entry) start(entry);
      dirty.clear();
    });
  });
  onCredentialChange(() => {
    for (const entry of entries.values()) {
      entry.controller?.abort();
      entry.controller = undefined;
    }
    dirty.clear();
    entries.clear();
  });
  return function useRead(key: string | undefined, load: Loader<T>, id?: string, manager?: string, version?: string, pinnedVersion?: string) {
    const subscribe = useCallback((listener: () => void) => {
      if (!key) return () => {};
      const existing = entries.get(key);
      const entry: Entry<T> = existing ?? {
        key, load, listeners: new Set<() => void>(), snapshot: pending,
        target: id ? { id, manager } : undefined, version, pinnedVersion, live: 0, pinned: 0,
      };
      entry.load = load;
      entry.listeners.add(listener);
      if (!version && !pinnedVersion) entry.live++;
      if (pinnedVersion) entry.pinned++;
      const changed = !!existing && !!version && version !== existing.version;
      const pinnedChanged = !!existing && (
        (!!pinnedVersion && pinnedVersion !== existing.pinnedVersion) ||
        (!pinnedVersion && !version && entry.pinned === 0 && existing.pinnedVersion !== undefined)
      );
      const needsRestart = !!existing && (entry.snapshot === pending || entry.stale === true) && !entry.controller;
      if (version) entry.version = version;
      if (pinnedVersion) entry.pinnedVersion = pinnedVersion;
      else if (entry.pinned === 0) entry.pinnedVersion = undefined;
      entries.delete(key);
      entries.set(key, entry);
      if (!existing || changed || pinnedChanged || needsRestart) start(entry);
      trim();
      return () => {
        entry.listeners.delete(listener);
        if (!version && !pinnedVersion) entry.live--;
        if (pinnedVersion) entry.pinned--;
        if (!entry.listeners.size) {
          const interrupted = Boolean(entry.controller) || dirty.has(entry) || entry.snapshot.loading;
          if (entry.controller) {
            entry.controller.abort();
            entry.controller = undefined;
          }
          dirty.delete(entry);
          if (entry.snapshot.data == null || entry.snapshot.error) {
            if (entries.get(key) === entry) entries.delete(key);
          } else if (interrupted) {
            // Preserve settled cached data across single-subscriber resubscriptions (such as pinnedVersion or
            // version updates during an in-flight refresh) while resetting loading so closed entries never stay busy.
            entry.snapshot = { data: entry.snapshot.data, loading: false };
            entry.stale = true;
          }
        }
        trim();
      };
    }, [key, load, id, manager, version, pinnedVersion]);
    const snapshot = useCallback(() => key ? entries.get(key)?.snapshot ?? pending : idle, [key]);
    const state = useSyncExternalStore(subscribe, snapshot, snapshot);
    const retry = useCallback(() => {
      const entry = key ? entries.get(key) : undefined;
      if (entry) start(entry);
    }, [key]);
    return { ...state, retry };
  };
}

function useTodoReadOwner() {
  return useSyncExternalStore(subscribeAuthOwner, credentialOwner, credentialOwner);
}

async function fetchTodo(id: string, manager: string | undefined, owner: string, signal?: AbortSignal) {
  const { todo } = await api<{ todo?: Todo }>(`/todos/${enc(id)}`, {
    signal, headers: stampedHeaders(manager), isAuthContextCurrent: () => owner === credentialOwner(),
  });
  return todo;
}

/** A Core detail as the side panel's row. Its wait keeps every task it names beside the first one, so the at-a-glance card can
 *  count them (features/tasks/glance.ts). */
export function coreDetailRow(task: TaskDetailRow): Todo | undefined {
  const row = taskDetailToTodoRow(task);
  if (!row?.wait) return row && { agents: [], ...row };
  // a wait for another task's result names that task in its supervision alone
  const to = row.wait.handoff_todo_id || row.supervision?.state !== "parked" ? undefined : row.supervision.parked?.handoff;
  const wait: TodoWait & Pick<CoreTaskWait, "blocked_by"> = {
    ...row.wait, blocked_by: task.wait?.blocked_by,
    ...(to?.todo_id ? { handoff_todo_id: to.todo_id as TodoWait["handoff_todo_id"], waiting_on: to.title, wake_condition: to.check } : {}),
  };
  return { agents: [], ...row, wait };
}

/** Structural personal-item envelope for the domain detail read (no module import: the no-module guard). */
type PersonalItemAnswer = { item?: Parameters<typeof personalItemToTodo>[0] };

/**
 * Domain-aware detail read (#34745): a row the backbone classified as a Personal item reads the personal module
 * `items/{id}`; every other row reads the Core `/tasks/{id}` twin first with the strict pre-handler N-1 fallback to
 * the legacy `/todos/{id}` envelope. The capability gate keeps pre-contract hubs on the legacy transport directly.
 */
async function fetchTodoByDomain(id: string, manager: string | undefined, owner: string, signal?: AbortSignal): Promise<Todo | undefined> {
  const options = {
    signal,
    headers: stampedHeaders(manager),
    isAuthContextCurrent: () => owner === credentialOwner(),
  };
  if (!taskDomainBackboneEnabled(getState().features)) {
    return fetchTodo(id, manager, owner, signal);
  }
  const known = getState().todos.find((t) => t.id === id && (!manager || sameManager(t.manager, manager)));
  if (known?.item_type === "personal" || known?.audience === "human") {
    try {
      const { item } = await api<PersonalItemAnswer>(`/modules/personal-todos/items/${enc(id)}`, options);
      return item ? personalItemToTodo(item, manager) : undefined;
    } catch (error) {
      // A genuinely absent personal route on an older hub falls through to the Core/legacy twin below.
      if (!(error instanceof ApiError) || error.status !== 404) throw error;
    }
  }
  if (signal?.aborted || owner !== credentialOwner()) return undefined;
  const body = await apiTaskTwin<unknown>(
    `/tasks/${enc(id)}`,
    `/todos/${enc(id)}`,
    options,
  );
  const envelope = body as { task?: TaskDetailRow; todo?: Todo };
  if (envelope.task) return coreDetailRow(envelope.task);
  return envelope.todo;
}

async function readTodo(id: string, manager: string | undefined, owner: string, signal: AbortSignal) {
  const todo = await fetchTodoByDomain(id, manager, owner, signal);
  if (owner !== credentialOwner() || todo?.id !== id) return null;
  return manager && todo.manager !== manager ? { ...todo, manager } : todo;
}

export type LegacyTaskDetail = Readonly<Pick<Todo, "id" | "title" | "notes" | "done_at"> & { manager: string }>;

/** Read the display fields for one legacy task. The caller owns the read's lifetime. */
export async function readLegacyTaskDetail(target: TargetTasksCapability, id: string, signal?: AbortSignal): Promise<LegacyTaskDetail | null> {
  if (target.status !== "confirmed_legacy") return null;
  const { manager } = target;
  const owner = credentialOwner();
  const todo = await fetchTodo(id, manager, owner, signal);
  if (signal?.aborted || owner !== credentialOwner()) return null;
  if (todo?.id !== id || (todo.manager && todo.manager !== manager)) {
    throw new Error("Unexpected identity in legacy task detail response");
  }
  return { id, manager, title: todo.title, notes: todo.notes, done_at: todo.done_at };
}

const useDetailRead = createTodoReadCache<Todo | null>(64, true, (todo, version) => todo && version ? { ...todo, card_version: version } : todo);

/** Revision token for a closed Core summary row so TaskPanel skips broadcast detail reloads while it stays unchanged. */
export function closedCoreDetailVersion(row: Todo | undefined): string | undefined {
  if (!row || row.core_summary !== true || !isClosedForHistory(row)) return undefined;
  const stateRevision = (row as Todo & Pick<TaskSummary, "state_revision">).state_revision;
  if (!row.updated_at && stateRevision === undefined) return undefined;
  return JSON.stringify([
    row.phase ?? "",
    stateRevision ?? "",
    row.updated_at ?? "",
    row.done_at ?? "",
    row.cancelled_at ?? "",
    row.reopened_at ?? "",
    row.seen_at ?? "",
    row.title ?? "",
    row.done_by ?? "",
    row.done_reason ?? "",
    row.cancelled_reason ?? "",
    row.failed_start_superseded ?? "",
  ]);
}

/** The API is relative to this document's hub. An unstamped link retains the hub's ownership routing. `version`: a card's
 *  own (`Todo.card_version`), which alone then says when the task is read again; a page of the task names none.
 *  `pinnedVersion`: a revision token for an unchanged closed Core summary row (skips broadcast pushes without stamping
 *  `card_version`). */
export function useTodoDetail(id?: string, manager?: string, version?: string, pinnedVersion?: string) {
  const owner = useTodoReadOwner();
  const fallback = useKnownDefault() || defaultManager();
  const load = useCallback((signal: AbortSignal) => id ? readTodo(id, manager, owner, signal) : Promise.resolve(null), [id, manager, owner]);
  return useDetailRead(id ? JSON.stringify([owner, manager ?? "", manager ? "" : fallback, id]) : undefined, load, id, manager, version, pinnedVersion);
}

/** Another task as it was just read, so that a link to it opens; undefined while it is being read, when it is gone and
 *  when it cannot be read. */
export function useReachableTask(id?: string, manager?: string): Todo | undefined {
  const { data, error } = useTodoDetail(id, manager);
  return id && !error && data ? data : undefined;
}

function mergeProjectedReviews(projected: TaskReview[] | undefined, full: TaskReview[] | undefined) {
  if (!projected?.length || !full?.length) return projected ?? full;
  // The projection keeps at most two ledger entries, identified by their exact review timestamps.
  const byTime = new Map(projected.map((review) => [review.at, review]));
  const reviews = full.map((review) => {
    const latest = byTime.get(review.at);
    if (!latest) return review;
    byTime.delete(review.at);
    const checks = latest.checks?.map((check) => ({
      ...review.checks?.find((previous) => previous.criterion === check.criterion),
      ...check,
    }));
    return { ...review, ...latest, checks: checks ?? review.checks };
  });
  return [...reviews, ...byTime.values()];
}

function mergeProjectedCriterion(projected: CriterionStatus, full: CriterionStatus | undefined): CriterionStatus {
  const merged = { ...full, ...projected };
  if (!full?.artifacts?.length) return merged;
  // The projection supplies one anonymous stale marker. Keep the known artifacts and the current aggregate.
  if (projected.artifacts?.length) {
    merged.artifacts = full.artifacts.some((artifact) => artifact.stale)
      ? full.artifacts : [...full.artifacts, ...projected.artifacts];
  } else {
    merged.artifacts = full.artifacts.map((artifact) => artifact.stale ? { ...artifact, stale: false } : artifact);
  }
  return merged;
}

function mergeProjectedSupervision(row: Supervision | undefined, full: Supervision | undefined): Supervision | undefined {
  if (!row || !full) return row;
  const criteria = new Map(full.criteria?.map((criterion) => [criterion.criterion, criterion]));
  const progress = row.progress;
  return {
    ...full,
    ...row,
    // For the same report, prefer the detail fields because the list may shorten the text.
    progress: progress?.at && progress.at === full.progress?.at
      ? { ...progress, ...full.progress }
      : progress ?? full.progress,
    criteria: row.criteria?.map((criterion) => mergeProjectedCriterion(criterion, criteria.get(criterion.criterion))) ?? full.criteria,
    reviews: mergeProjectedReviews(row.reviews, full.reviews),
    parked: row.parked ?? (row.state === "parked" ? full.parked : undefined),
  };
}

function mergeDetailAgents(fullAgents: readonly TodoAgent[] | undefined, projectedAgents: readonly TodoAgent[] | undefined): TodoAgent[] | undefined {
  if (!projectedAgents?.length) return fullAgents as TodoAgent[] | undefined;
  if (!fullAgents?.length) return projectedAgents as TodoAgent[];
  const seen = new Set(fullAgents.map((a) => `${a.machine_id}\0${a.session_id}`));
  const extra = projectedAgents.filter((a) => !seen.has(`${a.machine_id}\0${a.session_id}`));
  return extra.length ? [...fullAgents, ...extra] : (fullAgents as TodoAgent[]);
}

const SUMMARY_DETAIL_FIELDS = [
  "plan_id", "images", "delivery", "check", "result_report",
  "stage", "stage_kind", "stage_done", "pr_url", "pr_status", "other_prs",
  "covered_by", "covered_by_title", "parent_title", "prerequisites",
  "prerequisite_blockers", "after", "thread", "responsible", "spaces", "delivery_gate",
] as const;

const SUMMARY_ACTIVE_DETAIL_FIELDS = ["start_error", "orphaned"] as const;

function preserveSummaryDetailFields(row: Todo, full: Todo, phaseMoved: boolean, rowIsNewer: boolean): Partial<Todo> {
  const preserved: Partial<Todo> = {};
  const sameWaitState = !rowIsNewer && !phaseMoved;
  if (sameWaitState && row.wait) {
    if (
      full.wait
      && row.wait.kind === full.wait.kind
      && (!row.wait.handoff_todo_id || !full.wait.handoff_todo_id || row.wait.handoff_todo_id === full.wait.handoff_todo_id)
    ) {
      preserved.wait = { ...full.wait, ...row.wait };
    }
    if (!Object.prototype.hasOwnProperty.call(row, "primary_wait") && full.primary_wait !== undefined) {
      preserved.primary_wait = full.primary_wait;
    }
  }
  const copy = (keys: readonly (keyof Todo)[]) => {
    for (const key of keys) {
      if (!Object.prototype.hasOwnProperty.call(row, key) && full[key] !== undefined) {
        (preserved as Record<string, unknown>)[key] = full[key];
      }
    }
  };
  copy(SUMMARY_DETAIL_FIELDS);
  if (!phaseMoved) copy(SUMMARY_ACTIVE_DETAIL_FIELDS);
  return preserved;
}

/** Keep the list's confirmed changes visible while a detail read catches up. */
export function todoWithDetail(row: Todo, detail: Snapshot<Todo | null>): Todo;
export function todoWithDetail(row: Todo | undefined, detail: Snapshot<Todo | null>): Todo | undefined;
export function todoWithDetail(row: Todo | undefined, detail: Snapshot<Todo | null>): Todo | undefined {
  const full = detail.data;
  if (!row || !full) return full ?? row;
  const rowIsNewer = timeMs(row.updated_at) > timeMs(full.updated_at);
  // a card whose version moved is about to be read again: until then the list's row is the newer one
  const reread = !!row.card_version && row.card_version !== full.card_version;
  const staleDecision = row.phase === "pending_review" && (full.ask?.outcome === "decide" || full.ask?.delivery === "blocked");
  const phaseMoved = row.core_summary === true && (
    staleDecision ||
    (row.phase !== undefined && full.phase !== undefined && row.phase !== full.phase) ||
    (row.ask_pending !== true && full.ask !== undefined)
  );
  if (!detail.loading && !detail.error && !rowIsNewer && !reread && !phaseMoved) return full;
  const listCloseGuardAuthoritative = row.close_guard !== undefined || row.close_guard_known === true || row.view !== undefined;
  const preservedCloseGuard = listCloseGuardAuthoritative ? {} : { close_guard: full.close_guard };
  const hasAgents = Object.prototype.hasOwnProperty.call(row, "agents");
  const projectedAgents = isLinkedAgentsProjection(row.agents);
  const bareCoreSummary = row.core_summary === true && row.notes === undefined && row.card_version === undefined;
  const rowAgentsAuthoritative = !projectedAgents && !bareCoreSummary && (
    row.core_summary === true ? row.agents !== undefined : hasAgents
  );
  const preservedAgents = rowAgentsAuthoritative ? {} : { agents: mergeDetailAgents(full.agents, row.agents) };
  // Only a Core task summary (`taskSummaryToTodo` row) structurally omits the detail-only decision fields, so it
  // inherits the detail's while a background refresh is in flight and the owner's card does not flicker away and back.
  // A row that carries the fields (detail, card or legacy) states their absence itself: a legacy `/todos?fields=list`
  // row can also hold a phase and no notes preview, but its omission is authoritative. An explicit own undefined is a
  // confirmed clear (reconcileTodoAnswerRow, DecisionLater.saved), and the summary's ask_pending disproves an ask when
  // absent; a pending_review (user_check) summary also disproves a stale needs_user/blocked decision ask.
  const has = (key: "ask" | "decision_review" | "decision_later") => Object.prototype.hasOwnProperty.call(row, key);
  const summaryOnly = row.core_summary === true && row.phase !== undefined && row.notes === undefined
    && row.card_version === undefined && row.notes_preview === undefined;
  const decision = summaryOnly
    ? {
        ask: has("ask") || row.ask_pending !== true || staleDecision ? row.ask : full.ask,
        decision_review: has("decision_review") || staleDecision ? row.decision_review : full.decision_review,
        decision_later: has("decision_later") || staleDecision ? row.decision_later : full.decision_later,
      }
    : { ask: row.ask, decision_review: row.decision_review, decision_later: row.decision_later };
  if (row.notes !== undefined) {
    return rowIsNewer
      ? (rowAgentsAuthoritative ? row : { ...row, ...preservedAgents })
      : { ...row, ...preservedCloseGuard, ...preservedAgents, ...decision, supervision: full.supervision };
  }
  const mergedSupervision = rowIsNewer || phaseMoved ? mergeProjectedSupervision(row.supervision, full.supervision) : full.supervision;
  const supervision = phaseMoved && row.phase !== "needs_you" && !row.supervision?.state && mergedSupervision?.state === "needs_user"
    ? { ...mergedSupervision, state: undefined }
    : mergedSupervision;
  const summaryDetail = summaryOnly ? preserveSummaryDetailFields(row, full, phaseMoved, rowIsNewer) : {};
  return {
    ...row,
    manager: row.manager ?? full.manager,
    notes: full.notes,
    brief: full.brief ?? row.brief,
    lineage: full.lineage ?? row.lineage,
    planned_run: full.planned_run,
    ...summaryDetail,
    ...preservedCloseGuard,
    ...preservedAgents,
    ...decision,
    supervision,
  };
}

const useSearchRead = createTodoReadCache<Map<string, string>>(1);
const useHistorySearchRead = createTodoReadCache<Map<string, string>>(4);

function noteKey(todo: Pick<Todo, "manager" | "id">, fallback: string) {
  return JSON.stringify([todo.manager || fallback, todo.id]);
}

type TodoNotesAnswer = { todos: Pick<Todo, "id" | "manager" | "notes">[] };

/** Read the normal bounded window once for search, then fetch missing full notes individually. */
export function useTodoSearchNotes(todos: readonly Todo[], searching: boolean) {
  const owner = useTodoReadOwner();
  const fallback = useKnownDefault() || defaultManager();
  const auth = useCallback(() => owner === credentialOwner(), [owner]);
  const projected = useMemo(() => searching ? todos.filter((todo) => todo.notes === undefined && todo.notes_preview) : [], [todos, searching]);
  const load = useCallback(async (signal: AbortSignal) => {
    const options = { signal, isAuthContextCurrent: auth };
    const query = { closed_limit: "50" };
    // Strict domain backbone: the legacy bulk `fields=notes` projection has no `/tasks` summary twin (TaskSummary
    // carries no notes). Return an empty window so every projected row is resolved individually through the domain
    // detail reads below (`/tasks/{id}` or the personal item), which do carry full notes.
    if (taskDomainBackboneEnabled(getState().features)) {
      return new Map<string, string>();
    }
    async function readWindow() {
      if (getState().features.includes("todo_list_notes")) {
        try {
          return await api<TodoNotesAnswer>("/todos", { ...options, query: { ...query, fields: "notes" } });
        } catch (error) {
          if (signal.aborted || owner !== credentialOwner() || !(error instanceof ApiError) || error.status !== 400 || error.code !== "invalid_todo_fields") throw error;
        }
      }
      if (signal.aborted || owner !== credentialOwner()) throw new DOMException("aborted", "AbortError");
      return api<TodoNotesAnswer>("/todos", { ...options, query });
    }
    const answer = await readWindow();
    return new Map((answer.todos ?? []).map((todo) => [noteKey(todo, fallback), todo.notes ?? ""]));
  }, [auth, fallback, owner]);
  const { data: windowNotes, error, loading } = useSearchRead(projected.length ? JSON.stringify([owner, fallback]) : undefined, load);
  const windowFailed = !windowNotes && !loading && error !== undefined;
  const missing = useMemo(() => {
    if (windowNotes) return projected.filter((todo) => !windowNotes.has(noteKey(todo, fallback)));
    // Search beyond the previews even if the bounded read fails.
    return windowFailed ? projected : [];
  }, [projected, windowNotes, fallback, windowFailed]);
  const loadOlder = useCallback(async (signal: AbortSignal) => {
    const notes = new Map<string, string>();
    for (let offset = 0; offset < missing.length && !signal.aborted && owner === credentialOwner(); offset += 4) {
      await Promise.all(missing.slice(offset, offset + 4).map(async ({ id, manager }) => {
        if (signal.aborted || owner !== credentialOwner()) return;
        const todo = await readTodo(id, manager, owner, signal).catch(() => null);
        if (todo && !signal.aborted && owner === credentialOwner()) notes.set(noteKey({ id, manager }, fallback), todo.notes ?? "");
      }));
    }
    return notes;
  }, [missing, owner, fallback]);
  const historyKey = missing.length ? JSON.stringify([owner, missing.map((todo) => noteKey(todo, fallback))]) : undefined;
  const { data: olderNotes } = useHistorySearchRead(historyKey, loadOlder);
  return useCallback((todo: Todo) => {
    const key = noteKey(todo, fallback);
    return todo.notes ?? windowNotes?.get(key) ?? olderNotes?.get(key) ?? todo.notes_preview ?? "";
  }, [fallback, windowNotes, olderNotes]);
}
