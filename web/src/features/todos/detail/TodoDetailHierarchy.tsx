import { useEffect, useMemo, useState } from "react";
import { t } from "../../../i18n";
import { credentialOwner, errorText } from "../../../lib/api";
import { composing } from "../../../lib/send-history";
import { putTodo, refreshTodos } from "../../../lib/store";
import type { EffectiveDirection } from "../../../lib/todo-effective-direction";
import { todoLook, waitOf } from "../../../lib/todo-wait-reason";
import {
  createTodo,
  shownStatus,
  TODO_TONE_CLASS,
  todoStatus,
  todoSupervisorLabel,
  updateTodo,
  type SessionLookup,
  type Todo,
} from "../../../lib/todos";
import type { StatusMarkState } from "../../../lib/types";
import { Button, cx, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { StatusMark } from "../../../ui/StatusMark";
import { repoGatePRLook } from "../../tasks/repo-gate";

/** The selected to-do owns these edits across changes to the surrounding detail template. */
export function useTodoDetailHierarchy(todo: Todo, owner: string, todosV2?: boolean) {
  // Inline subtask quick-create and prerequisite (after) editor under todos_v2 (#18345).
  const [addingSubtask, setAddingSubtask] = useState(false);
  const [subtaskTitle, setSubtaskTitle] = useState("");
  const [subtaskBusy, setSubtaskBusy] = useState(false);
  const [subtaskError, setSubtaskError] = useState<string | null>(null);
  const [afterEditing, setAfterEditing] = useState(false);
  const [afterDraft, setAfterDraft] = useState<string[]>([]);
  const [afterQuery, setAfterQuery] = useState("");
  const [afterBusy, setAfterBusy] = useState(false);
  const [afterError, setAfterError] = useState<string | null>(null);
  useEffect(() => {
    setAddingSubtask(false);
    setSubtaskTitle("");
    setSubtaskBusy(false);
    setSubtaskError(null);
    setAfterEditing(false);
    setAfterDraft(todo.after ?? []);
    setAfterQuery("");
    setAfterBusy(false);
    setAfterError(null);
  }, [todo.id, todosV2]);

  const submitSubtask = async () => {
    const trimmed = subtaskTitle.trim();
    if (!trimmed || subtaskBusy) return;
    setSubtaskBusy(true);
    setSubtaskError(null);
    try {
      const created = await createTodo(trimmed);
      const linked = await updateTodo(created.id, { part_of: todo.id }, todo.manager);
      if (owner === credentialOwner()) {
        putTodo({ ...linked, manager: todo.manager });
      }
      await refreshTodos();
      setSubtaskTitle("");
      setAddingSubtask(false);
      toast(t("todos.detail_subtask_created"), "ok");
    } catch (e) {
      setSubtaskError(errorText(e));
    } finally {
      setSubtaskBusy(false);
    }
  };

  const openAfterEditor = () => {
    setAfterDraft([...(todo.after ?? [])]);
    setAfterQuery("");
    setAfterError(null);
    setAfterEditing(true);
  };

  const savePrerequisites = async () => {
    if (afterBusy) return;
    setAfterBusy(true);
    setAfterError(null);
    try {
      const updated = await updateTodo(todo.id, { after: afterDraft }, todo.manager);
      if (owner === credentialOwner()) putTodo({ ...updated, manager: todo.manager });
      await refreshTodos();
      setAfterEditing(false);
      toast(t("todos.detail_prerequisites_saved"), "ok");
    } catch (e) {
      setAfterError(errorText(e));
    } finally {
      setAfterBusy(false);
    }
  };

  const [doneSubtasksOverride, setDoneSubtasksOverride] = useState<{ todoId: string; open: boolean } | null>(null);
  return {
    addingSubtask, setAddingSubtask, subtaskTitle, setSubtaskTitle, subtaskBusy, subtaskError, setSubtaskError,
    afterEditing, setAfterEditing, afterDraft, setAfterDraft, afterQuery, setAfterQuery, afterBusy, afterError, setAfterError,
    submitSubtask, openAfterEditor, savePrerequisites, doneSubtasksOverride, setDoneSubtasksOverride,
  };
}

export function TodoDetailHierarchy({
  todo,
  state,
  lookup,
  open,
  todosV2,
  isWorkGoalV2,
  effectiveDirectionId,
  allTodos,
  allTodosById,
  openChildren,
  doneChildren,
  childCount,
  resolveChildDirection,
  onToggleSubtaskDone,
  onOpenTodo,
}: {
  todo: Todo;
  state: ReturnType<typeof useTodoDetailHierarchy>;
  lookup: SessionLookup;
  open: boolean;
  todosV2?: boolean;
  isWorkGoalV2: boolean;
  effectiveDirectionId?: string;
  allTodos: readonly Todo[];
  allTodosById: ReadonlyMap<string, Todo>;
  openChildren: Todo[];
  doneChildren: Todo[];
  childCount: number;
  resolveChildDirection?: (todo: Todo) => EffectiveDirection | undefined;
  onToggleSubtaskDone?: (child: Todo, open: boolean) => void;
  onOpenTodo: (id: string) => void;
}) {
  const {
    addingSubtask, setAddingSubtask, subtaskTitle, setSubtaskTitle, subtaskBusy, subtaskError, setSubtaskError,
    afterEditing, setAfterEditing, afterDraft, setAfterDraft, afterQuery, setAfterQuery, afterBusy, afterError, setAfterError,
    submitSubtask, openAfterEditor, savePrerequisites, doneSubtasksOverride, setDoneSubtasksOverride,
  } = state;
  const doneChildCount = doneChildren.length;
  const defaultDoneSubtasksOpen = openChildren.length === 0 && doneChildren.length <= 3;
  const doneSubtasksOpen =
    doneSubtasksOverride?.todoId === todo.id ? doneSubtasksOverride.open : defaultDoneSubtasksOpen;
  const prerequisiteIds = todo.after ?? [];
  const canAddSubtask = todosV2 === true && open && todo.kind !== "concern" && !todo.part_of;
  const showSubtasksSection = todosV2 === true && (childCount > 0 || (isWorkGoalV2 && canAddSubtask));
  const showPrerequisitesSection =
    todosV2 === true && todo.kind !== "concern" && (prerequisiteIds.length > 0 || (isWorkGoalV2 && open));
  const eligibleAfterCandidates = useMemo(() => {
    if (!afterEditing) return [];
    const q = afterQuery.trim().toLowerCase();
    return allTodos.filter((td) => {
      if (td.id === todo.id || td.kind === "concern") return false;
      if (afterDraft.includes(td.id)) return false;
      if (q && !td.title.toLowerCase().includes(q)) return false;
      return true;
    });
  }, [afterEditing, afterQuery, allTodos, todo.id, afterDraft]);

  return (
    <>
      {/* Subtasks section with isolated sibling completion checkboxes and inline quick-create under todos_v2 (#18345) */}
      {showSubtasksSection && (() => {
        const renderSubtaskItem = (child: Todo, childDone: boolean) => {
          const childStatus = todoStatus(child, lookup);
          const childShown = shownStatus(child, childStatus);
          const childLook = todoLook(child, childStatus, waitOf(child, childStatus, lookup), undefined, undefined, repoGatePRLook);
          const childDot: StatusMarkState =
            childShown === "failed"
              ? "error"
              : childShown === "needs_you" || childShown === "interrupted"
                ? "needs_you"
                : childShown === "unread"
                  ? "unread"
                  : childShown === "working" || childShown === "waiting"
                    ? "working"
                    : "offline";
          const childDirection = resolveChildDirection?.(child);
          const showDirectionMismatch = Boolean(
            childDirection && childDirection.id !== effectiveDirectionId,
          );
          return (
            <div
              key={child.id}
              data-testid="todo-detail-subtask-row"
              data-subtask-id={child.id}
              className="flex items-center gap-2 rounded-control border border-line bg-canvas px-2.5 py-1.5 transition-colors hover:bg-hover"
            >
              <button
                type="button"
                data-testid="todo-detail-subtask-toggle"
                data-subtask-id={child.id}
                aria-pressed={childDone}
                aria-label={childDone ? t("todos.reopen_todo") : t("todos.complete_todo")}
                onClick={() => onToggleSubtaskDone?.(child, !childDone)}
                className={cx(
                  "touch-hit flex size-4 shrink-0 items-center justify-center rounded-full transition-colors focus-visible:outline-2 focus-visible:outline-accent",
                  childDone
                    ? "bg-accent-ink text-surface"
                    : "border border-line-strong bg-surface hover:border-accent-ink",
                )}
              >
                {childDone && <Icon name="check" size={9} stroke={2.8} />}
              </button>
              <button
                type="button"
                data-testid="todo-detail-subtask-item"
                data-subtask-id={child.id}
                onClick={() => onOpenTodo(child.id)}
                className="flex min-w-0 flex-1 items-center gap-2 py-0.5 text-left focus-visible:outline-2 focus-visible:outline-accent"
              >
                {!childDone && <StatusMark state={childDot} size="sm" />}
                <span className={cx("min-w-0 flex-1 truncate text-meta", childDone ? "text-ink-3 line-through" : "font-medium text-ink")}>
                  {child.title}
                </span>
                {showDirectionMismatch && childDirection && (
                  <span
                    data-testid="todo-detail-subtask-direction"
                    title={t("todos.detail_subtask_direction_mismatch", { direction: childDirection.label })}
                    className="inline-flex max-w-28 shrink-0 items-center gap-1 truncate rounded-chip bg-field px-1.5 py-0.5 text-submeta whitespace-nowrap text-ink-2"
                  >
                    <Icon name="target" size={10} stroke={2} className="shrink-0 text-ink-3" />
                    <span className="truncate">{childDirection.label}</span>
                  </span>
                )}
                <span
                  data-testid="todo-detail-subtask-status"
                  className={cx("shrink-0 text-submeta whitespace-nowrap", TODO_TONE_CLASS[childLook.tone])}
                >
                  {todoSupervisorLabel(child, childStatus, lookup) ?? childLook.label}
                </span>
                <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
              </button>
            </div>
          );
        };
        return (
          <section className="mt-6" data-testid="todo-detail-subtasks">
            <div className="mb-2 flex items-center justify-between gap-2">
              <span className="text-submeta font-medium tracking-[0.04em] text-ink-3">
                {t("todos.detail_subtasks_section", {
                  done: doneChildCount,
                  total: childCount,
                })}
              </span>
              {canAddSubtask && (
                <Button
                  tone="quiet"
                  size="sm"
                  icon="plus"
                  expanded={addingSubtask}
                  testId="todo-detail-add-subtask-btn"
                  onClick={() => {
                    setAddingSubtask((v) => !v);
                    setSubtaskError(null);
                  }}
                  className="h-6 shrink-0 px-2 text-submeta whitespace-nowrap text-ink-2 hover:text-ink"
                >
                  {t("todos.detail_add_subtask")}
                </Button>
              )}
            </div>
            {addingSubtask && (
              <form
                noValidate
                data-testid="todo-detail-add-subtask-form"
                onSubmit={(e) => {
                  e.preventDefault();
                  void submitSubtask();
                }}
                className="mb-2 rounded-control border border-line bg-inset/70 p-2"
              >
                <div className="flex flex-wrap items-center gap-1.5">
                  <input
                    type="text"
                    autoFocus
                    value={subtaskTitle}
                    disabled={subtaskBusy}
                    data-testid="todo-detail-add-subtask-input"
                    aria-label={t("todos.detail_add_subtask")}
                    placeholder={t("todos.detail_add_subtask_placeholder")}
                    onChange={(e) => {
                      setSubtaskTitle(e.target.value);
                      if (subtaskError) setSubtaskError(null);
                    }}
                    onKeyDown={(e) => {
                      if (e.key === "Escape" && !subtaskBusy && !composing(e.nativeEvent)) {
                        e.preventDefault();
                        setAddingSubtask(false);
                        setSubtaskTitle("");
                        setSubtaskError(null);
                      }
                    }}
                    className="h-7 min-w-0 flex-1 rounded-control border border-line bg-surface px-2 text-meta text-ink outline-none placeholder:text-ink-3 focus:border-accent disabled:opacity-50"
                  />
                  <Button
                    type="submit"
                    tone="accent"
                    size="sm"
                    busy={subtaskBusy}
                    disabled={subtaskBusy || !subtaskTitle.trim()}
                    testId="todo-detail-add-subtask-submit"
                    className="h-7 shrink-0 px-2.5 text-label whitespace-nowrap"
                  >
                    {t("todos.active_blocker_pr_submit")}
                  </Button>
                  <Button
                    type="button"
                    tone="quiet"
                    size="sm"
                    disabled={subtaskBusy}
                    testId="todo-detail-add-subtask-cancel"
                    onClick={() => {
                      setAddingSubtask(false);
                      setSubtaskTitle("");
                      setSubtaskError(null);
                    }}
                    className="h-7 shrink-0 px-2 text-label whitespace-nowrap"
                  >
                    {t("common.cancel")}
                  </Button>
                </div>
                {subtaskError && (
                  <p role="alert" data-testid="todo-detail-add-subtask-error" className="mt-1 text-submeta text-red">
                    {subtaskError}
                  </p>
                )}
              </form>
            )}
            <div className="flex flex-col gap-1.5">
              {openChildren.map((child) => renderSubtaskItem(child, false))}
              {doneChildren.length > 0 && (
                <div className={cx(openChildren.length > 0 && "pt-1")}>
                  <button
                    type="button"
                    data-testid="todo-detail-subtasks-done-toggle"
                    aria-expanded={doneSubtasksOpen}
                    onClick={() => setDoneSubtasksOverride({ todoId: todo.id, open: !doneSubtasksOpen })}
                    className="touch-hit flex h-7 w-full items-center gap-1.5 rounded-control px-2 text-left text-submeta font-medium text-ink-3 transition-colors hover:bg-hover hover:text-ink-2 focus-visible:outline-2 focus-visible:outline-accent"
                  >
                    <Icon
                      name="chevron"
                      size={10}
                      stroke={2.4}
                      className="shrink-0 opacity-60 transition-transform"
                      style={{ transform: doneSubtasksOpen ? "none" : "rotate(-90deg)" }}
                    />
                    <span className="truncate">
                      {t("todos.detail_subtasks_done_toggle", { count: doneChildren.length })}
                    </span>
                  </button>
                  {doneSubtasksOpen && (
                    <div data-testid="todo-detail-subtasks-done-list" className="mt-1.5 flex flex-col gap-1.5">
                      {doneChildren.map((child) => renderSubtaskItem(child, true))}
                    </div>
                  )}
                </div>
              )}
            </div>
          </section>
        );
      })()}

      {/* Compact Prerequisites (after) viewer & inline editor directly beneath subtasks under todos_v2 (#18345) */}
      {showPrerequisitesSection && (
        <section className="mt-4" data-testid="todo-detail-prerequisites" aria-label={t("todos.detail_prerequisites_title")}>
          <div className="mb-1.5 flex items-center justify-between gap-2">
            <span className="inline-flex items-center gap-1.5 text-submeta font-medium tracking-[0.04em] text-ink-3">
              <span>{t("todos.detail_prerequisites_title")}</span>
              {prerequisiteIds.length > 0 && (
                <span className="rounded-chip bg-field px-1.5 py-0.5 text-submeta text-ink-3 tabular-nums">
                  {prerequisiteIds.length}
                </span>
              )}
            </span>
            {open && !afterEditing && (
              <Button
                tone="quiet"
                size="sm"
                icon={prerequisiteIds.length > 0 ? "pencil" : "plus"}
                testId="todo-detail-prerequisites-edit-btn"
                onClick={openAfterEditor}
                className="h-6 shrink-0 px-2 text-submeta whitespace-nowrap text-ink-2 hover:text-ink"
              >
                {prerequisiteIds.length > 0 ? t("todos.detail_prerequisites_edit") : t("todos.detail_prerequisites_add")}
              </Button>
            )}
          </div>
          {!afterEditing ? (
            prerequisiteIds.length > 0 ? (
              <div className="flex flex-wrap gap-1.5">
                {prerequisiteIds.map((afterId) => {
                  const target = allTodosById.get(afterId);
                  const targetDone = Boolean(target?.done_at);
                  const label = target?.title?.trim() || t("todos.active_blocker_linked_todo");
                  return target ? (
                    <button
                      key={afterId}
                      type="button"
                      data-testid="todo-detail-prerequisite-item"
                      data-prerequisite-id={afterId}
                      onClick={() => onOpenTodo(afterId)}
                      className="touch-hit inline-flex max-w-full items-center gap-1.5 rounded-control border border-line bg-canvas px-2.5 py-1 text-left text-label transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent"
                    >
                      {targetDone ? (
                        <Icon name="check" size={11} stroke={2.4} className="shrink-0 text-green" />
                      ) : (
                        <Icon name="clock" size={11} stroke={2} className="shrink-0 text-ink-3" />
                      )}
                      <span className={cx("truncate", targetDone ? "text-ink-3 line-through" : "font-medium text-ink")}>
                        {label}
                      </span>
                      <Icon name="chevronRight" size={11} stroke={2} className="shrink-0 text-ink-3" />
                    </button>
                  ) : (
                    <span
                      key={afterId}
                      data-testid="todo-detail-prerequisite-item"
                      data-prerequisite-id={afterId}
                      className="inline-flex max-w-full items-center gap-1.5 rounded-control border border-line bg-canvas px-2.5 py-1 text-label text-ink-3"
                    >
                      <Icon name="clock" size={11} stroke={2} className="shrink-0" />
                      <span className="truncate">{label}</span>
                    </span>
                  );
                })}
              </div>
            ) : null
          ) : (
            <div
              data-testid="todo-detail-prerequisites-editor"
              className="rounded-control border border-line bg-surface p-2.5"
            >
              {afterDraft.length > 0 && (
                <div className="mb-2 flex flex-wrap gap-1.5">
                  {afterDraft.map((afterId) => {
                    const target = allTodosById.get(afterId);
                    const label = target?.title?.trim() || t("todos.active_blocker_linked_todo");
                    return (
                      <span
                        key={afterId}
                        data-testid="todo-detail-prerequisite-draft"
                        data-prerequisite-id={afterId}
                        className="inline-flex max-w-full items-center gap-1 rounded-chip border border-line bg-inset px-2 py-0.5 text-submeta text-ink"
                      >
                        <span className="truncate">{label}</span>
                        <button
                          type="button"
                          disabled={afterBusy}
                          data-testid={`todo-detail-prerequisite-remove-${afterId}`}
                          aria-label={t("todos.detail_prerequisites_remove", { title: label })}
                          onClick={() => setAfterDraft((prev) => prev.filter((id) => id !== afterId))}
                          className="touch-hit inline-flex size-4 shrink-0 items-center justify-center rounded-full text-ink-3 hover:bg-hover hover:text-ink"
                        >
                          <Icon name="x" size={10} stroke={2.2} />
                        </button>
                      </span>
                    );
                  })}
                </div>
              )}
              <input
                type="search"
                value={afterQuery}
                disabled={afterBusy}
                data-testid="todo-detail-prerequisites-search"
                aria-label={t("todos.detail_prerequisites_search")}
                placeholder={t("todos.detail_prerequisites_search")}
                onChange={(e) => setAfterQuery(e.target.value)}
                className="h-7 w-full min-w-0 rounded-control border border-line bg-inset px-2 text-xs text-ink outline-none placeholder:text-ink-3 focus-visible:ring-2 focus-visible:ring-accent/40 disabled:opacity-50"
              />
              <div className="mt-1.5 max-h-36 overflow-y-auto rounded-control border border-line bg-canvas">
                {eligibleAfterCandidates.length === 0 ? (
                  <p className="px-2.5 py-2 text-submeta text-ink-3">{t("todos.detail_prerequisites_empty")}</p>
                ) : (
                  eligibleAfterCandidates.slice(0, 30).map((cand) => (
                    <button
                      key={cand.id}
                      type="button"
                      disabled={afterBusy}
                      data-testid="todo-detail-prerequisite-candidate"
                      data-candidate-id={cand.id}
                      onClick={() => {
                        setAfterDraft((prev) => (prev.includes(cand.id) ? prev : [...prev, cand.id]));
                        setAfterError(null);
                      }}
                      className="flex w-full items-center justify-between gap-2 px-2.5 py-1.5 text-left text-xs text-ink transition-colors hover:bg-hover focus-visible:bg-hover"
                    >
                      <span className={cx("min-w-0 flex-1 truncate", cand.done_at && "text-ink-3 line-through")}>
                        {cand.title}
                      </span>
                      <Icon name="plus" size={11} stroke={2} className="shrink-0 text-ink-3" />
                    </button>
                  ))
                )}
              </div>
              {afterError && (
                <p role="alert" data-testid="todo-detail-prerequisites-error" className="mt-1.5 text-submeta text-red">
                  {afterError}
                </p>
              )}
              <div className="mt-2 flex items-center justify-end gap-1.5">
                <Button
                  tone="quiet"
                  size="sm"
                  disabled={afterBusy}
                  testId="todo-detail-prerequisites-cancel"
                  onClick={() => {
                    setAfterEditing(false);
                    setAfterError(null);
                  }}
                  className="h-7 px-2 text-xs whitespace-nowrap"
                >
                  {t("common.cancel")}
                </Button>
                <Button
                  tone="accent"
                  size="sm"
                  busy={afterBusy}
                  disabled={afterBusy}
                  testId="todo-detail-prerequisites-apply"
                  onClick={() => void savePrerequisites()}
                  className="h-7 px-2.5 text-xs whitespace-nowrap"
                >
                  {t("todos.reorganize_apply")}
                </Button>
              </div>
            </div>
          )}
        </section>
      )}
    </>
  );
}
