import { api, credentialOwner, errorText, onCredentialChange } from "../../lib/api";
import { resetScopedConversationMemberships as resetScopedConversationMembershipsStore } from "../../lib/task-conversation-memberships";
import { noteScopedConversationTasks, reconcileScopedConversationTasks } from "../../lib/conversation-task-scope";
import { noteItemManager, sameManager, stampedHeaders } from "../../lib/manager-choice";
import { currentRoster } from "../../lib/managers";
import { getState, setClosedHistoryLoading, updateTodoCache, type State } from "../../lib/store";
import { taskInConversation } from "../../lib/task-cards";
import { isClosedForHistory, type Todo } from "../../lib/todos";
import {
  TASK_OWNER_ROWS_HEADER,
  taskDomainBackboneEnabled,
  taskSummaryToTodo,
} from "../../lib/todo-domain-wire";
import { isPreHandlerRouteAbsent } from "../../lib/task-twin";
import { taskConversationFilterEnabled } from "./conversation-filter";
import { isTaskConversationUnavailableError } from "./errors";
import type { TaskSummary } from "./types";

import type { TodoClosedCursor, TodoPageMetadata } from "../../lib/todo-board-wire";

export const TODO_RELATED_CONVERSATION_FEATURE = "todo_related_conversation";

export { forgetScopedTaskMembership } from "../../lib/task-conversation-memberships";
export { invalidateScopedTaskMembership, noteScopedConversationTasks, reconcileScopedConversationTasks, scopedTaskIdsForConversation, subscribeScopedConversationMemberships } from "../../lib/conversation-task-scope";

/**
 * A first-page Core read becomes a complete reread once its cursor reaches the end. Pages are sequential for one
 * popover; matching the expected cursor keeps a late response from an aborted conversation switch from joining the
 * newer run. Legacy pages stay additive because an N-1 server may not have applied the conversation filter.
 */
type AuthoritativeRead = { owner: string; nextCursor: string; ids: Set<string> };
// The latest run stays after its terminal page so a late response from an older walk still fails the identity check.
const authoritativeReads = new Map<string, AuthoritativeRead>();
let authoritativeOwner = credentialOwner();
let olderClosedSeq = 0;

onCredentialChange((nextOwner) => {
  authoritativeOwner = nextOwner;
  authoritativeReads.clear();
});

function authoritativeReadKey(conversationId: string, manager?: string): string {
  return `${manager?.trim() ?? ""}\u0000${conversationId}`;
}

function syncAuthoritativeOwner(): void {
  const current = credentialOwner();
  if (current === authoritativeOwner) return;
  authoritativeOwner = current;
  authoritativeReads.clear();
}

/** Test isolation: forget proved memberships and any incomplete reread. */
export function resetScopedConversationMemberships(): void {
  authoritativeReads.clear();
  resetScopedConversationMembershipsStore();
}

type TodoPageAnswer = TodoPageMetadata & { todos: Todo[] };
/** The strict Core closed page envelope (`GET /tasks?filter=closed`). */
type TaskClosedPageAnswer = { tasks?: TaskSummary[]; next_cursor?: string };
type ClosedHistoryState = Pick<State, "closedCursors" | "closedErrors" | "closedLoading">;

/** The target manager's roster entry, whose own capability is precise in a mixed-version fleet. */
function managerTaskCaps(manager: string | undefined) {
  const id = manager?.trim();
  return id ? currentRoster()?.managers.find((entry) => sameManager(entry.id, id)) : undefined;
}

/**
 * Whether this conversation's history may read the Core `/tasks` domain. The target must have the Core contract and
 * the conversation filter; an unknown roster row falls back to the aggregate hello flags. A manager known to lack
 * either keeps the legacy `/todos` scoped read directly.
 */
export function conversationTasksEnabled(manager: string | undefined): boolean {
  const entry = managerTaskCaps(manager);
  const state = getState();
  if (entry?.tasks_contracts_v1 === false) return false;
  if (entry?.tasks_contracts_v1 !== true &&
      !taskDomainBackboneEnabled(state.features)) return false;
  return taskConversationFilterEnabled(state.features, entry?.online, entry?.tasks_conversation_filter_v1);
}

/** A scoped Core read refused by a manager that ignores `related_conversation_id` (the hub's 409 pre-dispatch gate). */
function isConversationFilterUnavailable(error: unknown): boolean {
  return isTaskConversationUnavailableError(error);
}

/** The row itself names the queried conversation; used for legacy reads whose filter an N-1 server may ignore. */
function namesConversation(todo: Todo, conversationId: string): boolean {
  return taskInConversation(todo, conversationId) || todo.conversation_id === conversationId;
}

/** IDs a legacy scoped answer proves without trusting that the server applied `related_conversation_id`. */
function explicitlyRelatedIds(fetched: readonly Todo[], conversationId: string): string[] {
  return fetched.filter((todo) => namesConversation(todo, conversationId)).map((todo) => todo.id);
}

export function closedHistoryError({ closedCursors, closedErrors, closedLoading }: ClosedHistoryState, manager: string): string | null {
  const cursor = closedCursors[manager];
  const error = closedErrors[manager];
  return !closedLoading && cursor?.has_more && error && error.cursor === cursor.next_cursor ? error.message : null;
}

/**
 * A Core `/tasks` cursor is base64 JSON of `{updated_at, manager, id, owner?}` while the legacy `/todos` cursor is
 * `{created_at, id}`. The dialect is therefore self-describing, which lets a refresh that fell back to the legacy
 * ledger still page its own cursors even when the capability gate advertises the strict domain. A cursor that cannot
 * be decoded keeps the capability-gated transport.
 */
function cursorTransport(cursor: string, domainGate: boolean): "tasks" | "legacy" {
  try {
    const raw = JSON.parse(atob(cursor.replace(/-/g, "+").replace(/_/g, "/"))) as { manager?: unknown; updated_at?: unknown; created_at?: unknown };
    if (typeof raw?.manager === "string" && typeof raw.updated_at === "string") return "tasks";
    if (typeof raw?.created_at === "string") return "legacy";
  } catch {
    // Opaque/non-base64 cursor: fall through to the advertised gate.
  }
  return domainGate ? "tasks" : "legacy";
}

/** Walk a bounded number of pages per manager. A page with only duplicates may lead to an older one. Each cursor
 *  chooses its own transport (strict Core `/tasks?filter=closed` or legacy `/todos`); the conversation-scoped page
 *  below always uses `related_conversation_id`. */
async function readOlderClosed(
  starts: [string, TodoClosedCursor][],
  previousErrors: State["closedErrors"],
  currentIds: () => ReadonlySet<string> | undefined,
  isAuthContextCurrent: () => boolean,
) {
  const cursors: Record<string, TodoClosedCursor> = {};
  const added = new Map<string, Todo>();
  const errors = { ...previousErrors };
  const domainGate = taskDomainBackboneEnabled(getState().features);
  for (const [manager, start] of starts) {
    delete errors[manager];
    const heldPosition = start.next_cursor;
    // A cursor minted by the legacy /todos ledger (created_at dialect) cannot be replayed against /tasks. While the
    // Core capability is live, restart the Core closed window from its first page — but keep the legacy position until
    // that first page is authoritatively honored (the owner_rows header). A server that ignores include=owner_rows
    // (v0.18–v0.22) or a first-page 503/timeout leaves the original legacy walk intact: the position is written
    // back and the error stays visible, so a retry resumes the same recovery and no older row is lost.
    const restart = domainGate && cursorTransport(heldPosition, domainGate) === "legacy";
    let cursor = restart ? "" : heldPosition;
    let coreConfirmed = !restart;
    for (let page = 0; page < 3 && (cursor || (page === 0 && restart)); page++) {
      try {
        const domain = cursorTransport(cursor, domainGate) === "tasks";
        if (domain) {
          // The backbone seeds these cursors from an include=owner_rows closed window; the server binds the cursor to
          // that projection and rejects a replay without the same include.
          let honoredOwnerRows = false;
          const query = new URLSearchParams({ filter: "closed", limit: "50", include: "owner_rows" });
          if (cursor) query.set("cursor", cursor);
          const answer = await api<TaskClosedPageAnswer>(`/tasks?${query}`, {
            headers: stampedHeaders(manager),
            isAuthContextCurrent,
            onResponse: (headers) => { honoredOwnerRows = headers?.get(TASK_OWNER_ROWS_HEADER) === "1"; },
          });
          const known = currentIds();
          if (!known) return;
          if (restart && !coreConfirmed && !honoredOwnerRows) {
            // This server answered the Core list without the owner_rows projection: do not use the page (it omits
            // standalone concern/ask rows), and continue the original legacy walk from its held position.
            cursor = heldPosition;
            continue;
          }
          coreConfirmed = true;
          const before = added.size;
          for (const summary of answer.tasks ?? []) {
            const todo = taskSummaryToTodo(summary);
            if (isClosedForHistory(todo) && !known.has(todo.id) && !added.has(todo.id)) added.set(todo.id, todo);
          }
          cursor = answer.next_cursor || "";
          if (added.size > before) break;
        } else {
          const query = new URLSearchParams({ limit: "50", cursor, fields: "list" });
          const answer = await api<TodoPageAnswer>(`/todos?${query}`, { headers: stampedHeaders(manager), isAuthContextCurrent });
          const known = currentIds();
          if (!known) return;
          const before = added.size;
          for (const todo of answer.todos ?? []) {
            if (isClosedForHistory(todo) && !known.has(todo.id) && !added.has(todo.id)) added.set(todo.id, todo);
          }
          cursor = answer.has_more ? answer.next_cursor || "" : "";
          if (added.size > before) break;
        }
      } catch (reason) {
        if (!currentIds()) return;
        if (restart && !coreConfirmed && isPreHandlerRouteAbsent(reason)) {
          // The Core route is absent before its handler ran on this manager: fall through to the legacy ledger once.
          cursor = heldPosition;
          continue;
        }
        // A transient failure (503/timeout) or a business refusal on the first Core page must not drop the held
        // position: restore it so the next click retries the same recovery and the error remains associated with it.
        if (restart && !coreConfirmed) cursor = heldPosition;
        errors[manager] = { cursor, message: errorText(reason) };
        break;
      }
    }
    // Keep the last successful cursor after a failure and still attempt the other managers.
    cursors[manager] = { next_cursor: cursor, has_more: Boolean(cursor) };
  }
  return { rows: [...added.values()], cursors, errors };
}

/** Extends the bounded list without replacing the hub's board. */
export async function loadOlderClosed(manager?: string) {
  const { closedCursors, closedErrors, closedLoading } = getState();
  if (closedLoading) return;
  const starts = Object.entries(closedCursors).filter(([id, cursor]) =>
    (!manager || id === manager) && cursor.has_more && cursor.next_cursor);
  if (!starts.length) return;
  const owner = credentialOwner();
  const seq = ++olderClosedSeq;
  const isAuthContextCurrent = () => credentialOwner() === owner;
  // A full list refresh or login reset replaces the cursor table, invalidating all older replies.
  const current = () => getState().closedCursors === closedCursors && isAuthContextCurrent();
  setClosedHistoryLoading(true);
  try {
    const history = await readOlderClosed(
      starts,
      closedErrors,
      () => current() ? new Set(getState().todos.map((todo) => todo.id)) : undefined,
      isAuthContextCurrent,
    );
    if (!history || !current()) return;
    for (const todo of history.rows) {
      if (todo.manager) noteItemManager(`/todos/${encodeURIComponent(todo.id)}`, todo.manager);
    }
    updateTodoCache(({ todos, olderClosedTodos }) => ({
      todos: [...todos, ...history.rows],
      olderClosedTodos: [...olderClosedTodos, ...history.rows],
      closedCursors: { ...closedCursors, ...history.cursors },
      closedLoading: false,
      closedErrors: history.errors,
    }));
  } catch (reason) {
    if (!current()) return;
    const message = errorText(reason);
    const errors = { ...closedErrors };
    for (const [m, cursor] of starts) errors[m] = { cursor: cursor.next_cursor, message };
    updateTodoCache(() => ({ closedLoading: false, closedErrors: errors }));
  } finally {
    if (seq === olderClosedSeq && getState().closedLoading && getState().closedCursors === closedCursors) {
      setClosedHistoryLoading(false);
    }
  }
}

/**
 * Loads one page of to-dos scoped to a single conversation without scanning unrelated workspace history.
 *
 * On a hub/manager that advertises `tasks_conversation_filter_v1` the read is the Core
 * `GET /tasks?related_conversation_id=…&filter=closed` page; its cursor already binds the conversation scope. Without
 * the flag the exact legacy `GET /todos?related_conversation_id=…&fields=list` read is used. A capability signal that
 * was stale (a manager reconnects as an older build, or the hub refuses the aggregate filter) permits one identical
 * legacy retry, and only for the first page: a Core cursor cannot be replayed against the legacy ledger. Business
 * refusals and transport failures are never replayed.
 */
export async function loadConversationHistoryPage({
  conversationId,
  manager,
  cursor,
  transport,
  signal,
}: {
  conversationId: string;
  manager?: string;
  cursor?: string;
  /** The transport the previous page used; its cursor cannot be replayed against the other domain. */
  transport?: "tasks" | "legacy";
  signal?: AbortSignal;
}): Promise<{ nextCursor: string; hasMore: boolean; rows: Todo[]; transport?: "tasks" | "legacy" }> {
  const owner = credentialOwner();
  syncAuthoritativeOwner();
  const isAuthContextCurrent = () => credentialOwner() === owner;
  const headers = manager ? stampedHeaders(manager) : undefined;
  const readKey = authoritativeReadKey(conversationId, manager);
  const readLegacy = async () => {
    const query = new URLSearchParams({
      related_conversation_id: conversationId,
      limit: "50",
      fields: "list",
    });
    if (cursor) query.set("cursor", cursor);
    return api<TodoPageAnswer>(`/todos?${query}`, { ...(headers ? { headers } : {}), signal, isAuthContextCurrent });
  };

  let fetched: Todo[];
  let nextCursor: string;
  // A cursor is self-describing (Core keyset JSON has manager+updated_at; legacy has created_at). An explicit
  // transport carries the domain a prior page negotiated (including a stale-capability 409 replay), so its cursor
  // stays on that domain. With no negotiated transport, a legacy-dialect position held while the Core capability is
  // live cannot be replayed against /tasks either: restart the Core walk from its first page and merge by id.
  const capabilityOn = conversationTasksEnabled(manager);
  const dialect = cursor ? cursorTransport(cursor, capabilityOn) : capabilityOn ? "tasks" : "legacy";
  const restartLegacyPosition = !transport && Boolean(cursor) && capabilityOn && dialect === "legacy";
  const explicitLegacy = transport === "legacy";
  const useTasks = transport
    ? transport === "tasks"
    : dialect === "tasks" || restartLegacyPosition;
  const effectiveCursor = restartLegacyPosition ? undefined : cursor;
  // A legacy read is "fixed" only when the Core domain was explicitly tried and refused before dispatch (the 409
  // stale-capability fallback), or the caller already carries a negotiated legacy transport. A legacy read made
  // merely because the capability had not arrived yet stays unnegotiated (undefined), so a later page re-judges once
  // the capability lands and restarts the Core walk instead of paging /todos forever.
  let fixedLegacy = explicitLegacy;
  const startsAuthoritativeRead = useTasks && !effectiveCursor && Boolean(conversationId);
  const previousRun = useTasks && effectiveCursor ? authoritativeReads.get(readKey) : undefined;
  const readRun: AuthoritativeRead | undefined = startsAuthoritativeRead
    ? { owner, nextCursor: "", ids: new Set() }
    : previousRun?.owner === owner && previousRun.nextCursor === effectiveCursor ? previousRun : undefined;
  if (startsAuthoritativeRead && readRun) authoritativeReads.set(readKey, readRun);
  const runIsCurrent = () => readRun !== undefined && authoritativeReads.get(readKey) === readRun;
  if (useTasks) {
    const query = new URLSearchParams({
      related_conversation_id: conversationId,
      filter: "closed",
      limit: "50",
      // The default projection drops independent follows and expired ask rows before the conversation filter, and
      // the server binds the page cursor to this projection. Every page must ask for the same owner rows.
      include: "owner_rows",
    });
    if (effectiveCursor) query.set("cursor", effectiveCursor);
    try {
      const answer = await api<TaskClosedPageAnswer>(`/tasks?${query}`, { ...(headers ? { headers } : {}), signal, isAuthContextCurrent });
      fetched = (answer.tasks ?? []).map((summary) => taskSummaryToTodo(summary));
      nextCursor = answer.next_cursor || "";
    } catch (error) {
      if (startsAuthoritativeRead && runIsCurrent()) authoritativeReads.delete(readKey);
      else if (signal?.aborted && runIsCurrent()) authoritativeReads.delete(readKey);
      if (credentialOwner() !== owner || signal?.aborted) {
        return { nextCursor: "", hasMore: false, rows: [], transport: "tasks" };
      }
      const staleCapability = !effectiveCursor && (isPreHandlerRouteAbsent(error) || isConversationFilterUnavailable(error));
      if (!staleCapability) throw error;
      const answer = await readLegacy();
      fetched = answer.todos ?? [];
      nextCursor = answer.has_more ? answer.next_cursor || "" : "";
      if (credentialOwner() !== owner || signal?.aborted) {
        return { nextCursor: "", hasMore: false, rows: [], transport: "legacy" };
      }
      noteScopedConversationTasks(conversationId, explicitlyRelatedIds(fetched, conversationId));
      noteFetchedRows(fetched);
      mergeFetchedRows(fetched);
      // A Core refusal before dispatch fixes this walk on legacy; later pages carry `transport: "legacy"`.
      return { nextCursor, hasMore: Boolean(nextCursor), rows: fetched, transport: "legacy" };
    }
  } else {
    const answer = await readLegacy();
    fetched = answer.todos ?? [];
    nextCursor = answer.has_more ? answer.next_cursor || "" : "";
    // A legacy read chosen because the capability had not arrived (no negotiated transport) is deliberately not
    // fixed: return undefined so the caller's next page re-judges against the roster once it lands. An explicit
    // `transport: "legacy"` (a prior refusal replay) stays fixed and is echoed unchanged.
    fixedLegacy = explicitLegacy;
  }

  if (credentialOwner() !== owner || signal?.aborted) {
    if (runIsCurrent()) authoritativeReads.delete(readKey);
    return { nextCursor: "", hasMore: false, rows: [], transport: useTasks ? "tasks" : fixedLegacy ? "legacy" : undefined };
  }
  // A negotiated Core filter is authoritative for every returned row; a legacy answer only proves the relations
  // its own fields name because an N-1 server may not have applied the filter.
  const ids = useTasks ? fetched.map((todo) => todo.id) : explicitlyRelatedIds(fetched, conversationId);
  const currentRun = useTasks && runIsCurrent() ? readRun : undefined;
  if (currentRun) {
    for (const id of ids) currentRun.ids.add(id);
    if (nextCursor) {
      // Show this page at once, but keep the previous proved IDs until the whole first-page walk finishes.
      currentRun.nextCursor = nextCursor;
      noteScopedConversationTasks(conversationId, ids);
    } else {
      reconcileScopedConversationTasks(conversationId, currentRun.ids);
      currentRun.nextCursor = "";
    }
  } else if (useTasks && authoritativeReads.has(readKey)) {
    // A newer first page owns this conversation; a late cursor page from the old walk must not join its set.
  } else {
    // A cursor without a tracked first page (or a legacy read) can only add proofs, never replace the set.
    noteScopedConversationTasks(conversationId, ids);
  }
  noteFetchedRows(fetched);
  mergeFetchedRows(fetched);
  const resolvedTransport: "tasks" | "legacy" | undefined = useTasks ? "tasks" : fixedLegacy ? "legacy" : undefined;
  return { nextCursor, hasMore: Boolean(nextCursor), rows: fetched, ...(resolvedTransport ? { transport: resolvedTransport } : {}) };
}

/** Remember each row's owner for later item-scoped writes/reads, which resolve by the legacy path stamp. */
function noteFetchedRows(fetched: readonly Todo[]) {
  for (const todo of fetched) {
    if (todo.manager) noteItemManager(`/todos/${encodeURIComponent(todo.id)}`, todo.manager);
  }
}

/**
 * Add a history page's rows to the store once; an id already held (or repeated on the page) is not appended. Existing
 * rows are never rewritten: the conversation membership proved by the scoped read lives in the separate overlay, so
 * a global refresh or a second conversation's history cannot replace it or mutate the wire row.
 */
function mergeFetchedRows(fetched: readonly Todo[]) {
  if (fetched.length === 0) return;
  updateTodoCache(({ todos, olderClosedTodos }) => {
    const known = new Set(todos.map((t) => t.id));
    const added = new Map<string, Todo>();
    for (const todo of fetched) {
      if (!known.has(todo.id) && !added.has(todo.id)) added.set(todo.id, todo);
    }
    if (added.size === 0) return {};
    const nextRows = [...added.values()];
    const nextClosed = nextRows.filter(isClosedForHistory);
    return {
      todos: [...todos, ...nextRows],
      ...(nextClosed.length > 0 ? { olderClosedTodos: [...olderClosedTodos, ...nextClosed] } : {}),
    };
  });
}
