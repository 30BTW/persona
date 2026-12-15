// A row the to-do list left out (store.ts ensureTodo). The list keeps every open to-do but only the newest closed ones
// (TODO_LIST_CLOSED_LIMIT, by creation), so the row may be closed long after it was made, not deleted. One read of the
// row settles it: the row joins the older closed history, or a 404 marks it gone (State.todoGone). A failed read
// decides nothing and is asked again by the next ensureTodo. Loaded with the first such row, off the first screen.
import { api, ApiError, credentialOwner, enc, onCredentialChange } from "./api";
import { noteItemManager } from "./manager-choice";
import { getState, updateTodoCache } from "./store";
import { isClosedForHistory, type Todo } from "./todos";

const asked = new Set<string>();
onCredentialChange(() => asked.clear());

export function lookUpTodo(id: string) {
  if (asked.has(id) || getState().todoGone[id]) return;
  asked.add(id);
  const owner = credentialOwner();
  const current = () => owner === credentialOwner();
  api<{ todo?: Todo }>(`/todos/${enc(id)}`, { isAuthContextCurrent: current }).then(({ todo }) => {
    if (!current() || todo?.id !== id) return;
    if (todo.manager) noteItemManager(`/todos/${enc(id)}`, todo.manager);
    updateTodoCache(({ todos, olderClosedTodos }) => todos.some((x) => x.id === id) ? {} : {
      todos: [...todos, todo],
      ...(isClosedForHistory(todo) && { olderClosedTodos: [...olderClosedTodos, todo] }),
    });
  }, (reason) => {
    if (current() && reason instanceof ApiError && reason.status === 404) updateTodoCache(() => ({ todoGone: { ...getState().todoGone, [id]: true } }));
  }).finally(() => asked.delete(id));
}
