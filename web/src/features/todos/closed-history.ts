import { api, credentialOwner, errorText } from "../../lib/api";
import { noteItemManager, stampedHeaders } from "../../lib/manager-choice";
import { getState, setClosedHistoryLoading, updateTodoCache, type State } from "../../lib/store";
import { isClosedForHistory, type Todo } from "../../lib/todos";

import type { TodoClosedCursor, TodoPageMetadata } from "../../lib/todo-board-wire";

type TodoPageAnswer = TodoPageMetadata & { todos: Todo[] };
type ClosedHistoryState = Pick<State, "closedCursors" | "closedErrors" | "closedLoading">;

export function closedHistoryError({ closedCursors, closedErrors, closedLoading }: ClosedHistoryState, manager: string): string | null {
  const cursor = closedCursors[manager];
  const error = closedErrors[manager];
  return !closedLoading && cursor?.has_more && error && error.cursor === cursor.next_cursor ? error.message : null;
}

/** Walk a bounded number of pages per manager. A page with only duplicates may lead to an older one. */
async function readOlderClosed(
  starts: [string, TodoClosedCursor][],
  previousErrors: State["closedErrors"],
  currentIds: () => ReadonlySet<string> | undefined,
) {
  const cursors: Record<string, TodoClosedCursor> = {};
  const added = new Map<string, Todo>();
  const errors = { ...previousErrors };
  for (const [manager, start] of starts) {
    delete errors[manager];
    let cursor = start.next_cursor;
    for (let page = 0; cursor && page < 3; page++) {
      try {
        const query = new URLSearchParams({ limit: "50", cursor, fields: "list" });
        const answer = await api<TodoPageAnswer>(`/todos?${query}`, { headers: stampedHeaders(manager) });
        const known = currentIds();
        if (!known) return;
        const before = added.size;
        for (const todo of answer.todos ?? []) {
          if (isClosedForHistory(todo) && !known.has(todo.id) && !added.has(todo.id)) added.set(todo.id, todo);
        }
        cursor = answer.has_more ? answer.next_cursor || "" : "";
        if (added.size > before) break;
      } catch (reason) {
        if (!currentIds()) return;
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
  // A full list refresh or login reset replaces the cursor table, invalidating all older replies.
  const current = () => getState().closedCursors === closedCursors && credentialOwner() === owner;
  setClosedHistoryLoading(true);
  try {
    const history = await readOlderClosed(starts, closedErrors, () => current() ? new Set(getState().todos.map((todo) => todo.id)) : undefined);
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
  }
}
