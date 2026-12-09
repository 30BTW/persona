import { useCallback, useEffect, useMemo, useState } from "react";
import { t } from "../../../i18n";
import { credentialOwner, errorText } from "../../../lib/api";
import { refreshTodos } from "../../../lib/store";
import type { TodoPendingDecision } from "../../../lib/todo-board-wire";
import { deleteTodo, type Todo } from "../../../lib/todos";
import { toast } from "../../../ui/atoms";
import type { MenuAt } from "../../../ui/menu-model";
import type { CalendarSlot } from "../../../views/TodoCalendar";
import { dropTodo } from "../../tasks/todo-actions";

export function useTodoDialogs({
  todos, owner, activeTodo, todosV2, boardOn, calendarOn, requestMode, pendingDecisions, todosById, resolveDirection, onDeleted,
}: {
  todos: Todo[];
  owner: string;
  activeTodo?: Todo;
  todosV2: boolean;
  boardOn: boolean;
  calendarOn: boolean;
  requestMode: boolean;
  pendingDecisions?: readonly TodoPendingDecision[];
  todosById: ReadonlyMap<string, Todo>;
  resolveDirection?: (todo: Todo) => { id: string; label: string } | undefined;
  onDeleted: (id: string) => void;
}) {
  const [newOpen, setNewOpen] = useState(false);
  const [handoverOpen, setHandoverOpen] = useState(false);
  const [deleteConfirm, setDeleteConfirm] = useState(false);
  const [reportingConcern, setReportingConcern] = useState<Todo>();
  // Which to-do the hand-over and delete dialogs are for: a row's whose menu chose them (#4429), or for hand-over
  // none, the open one, which it follows. Each stays set after its dialog closes, so the dialog leaves with the to-do
  // it showed.
  const [handoverId, setHandoverId] = useState<string>();
  const [deleteId, setDeleteId] = useState<string>();
  // A row's menu (#4429), where it opens and whether the row's checkbox showed the to-do open; the day picker it opens
  const [rowMenu, setRowMenu] = useState<{ id: string; at: MenuAt; open: boolean } | null>(null);
  const [dueFor, setDueFor] = useState<string>();
  const [rowDirectionFor, setRowDirectionFor] = useState<string>();
  const [rowParentFor, setRowParentFor] = useState<string>();
  const [deleting, setDeleting] = useState(false);

  const [newSlot, setNewSlot] = useState<CalendarSlot | undefined>();

  // Decision Queue modal strictly gated behind todos_v2 (#15757).
  const [decisionQueueOpen, setDecisionQueueOpen] = useState(false);

  const decisionQueueItems = useMemo(() => (pendingDecisions ?? []).map((decision) => {
    const todo = todosById.get(decision.todo_id);
    const directionLabel = (todo ? resolveDirection?.(todo)?.label : undefined) || todo?.effective_direction_name?.trim() || undefined;
    return {
      ...decision,
      title: todo?.title ?? decision.ask.verdict,
      ...(directionLabel ? { directionLabel } : {}),
    };
  }), [pendingDecisions, todosById, resolveDirection]);
  useEffect(() => {
    if (decisionQueueOpen && (!todosV2 || boardOn || calendarOn || requestMode)) {
      setDecisionQueueOpen(false);
    }
  }, [decisionQueueOpen, todosV2, boardOn, calendarOn, requestMode]);

  // `id`: a row's to-do; none: the open one, as the page's Hand to agent
  const openHandover = (id?: string) => {
    setHandoverId(id);
    setHandoverOpen(true);
  };
  const askDelete = (id: string) => {
    setDeleteId(id);
    setDeleteConfirm(true);
  };
  // stable, so the memoized rows keep the same props
  const openRowMenu = useCallback((todo: Todo, at: MenuAt, open: boolean) => setRowMenu({ id: todo.id, at, open }), []);
  const menuTodo = rowMenu ? todos.find((x) => x.id === rowMenu.id) : undefined;
  const handoverTodo = handoverId ? todos.find((x) => x.id === handoverId) : activeTodo;
  const deleteTodoShown = todos.find((x) => x.id === deleteId);
  const dueTodo = todos.find((x) => x.id === dueFor);
  const rowDirectionTodo = todos.find((x) => x.id === rowDirectionFor);
  const rowParentTodo = todos.find((x) => x.id === rowParentFor);
  // the to-do went (deleted elsewhere, another assistant): its menu and the dialogs opened for it go with it, and do
  // not come back with it
  useEffect(() => {
    if (rowMenu && !menuTodo) setRowMenu(null);
    if (handoverId && !handoverTodo) setHandoverOpen(false);
    if (deleteId && !deleteTodoShown) setDeleteConfirm(false);
    if (dueFor && !dueTodo) setDueFor(undefined);
    if (rowDirectionFor && !rowDirectionTodo) setRowDirectionFor(undefined);
    if (rowParentFor && !rowParentTodo) setRowParentFor(undefined);
  }, [rowMenu, menuTodo, handoverId, handoverTodo, deleteId, deleteTodoShown, dueFor, dueTodo, rowDirectionFor, rowDirectionTodo, rowParentFor, rowParentTodo]);

  const handleDelete = async () => {
    if (!deleteTodoShown || deleting) return;
    const id = deleteTodoShown.id;
    setDeleting(true);
    try {
      await deleteTodo(id, deleteTodoShown.manager);
    } catch (e) {
      toast(t("todos.delete_failed", { error: errorText(e) }), "error");
      return;
    } finally {
      setDeleting(false);
    }
    // The todo is gone on the hub: close and drop it now, not after refresh() (seconds on a busy hub), so it cannot
    // be deleted a second time (the hub answers 404 for it).
    if (owner !== credentialOwner()) return;
    dropTodo(id, deleteTodoShown.manager);
    setDeleteConfirm(false);
    onDeleted(id);
    toast(t("todos.deleted"), "ok");
    void refreshTodos().catch(() => {});
  };

  const openNew = (slot?: CalendarSlot) => {
    setNewSlot(slot);
    setNewOpen(true);
  };
  return {
    newOpen, setNewOpen, newSlot, setNewSlot, openNew, openHandover, handoverTodo, handoverOpen, setHandoverOpen,
    askDelete, deleteTodoShown, deleteConfirm, setDeleteConfirm, deleting, handleDelete,
    reportingConcern, setReportingConcern, rowMenu, menuTodo, openRowMenu, setRowMenu,
    dueTodo, setDueFor, rowDirectionTodo, setRowDirectionFor, rowParentTodo, setRowParentFor,
    decisionQueueItems, decisionQueueOpen, setDecisionQueueOpen,
  };
}
