import { memo, useCallback, useMemo, useState } from "react";
import { t } from "../../../i18n";
import type { Direction } from "../../../lib/direction-tree";
import { nestSectionHierarchy, type SectionHierarchyEntry } from "../../../lib/todo-goal-fold";
import { treeStateLabel, type TreeState } from "../../../lib/todo-tree";
import type { TriageSection } from "../../../lib/todo-triage";
import type { MergeTrainTodoBadge, Todo } from "../../../lib/todos";
import { useFolded } from "../../../lib/use-folded";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { DirectionCountsText } from "../../../views/DirectionMarks";
import type { TodoProjectGroup } from "../project-groups";

import type { TodoReorganizeSelection } from "../dialogs/useTodoReorganize";
import { useBulkSection } from "./bulk-store";
import type { TodoRowMenuOpener } from "./list-types";
import { DONE_UNCATEGORIZED_ID } from "./list-types";
import { BulkSectionToggle } from "./TodoBulkParts";
import type { TodoRowView } from "./todo-row-view";
import { TodoListItem } from "./TodoListItem";
import { ownerCount, OwnerMarkCount } from "./TodoRowMarks";
import { useTodoSearchFold } from "./useTodoSearchFold";

const TREE_TONE: Record<TreeState, string> = { needs_you: "text-status-needs-ink", working: "text-orange", bg_waiting: "text-status-waiting", waiting: "text-ink-2", done: "text-ink-3" };

/** Section-local parent/child hierarchy row for Direction and Project groupings under todos_v2 (#16939, #17938). */
function TodoHierarchyRow({
  entry,
  views,
  allTodosById,
  reorganize,
  slim,
  hideDirectionBadge,
  hideProjectBadge,
  contextGroupLabel,
  mergeTrainByTodo,
  selectedId,
  onSelect,
  onToggleDone,
  onSeen,
  onMenu,
}: {
  entry: SectionHierarchyEntry;
  views: ReadonlyMap<string, TodoRowView>;
  allTodosById?: ReadonlyMap<string, Todo>;
  reorganize?: TodoReorganizeSelection;
  slim?: boolean;
  hideDirectionBadge?: boolean;
  hideProjectBadge?: boolean;
  contextGroupLabel?: string;
  mergeTrainByTodo?: Readonly<Record<string, MergeTrainTodoBadge>>;
  selectedId: string | undefined;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  onSeen?: (id: string) => void;
  onMenu: TodoRowMenuOpener;
}) {
  const hasChildren = entry.children.length > 0;
  // Expanded by default in Direction and Project views so parent/child structure is immediately visible, with collapse toggle.
  const [expanded, setExpanded] = useState(true);
  const selectedChildId = hasChildren && entry.children.some((c) => c.todo.id === selectedId) ? selectedId : undefined;
  const [seenSelectedChildId, setSeenSelectedChildId] = useState(selectedChildId);
  if (selectedChildId !== seenSelectedChildId) {
    setSeenSelectedChildId(selectedChildId);
    if (selectedChildId !== undefined && !expanded) setExpanded(true);
  }
  const toggleExpanded = useCallback(() => setExpanded((v) => !v), []);

  return (
    <div data-testid="todo-hierarchy-row" data-id={entry.todo.id}>
      <TodoListItem
        todo={entry.todo}
        view={views.get(entry.todo.id)!}
        selected={selectedId === entry.todo.id}
        reorganizeSelected={reorganize?.selectedIds.has(entry.todo.id)}
        onToggleReorganize={reorganize?.onToggle}
        slim={slim}
        hideDirectionBadge={hideDirectionBadge}
        hideProjectBadge={hideProjectBadge}
        contextGroupLabel={contextGroupLabel}
        todosById={slim && entry.todo.wait != null ? allTodosById : undefined}
        mergeTrainBadge={mergeTrainByTodo?.[entry.todo.id]}
        onSelect={onSelect}
        onToggleDone={onToggleDone}
        onSeen={onSeen}
        onMenu={onMenu}
        goalSummary={
          hasChildren
            ? {
                done: entry.done,
                total: entry.total,
                blockedCount: entry.blockedCount,
                expanded,
                onToggle: toggleExpanded,
              }
            : undefined
        }
        parentGoalTitle={entry.parentGoalTitle}
      />
      {expanded && hasChildren && (
        <div
          data-testid="todo-goal-children"
          data-parent={entry.todo.id}
          className="ml-6 mt-1 flex flex-col gap-1 border-l border-line pl-2"
        >
          {entry.children.map((child) => (
            <TodoListItem
              key={child.todo.id}
              todo={child.todo}
              view={views.get(child.todo.id)!}
              selected={selectedId === child.todo.id}
              reorganizeSelected={reorganize?.selectedIds.has(child.todo.id)}
              onToggleReorganize={reorganize?.onToggle}
              slim={slim}
              hideDirectionBadge={hideDirectionBadge}
              hideProjectBadge={hideProjectBadge}
              contextGroupLabel={contextGroupLabel}
              todosById={slim && child.todo.wait != null ? allTodosById : undefined}
              mergeTrainBadge={mergeTrainByTodo?.[child.todo.id]}
              onSelect={onSelect}
              onToggleDone={onToggleDone}
              section={child.section}
              onSeen={onSeen}
              onMenu={onMenu}
            />
          ))}
        </div>
      )}
    </div>
  );
}

/** One project's open todos under a folding title with its Needs you / Working / Done (#2526). */
export const TodoProjectSection = memo(function TodoProjectSection({
  group,
  category = false,
  views,
  allTodosById,
  sectionOf,
  reorganize,
  slim,
  foldChildren,
  forceOpen,
  mergeTrainByTodo,
  selectedId,
  hideUnsortedHeader,
  onSelect,
  onToggleDone,
  onSeen,
  onMenu,
}: {
  group: TodoProjectGroup;
  category?: boolean;
  /** Its todos' row views, in the same order as group.todos. */
  views: readonly TodoRowView[];
  allTodosById?: ReadonlyMap<string, Todo>;
  sectionOf?: ReadonlyMap<string, TriageSection>;
  reorganize?: TodoReorganizeSelection;
  slim?: boolean;
  foldChildren?: boolean;
  forceOpen?: boolean;
  mergeTrainByTodo?: Readonly<Record<string, MergeTrainTodoBadge>>;
  selectedId: string | undefined;
  /** Under todos_v2 (#14642), omit the noisy "Unsorted / 未归类" placeholder header for uncategorized rows. */
  hideUnsortedHeader?: boolean;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  /** Got it on a row in Just finished (one closed in the last day stays in its folder until it is seen). */
  onSeen?: (id: string) => void;
  onMenu: TodoRowMenuOpener;
}) {
  const holds = group.todos.some((td) => td.id === selectedId);
  const [storedFolded, toggleStoredFold] = useFolded(group.key, group.folded, { follow: true, holds });
  const [folded, toggle] = useTodoSearchFold(storedFolded, toggleStoredFold, forceOpen);
  const viewById = useMemo(
    () => (foldChildren ? new Map(group.todos.map((td, i) => [td.id, views[i]])) : undefined),
    [foldChildren, group.todos, views],
  );
  const hierarchy = useMemo(
    () => (foldChildren ? nestSectionHierarchy(group.todos, allTodosById, sectionOf) : undefined),
    [foldChildren, group.todos, allTodosById, sectionOf],
  );
  const isNamedProject = !category && !group.unsorted;
  const { ref: sectionRef, ids: memberIds, state: bulk } = useBulkSection(folded);
  const bulkShown = bulk !== undefined;
  const hideProjectBadge = Boolean(slim && isNamedProject);
  const contextGroupLabel = slim && isNamedProject ? group.name : undefined;
  const renderRows = () =>
    slim && hierarchy && viewById
      ? hierarchy.map((entry) => (
          <TodoHierarchyRow
            key={entry.todo.id}
            entry={entry}
            views={viewById}
            allTodosById={allTodosById}
            reorganize={reorganize}
            slim={slim}
            hideProjectBadge={hideProjectBadge}
            contextGroupLabel={contextGroupLabel}
            mergeTrainByTodo={mergeTrainByTodo}
            selectedId={selectedId}
            onSelect={onSelect}
            onToggleDone={onToggleDone}
            onSeen={onSeen}
            onMenu={onMenu}
          />
        ))
      : group.todos.map((todo, i) => (
          <TodoListItem
            key={todo.id}
            todo={todo}
            view={views[i]}
            selected={selectedId === todo.id}
            reorganizeSelected={reorganize?.selectedIds.has(todo.id)}
            onToggleReorganize={reorganize?.onToggle}
            slim={slim}
            hideProjectBadge={hideProjectBadge}
            contextGroupLabel={contextGroupLabel}
            parentGoalTitle={todo.part_of ? allTodosById?.get(todo.part_of)?.title : undefined}
            todosById={slim && todo.wait != null ? allTodosById : undefined}
            mergeTrainBadge={mergeTrainByTodo?.[todo.id]}
            onSelect={onSelect}
            onToggleDone={onToggleDone}
            onSeen={onSeen}
            onMenu={onMenu}
          />
        ));
  if (hideUnsortedHeader && group.key === "todos-project:\u0000") {
    return (
      <div className="mt-1 first:mt-0 flex flex-col gap-1" data-testid="todo-group" data-group={group.key}>
        {renderRows()}
      </div>
    );
  }
  return (
    <div ref={sectionRef} className={cx("mt-1 first:mt-0", bulkShown && "relative")} data-testid="todo-group" data-group={group.key}>
      <button type="button" aria-expanded={!folded} onClick={toggle} className={cx("flex h-7 w-full min-w-0 items-center gap-1.5 rounded-control px-2 text-left text-[12px] text-ink-2 hover:bg-hover", bulkShown && "pr-20")}>
        <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 opacity-60 transition-transform" style={{ transform: folded ? "rotate(-90deg)" : "none" }} />
        <Icon name={category ? "tag" : "folder"} size={12} stroke={2} className="shrink-0 text-ink-3" />
        <span className="min-w-0 flex-1 truncate font-semibold">{group.name}</span>
        {folded && <OwnerMarkCount count={views.filter((v) => v.owner).length} />}
        <span className="shrink-0 text-[11px] text-ink-3 tabular-nums">{group.todos.length}</span>
        {!(group.area && group.state === "done") && (
          <span className={cx("shrink-0 text-[11px] font-semibold whitespace-nowrap", TREE_TONE[group.state])}>{treeStateLabel(group.state)}</span>
        )}
      </button>
      {bulkShown && <BulkSectionToggle ids={memberIds} state={bulk} name={group.name} className="absolute top-0.5 right-1 h-6" />}
      {!folded && (
        <div className="flex flex-col gap-1 pl-2 pt-0.5">
          {renderRows()}
        </div>
      )}
    </div>
  );
});

/** One pinned direction's open to-dos (#4352): its name (书记官 for the secretary's group) and the hub's two counts on a
 *  folding title, the to-dos in the tree's order. */
export const TodoDirectionSection = memo(function TodoDirectionSection({
  direction,
  title,
  todos,
  views,
  allTodosById,
  sectionOf,
  reorganize,
  slim,
  foldChildren,
  forceOpen,
  mergeTrainByTodo,
  completedCount = 0,
  onReviewCompleted,
  onOpenDirectionSources,
  selectedId,
  onSelect,
  onToggleDone,
  onSeen,
  onMenu,
}: {
  direction: Direction;
  title: string;
  todos: readonly Todo[];
  views: ReadonlyMap<string, TodoRowView>;
  allTodosById?: ReadonlyMap<string, Todo>;
  sectionOf?: ReadonlyMap<string, TriageSection>;
  reorganize?: TodoReorganizeSelection;
  slim?: boolean;
  foldChildren?: boolean;
  forceOpen?: boolean;
  mergeTrainByTodo?: Readonly<Record<string, MergeTrainTodoBadge>>;
  completedCount?: number;
  onReviewCompleted?: (directionKey: string) => void;
  onOpenDirectionSources?: (directionId: string) => void;
  selectedId: string | undefined;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  onSeen?: (id: string) => void;
  onMenu: TodoRowMenuOpener;
}) {
  const holds = todos.some((td) => td.id === selectedId);
  const [storedFolded, toggleStoredFold] = useFolded(`todos-direction:${direction.id}`, false, { holds });
  const [folded, toggle] = useTodoSearchFold(storedFolded, toggleStoredFold, forceOpen);
  const hierarchy = useMemo(
    () => (foldChildren ? nestSectionHierarchy(todos, allTodosById, sectionOf) : undefined),
    [foldChildren, todos, allTodosById, sectionOf],
  );
  const directionKey = direction.secretary ? DONE_UNCATEGORIZED_ID : direction.id;
  const contextGroupLabel = slim && !direction.secretary ? title : undefined;
  // Under todos_v2 (#17938), expanded direction headers omit the lone running arc next to "✓ Done N"
  // because every child row below already displays its own live StatusMark; folded headers keep it when
  // an Agent under the direction is actually running. Legacy mode preserves direction.running verbatim.
  const headerDirection = slim
    ? {
        ...direction,
        running: folded && todos.some((td) => views.get(td.id)?.dotState === "working"),
      }
    : direction;
  const showsDirectionNeeds = headerDirection.counts.needs_you > 0;
  const { ref: sectionRef, ids: memberIds, state: bulk } = useBulkSection(folded);
  return (
    <div ref={sectionRef} className="mt-1 first:mt-0" data-testid="todo-group" data-group={`direction:${direction.secretary ? "secretary" : direction.id}`}>
      <div className="flex min-w-0 items-center gap-1">
        <button type="button" aria-expanded={!folded} onClick={toggle} className="flex h-7 min-w-0 flex-1 items-center gap-1.5 rounded-control px-2 text-left text-[12px] text-ink-2 hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent [@media(pointer:coarse)]:min-h-11">
          <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 opacity-60 transition-transform" style={{ transform: folded ? "rotate(-90deg)" : "none" }} />
          <Icon name={direction.secretary ? (slim ? "inbox" : "person") : "target"} size={12} stroke={2} className="shrink-0 text-ink-3" />
          <span className="min-w-0 flex-1 truncate font-semibold" title={title}>{title}</span>
          {folded && !(slim && showsDirectionNeeds) && <OwnerMarkCount count={ownerCount(todos, views)} />}
          <DirectionCountsText direction={headerDirection} className="px-0.5" />
          {!(showsDirectionNeeds && headerDirection.counts.needs_you === todos.length) && (
            <span data-testid="todo-direction-open-count" className="shrink-0 text-submeta text-ink-3 tabular-nums">{todos.length}</span>
          )}
        </button>
        {bulk !== undefined && <BulkSectionToggle ids={memberIds} state={bulk} name={title} className="h-6" />}
        {slim && completedCount > 0 && onReviewCompleted && (
          <button
            type="button"
            data-testid="todo-direction-review-done"
            data-direction-id={directionKey}
            aria-label={t("todos.direction_review_done_label", { count: completedCount, direction: title })}
            title={t("todos.direction_review_done_label", { count: completedCount, direction: title })}
            onClick={(e) => {
              e.stopPropagation();
              onReviewCompleted(directionKey);
            }}
            className="touch-hit inline-flex h-6 shrink-0 items-center gap-1 rounded-chip px-1.5 text-submeta whitespace-nowrap text-ink-3 tabular-nums transition-colors hover:bg-hover hover:text-ink-2 focus-visible:outline-2 focus-visible:outline-accent"
          >
            <Icon name="check" size={10} stroke={2.2} className="shrink-0" />
            <span>{t("todos.direction_done_count", { count: completedCount })}</span>
          </button>
        )}
        {slim && !direction.secretary && onOpenDirectionSources && (
          <button
            type="button"
            data-testid="todo-direction-sources"
            data-direction-id={direction.id}
            aria-label={t("todos.direction_sources_label", { direction: title })}
            title={t("todos.direction_sources_label", { direction: title })}
            onClick={(e) => {
              e.stopPropagation();
              onOpenDirectionSources(direction.id);
            }}
            className="touch-hit inline-flex size-6 shrink-0 items-center justify-center rounded-chip text-ink-3 transition-colors hover:bg-hover hover:text-ink-2 focus-visible:outline-2 focus-visible:outline-accent"
          >
            <Icon name="sliders" size={11} stroke={2} className="shrink-0" />
          </button>
        )}
      </div>
      {!folded && (
        <div className="flex flex-col gap-1 pl-2 pt-0.5">
          {slim && hierarchy
            ? hierarchy.map((entry) => (
                <TodoHierarchyRow
                  key={entry.todo.id}
                  entry={entry}
                  views={views}
                  allTodosById={allTodosById}
                  reorganize={reorganize}
                  slim={slim}
                  hideDirectionBadge={slim}
                  contextGroupLabel={contextGroupLabel}
                  mergeTrainByTodo={mergeTrainByTodo}
                  selectedId={selectedId}
                  onSelect={onSelect}
                  onToggleDone={onToggleDone}
                  onSeen={onSeen}
                  onMenu={onMenu}
                />
              ))
            : todos.map((todo) => (
                <TodoListItem
                  key={todo.id}
                  todo={todo}
                  view={views.get(todo.id)!}
                  selected={selectedId === todo.id}
                  reorganizeSelected={reorganize?.selectedIds.has(todo.id)}
                  onToggleReorganize={reorganize?.onToggle}
                  slim={slim}
                  hideDirectionBadge={slim}
                  contextGroupLabel={contextGroupLabel}
                  parentGoalTitle={todo.part_of ? allTodosById?.get(todo.part_of)?.title : undefined}
                  todosById={slim && todo.wait != null ? allTodosById : undefined}
                  mergeTrainBadge={mergeTrainByTodo?.[todo.id]}
                  onSelect={onSelect}
                  onToggleDone={onToggleDone}
                  onSeen={onSeen}
                  onMenu={onMenu}
                />
              ))}
        </div>
      )}
    </div>
  );
});
