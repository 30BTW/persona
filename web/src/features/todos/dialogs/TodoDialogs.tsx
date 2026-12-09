import { TodoDirectionPicker } from "../../../components/TodoDirectionPicker";
import { TodoParentPicker } from "../../../components/TodoParentPicker";
import { t } from "../../../i18n";
import { refreshTodos } from "../../../lib/store";
import { seenCanFile } from "../../../lib/todo-details";
import { eligibleParentTargets } from "../../../lib/todo-reorganize";
import type { Todo } from "../../../lib/todos";
import type { Machine } from "../../../lib/types";
import { Button, Dialog, Menu } from "../../../ui/atoms";
import { todoRowMenu } from "../../../views/todo-row-menu";

import { savePlan } from "../../tasks/todo-actions";
import type { useTodoProjection } from "../useTodoProjection";
import type { useTodoSeen } from "../useTodoSeen";
import { HandoverDialog } from "../../tasks/lazy-task-dialog";
import { DecisionQueuePanel, NewTodoDialog } from "./lazy-dialogs";
import { ReportConcernDialog, TodoDueDialog } from "./TodoActionDialogs";
import type { useTodoDialogs } from "./useTodoDialogs";
import { applyDetailReorganize } from "./useTodoReorganize";

export function TodoDialogs({
  dialogs, owner, repositoryManager, todosV2, todos, machines, projection, seen, openFromList, toggleDone, onCreated, selectRow,
}: {
  dialogs: ReturnType<typeof useTodoDialogs>;
  owner: string;
  repositoryManager: string;
  todosV2: boolean;
  todos: Todo[];
  machines: Machine[];
  projection: ReturnType<typeof useTodoProjection>;
  seen: ReturnType<typeof useTodoSeen>;
  openFromList: (id: string) => void;
  toggleDone: (todo: Todo, open?: boolean) => void;
  onCreated: (id: string) => void;
  /** A row menu's "Select": selecting starts with that to-do picked (the list's selection; none: no such item). */
  selectRow?: (id: string) => void;
}) {
  const {
    newOpen, setNewOpen, newSlot, setNewSlot, openHandover, handoverTodo, handoverOpen, setHandoverOpen,
    askDelete, deleteTodoShown, deleteConfirm, setDeleteConfirm, deleting, handleDelete,
    reportingConcern, setReportingConcern, rowMenu, menuTodo, setRowMenu,
    dueTodo, setDueFor, rowDirectionTodo, setRowDirectionFor, rowParentTodo, setRowParentFor,
    decisionQueueItems, decisionQueueOpen, setDecisionQueueOpen,
  } = dialogs;
  const { reorganizeDirections, sectionOf, resolveDirection, todosById } = projection;
  const { seenOn, onSeen } = seen;

  return (
    <>
      <NewTodoDialog
        key={`${owner}:${repositoryManager}:${newOpen}`}
        manager={repositoryManager}
        owner={owner}
        open={newOpen}
        slot={newSlot}
        todosV2={todosV2}
        directions={todosV2 ? reorganizeDirections : undefined}
        onClose={() => {
          setNewOpen(false);
          setNewSlot(undefined);
        }}
        onCreated={onCreated}
      />

      {rowMenu && menuTodo && (
        <Menu
          anchor={rowMenu.at.anchor ?? null}
          point={rowMenu.at.point}
          onClose={() => setRowMenu(null)}
          items={todoRowMenu(menuTodo, rowMenu.open, Date.now(), {
            toggleDone: () => void toggleDone(menuTodo, rowMenu.open),
            save: (patch) => void savePlan(menuTodo.id, patch),
            pickDue: () => setDueFor(menuTodo.id),
            handOver: () => openHandover(menuTodo.id),
            ...(todosV2 && seenOn && sectionOf.get(menuTodo.id) === "just_done" && seenCanFile(menuTodo) && !menuTodo.view?.seen
              ? { markSeen: () => void onSeen(menuTodo.id) }
              : {}),
            ...(todosV2 && (reorganizeDirections.length > 0 || Boolean(menuTodo.direction_id))
              ? { changeDirection: () => setRowDirectionFor(menuTodo.id) }
              : {}),
            ...(todosV2 && (eligibleParentTargets(todos, [menuTodo.id]).some((td) => !td.done_at && !td.part_of?.trim()) || Boolean(menuTodo.part_of))
              ? { changeParent: () => setRowParentFor(menuTodo.id) }
              : {}),
            remove: () => askDelete(menuTodo.id),
            ...(selectRow ? { select: () => selectRow(menuTodo.id) } : {}),
          })}
        />
      )}

      {todosV2 && rowDirectionTodo && (
        <Dialog open onClose={() => setRowDirectionFor(undefined)} title={t("todos.detail_change_direction")}>
          <TodoDirectionPicker
            key={`row-dir:${rowDirectionTodo.id}`}
            todoId={rowDirectionTodo.id}
            currentDirectionId={resolveDirection?.(rowDirectionTodo)?.id ?? (rowDirectionTodo.direction_id?.trim() || undefined)}
            currentDirectionLabel={resolveDirection?.(rowDirectionTodo)?.label}
            currentDirectionInherited={Boolean(resolveDirection?.(rowDirectionTodo)?.inherited)}
            childCount={todos.filter((td) => td.part_of === rowDirectionTodo.id).length}
            directions={reorganizeDirections}
            onApply={async (req) => {
              await applyDetailReorganize(req);
              setRowDirectionFor(undefined);
            }}
            onClose={() => setRowDirectionFor(undefined)}
          />
        </Dialog>
      )}

      {todosV2 && rowParentTodo && (
        <Dialog open onClose={() => setRowParentFor(undefined)} title={t("todos.detail_change_parent")}>
          <TodoParentPicker
            key={`row-parent:${rowParentTodo.id}`}
            todoId={rowParentTodo.id}
            currentParentId={rowParentTodo.part_of}
            currentParentTitle={(rowParentTodo.part_of ? todosById.get(rowParentTodo.part_of)?.title : undefined) || rowParentTodo.parent_title}
            todos={todos}
            onApply={async (req) => {
              await applyDetailReorganize(req);
              setRowParentFor(undefined);
            }}
            onClose={() => setRowParentFor(undefined)}
          />
        </Dialog>
      )}

      {dueTodo && <TodoDueDialog key={dueTodo.id} todo={dueTodo} onClose={() => setDueFor(undefined)} onSave={(patch) => savePlan(dueTodo.id, patch)} />}

      {reportingConcern && (
        <ReportConcernDialog key={`report:${reportingConcern.id}`} todo={reportingConcern} onClose={() => setReportingConcern(undefined)} />
      )}

      {handoverTodo && (
        <HandoverDialog
          key={handoverTodo.id}
          open={handoverOpen}
          todo={handoverTodo}
          machines={machines}
          onClose={() => setHandoverOpen(false)}
        />
      )}

      {todosV2 && (
        <DecisionQueuePanel
          open={decisionQueueOpen}
          items={decisionQueueItems}
          onClose={() => setDecisionQueueOpen(false)}
          onOpenTodo={(todoId) => {
            setDecisionQueueOpen(false);
            openFromList(todoId);
          }}
          onRefresh={refreshTodos}
        />
      )}

      {deleteTodoShown && (
        <Dialog open={deleteConfirm} onClose={() => setDeleteConfirm(false)} title={t("todos.delete_title")}>
          <div className="py-2 text-[13.5px] text-ink-2">
            {t("todos.delete_confirm", { title: deleteTodoShown.title })}
          </div>
          <div className="mt-4 flex justify-end gap-2">
            <Button tone="secondary" onClick={() => setDeleteConfirm(false)}>
              {t("common.cancel")}
            </Button>
            <Button tone="danger" busy={deleting} onClick={handleDelete}>
              {t("todos.delete")}
            </Button>
          </div>
        </Dialog>
      )}
    </>
  );
}
