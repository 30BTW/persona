// Acting on several to-dos at once (2026-12-01): the user's own per-to-do actions, sent one to-do at a time through the
// calls the row and the to-do's page already make (complete: PATCH done; due date: PATCH due_at / due_date as
// `duePatch` writes it; delete: DELETE), a few at a time. Nothing is decided here that the hub does not decide for one.
import { useCallback, useEffect, useMemo, useRef, useState, type RefObject } from "react";
import { t } from "../../../i18n";
import { ApiError, credentialOwner, errorText } from "../../../lib/api";
import { sameManager } from "../../../lib/manager-choice";
import { getState, putTodo, refreshTodos } from "../../../lib/store";
import { deleteTodo, updateTodo, type Todo } from "../../../lib/todos";
import { toast } from "../../../ui/atoms";
import { duePatch } from "../../../views/todo-row-menu";
import { hasOpenOverlayModal, isEditableTarget } from "../keyboard";
import { dropTodo } from "../../tasks/todo-actions";
import { orderedRowIds, TodoBulkStore, useBulkOn, type BulkAction, type BulkFailure } from "./bulk-store";

/** How many calls are in flight at once. */
const POOL = 4;
/** How long a batch's Undo stays on the bar (or in the toast once the bar is gone). */
const UNDO_MS = 5000;

/** A current request can be repeated after a transport or temporary hub failure, not after a refusal. */
function canRetry(error: unknown): boolean {
  return !(error instanceof ApiError) || error.status >= 500 || error.status === 408 || error.status === 429;
}

/** Runs `fn` over `items`, at most `limit` at a time; `fn` never throws. */
async function eachLimited<T>(items: readonly T[], limit: number, fn: (item: T) => Promise<void>) {
  let next = 0;
  const worker = async () => {
    while (next < items.length) await fn(items[next++]);
  };
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, worker));
}

/** A confirmed completion or reopening in place, as the row's tick puts it (todo-actions.ts `useTodoCompletion`). */
function putCompletion(saved: Todo, manager: string | undefined) {
  putTodo({ ...saved, manager, view: saved.view, done_at: saved.done_at ?? null, seen_at: saved.seen_at ?? null,
    cancelled_at: saved.cancelled_at, done_by: saved.done_by, start_error: saved.start_error });
}

const current = (todo: Todo) => getState().todos.find((td) => td.id === todo.id && sameManager(td.manager, todo.manager));

export function useTodoBulk({
  todos, owner, listBox, isOpen, onEnter, onDeleted,
}: {
  todos: readonly Todo[];
  owner: string;
  /** The list's scroller: its rows' order is the order a Shift range and Select all go by. */
  listBox: RefObject<HTMLDivElement | null>;
  /** Whether the row shows the to-do open (`checksAsOpen`): only those are completed. */
  isOpen: (todo: Todo) => boolean;
  /** Selecting starts: another mode that picks rows (Organize) ends. */
  onEnter?: () => void;
  /** The batch deleted these: the page lets go of one that was open. */
  onDeleted?: (ids: readonly string[]) => void;
}) {
  const [store] = useState(() => {
    const s = new TodoBulkStore();
    s.orderedIds = () => orderedRowIds(listBox.current);
    return s;
  });
  const on = useBulkOn(store);
  const latest = useRef({ todos, owner, isOpen, onEnter, onDeleted });
  latest.current = { todos, owner, isOpen, onEnter, onDeleted };

  // a to-do deleted here or elsewhere leaves the selection
  useEffect(() => {
    store.prune(new Set(todos.map((td) => td.id)));
  }, [todos, store]);

  // Esc leaves; Cmd/Ctrl+A picks every row on screen. A dialog, a menu or a field being typed in keeps its keys.
  useEffect(() => {
    if (!on) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.isComposing || e.keyCode === 229) return;
      if (isEditableTarget(e.target) || hasOpenOverlayModal()) return;
      if (e.key === "Escape" && !store.get().progress) {
        e.preventDefault();
        store.exit();
      } else if ((e.metaKey || e.ctrlKey) && !e.altKey && !e.shiftKey && e.key.toLowerCase() === "a") {
        e.preventDefault();
        store.selectAll();
      }
    };
    addEventListener("keydown", onKey);
    return () => removeEventListener("keydown", onKey);
  }, [on, store]);

  const run = useCallback(async (action: BulkAction, ids: readonly string[], retrying = false) => {
    const start = store.get();
    if (!start.on || start.progress || ids.length === 0) return;
    const { owner: who, isOpen: open } = latest.current;
    const byId = new Map(latest.current.todos.map((td) => [td.id, td]));
    const items = ids.flatMap((id) => byId.get(id) ?? []);
    const failed = new Map<string, BulkFailure>(retrying ? start.failed : undefined);
    for (const id of ids) failed.delete(id);
    const succeeded = new Set<string>();
    const completed: { todo: Todo; saved: Todo }[] = [];
    let through = 0;
    store.set({ progress: { done: 0, total: items.length }, failed: new Map(failed), last: action });
    await eachLimited(items, POOL, async (todo) => {
      if (who !== credentialOwner()) return;
      try {
        if (action.kind === "complete") {
          if (open(todo)) {
            if (todo.kind === "concern") {
              failed.set(todo.id, { title: todo.title, reason: t("todos.bulk_concern"), retryable: false });
            } else {
              const saved = await updateTodo(todo.id, { done: true }, todo.manager);
              if (saved && who === credentialOwner()) {
                putCompletion(saved, todo.manager);
                completed.push({ todo, saved });
              }
            }
          }
        } else if (action.kind === "due") {
          if (action.day !== null || todo.due_at || todo.due_date) {
            const saved = await updateTodo(todo.id, action.day === null ? { due_at: null } : duePatch(todo, action.day), todo.manager);
            const now = saved && who === credentialOwner() ? current(todo) : undefined;
            if (now) putTodo({ ...now, due_at: saved.due_at ?? null, due_date: saved.due_date ?? null });
          }
        } else {
          await deleteTodo(todo.id, todo.manager);
          // gone on the hub: out of the list now, not after the refresh, so it cannot be deleted a second time
          if (who === credentialOwner()) dropTodo(todo.id, todo.manager);
        }
        if (!failed.has(todo.id)) succeeded.add(todo.id);
      } catch (e) {
        failed.set(todo.id, { title: todo.title, reason: errorText(e), retryable: canRetry(e) });
      }
      through++;
      if (store.get().progress) store.set({ progress: { done: through, total: items.length } });
    });
    if (who !== credentialOwner()) {
      store.exit();
      return;
    }
    // what went through leaves the selection; what failed stays, marked, for Retry
    const after = store.get();
    if (after.on && after.progress) {
      store.set({ progress: null, failed, selected: new Set([...after.selected].filter((id) => !succeeded.has(id))) });
    }
    if (action.kind === "complete" && completed.length > 0) {
      // reopens each one still as this batch left it, as the row's own Undo does
      const reopen = () => {
        let error = "";
        void eachLimited(completed, POOL, async ({ todo, saved }) => {
          if (who !== credentialOwner()) return;
          const now = current(todo);
          if (!now || (now.done_at ?? null) !== (saved.done_at ?? null) || (now.reopened_at ?? null) !== (saved.reopened_at ?? null)) return;
          try {
            const back = await updateTodo(todo.id, { done: false }, todo.manager);
            if (back && who === credentialOwner()) putCompletion(back, todo.manager);
          } catch (e) {
            error = errorText(e);
          }
        }).then(() => {
          if (error && who === credentialOwner()) toast(t("todos.action_failed", { error }), "error");
          void refreshTodos().catch(() => {});
        });
      };
      if (store.get().on) {
        // on the bar, where the batch was asked for, for a few seconds: a toast there covered the bar's Cancel
        const undo = { count: completed.length, run: reopen };
        store.set({ undo: [...store.get().undo, undo] });
        setTimeout(() => {
          const current = store.get().undo;
          if (current.includes(undo)) store.set({ undo: current.filter((entry) => entry !== undo) });
        }, UNDO_MS);
      } else {
        toast(t("todos.bulk_completed", { count: completed.length }), "ok", { label: t("lib-agents.undo"), durationMs: UNDO_MS, run: reopen });
      }
    }
    if (action.kind === "delete" && succeeded.size > 0) {
      latest.current.onDeleted?.([...succeeded]);
      toast(t("todos.bulk_deleted", { count: succeeded.size }), "ok");
    }
    if (succeeded.size > 0) void refreshTodos().catch(() => {});
  }, [store]);

  const selectedIds = useCallback(() => [...store.get().selected], [store]);
  const enter = useCallback((ids?: readonly string[]) => {
    latest.current.onEnter?.();
    store.enter(ids);
  }, [store]);
  const exit = useCallback(() => store.exit(), [store]);
  const complete = useCallback(() => void run({ kind: "complete" }, selectedIds()), [run, selectedIds]);
  const changeDue = useCallback((day: number | null) => void run({ kind: "due", day }, selectedIds()), [run, selectedIds]);
  const remove = useCallback(() => void run({ kind: "delete" }, selectedIds()), [run, selectedIds]);
  const retry = useCallback(() => {
    const { last, failed } = store.get();
    if (last) void run(last, [...failed].flatMap(([id, failure]) => failure.retryable ? [id] : []), true);
  }, [run, store]);

  return useMemo(() => ({ store, on, enter, exit, complete, changeDue, remove, retry }), [store, on, enter, exit, complete, changeDue, remove, retry]);
}

export type TodoBulk = ReturnType<typeof useTodoBulk>;
