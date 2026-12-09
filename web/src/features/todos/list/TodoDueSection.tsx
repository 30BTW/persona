import { memo } from "react";
import { t } from "../../../i18n";
import type { TodoBoardDueKey } from "../../../lib/todo-board-wire";
import type { MergeTrainTodoBadge, Todo } from "../../../lib/todos";
import { useFolded } from "../../../lib/use-folded";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";

import type { TodoReorganizeSelection } from "../dialogs/useTodoReorganize";
import type { TodoDueSection as DueSection } from "../../tasks/due-groups";
import { useBulkSection } from "./bulk-store";
import type { TodoRowMenuOpener } from "./list-types";
import { BulkSectionToggle } from "./TodoBulkParts";
import type { TodoRowView } from "./todo-row-view";
import { TodoListItem } from "./TodoListItem";
import { OwnerMarkCount } from "./TodoRowMarks";

/** Overdue's title in the red the rows use for an overdue date; Today and Later as the other section titles. */
const DUE_TONE: Record<TodoBoardDueKey, string> = { overdue: "text-red", due_today: "text-ink-2", later: "text-ink-2" };

export function dueSectionTitle(key: TodoBoardDueKey): string {
  return t(`todos.due_group_${key}`);
}

/** One of the hub's due buckets (#19376) under By due date: a folding title with the hub's count, its to-dos in the
 *  hub's order, one row each (no merging or nesting, which would reorder them). */
export const TodoDueSection = memo(function TodoDueSection({
  section,
  views,
  allTodosById,
  reorganize,
  slim,
  forceOpen,
  mergeTrainByTodo,
  selectedId,
  onSelect,
  onToggleDone,
  onSeen,
  onMenu,
}: {
  section: DueSection;
  /** Its to-dos' row views, in the same order as section.todos. */
  views: readonly TodoRowView[];
  allTodosById?: ReadonlyMap<string, Todo>;
  reorganize?: TodoReorganizeSelection;
  slim?: boolean;
  forceOpen?: boolean;
  mergeTrainByTodo?: Readonly<Record<string, MergeTrainTodoBadge>>;
  selectedId: string | undefined;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  onSeen?: (id: string) => void;
  onMenu: TodoRowMenuOpener;
}) {
  const { key, todos, count } = section;
  const holds = todos.some((td) => td.id === selectedId);
  const [storedFolded, toggle] = useFolded(`todos-due:${key}`, false, { follow: true, holds });
  const folded = forceOpen ? false : storedFolded;
  const title = dueSectionTitle(key);
  // useBulkSection owns the mounted-row id list (observed from [data-todo] rows) and the selection state;
  // it takes the folded flag, not an id array (the #23834 call site passed memberIds and never attached ref,
  // which broke `tsc -b` and left the bulk toggle without a live state).
  const { ref: sectionRef, ids: memberIds, state: bulk } = useBulkSection(folded);
  const bulkShown = bulk !== undefined && !folded;
  return (
    <section ref={sectionRef} className={cx("mt-1 first:mt-0", bulkShown && "relative")} data-testid="todo-due-section" data-due={key} data-todos={count}>
      <button type="button" aria-expanded={!folded} onClick={toggle} className={cx("flex h-8 w-full min-w-0 items-center gap-1.5 rounded-control px-2 text-left text-label hover:bg-hover", bulkShown && "pr-20")}>
        <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 text-ink-3 opacity-60 transition-transform" style={{ transform: folded ? "rotate(-90deg)" : "none" }} />
        <span className={cx("min-w-0 flex-1 truncate font-semibold whitespace-nowrap", DUE_TONE[key])}>{title}</span>
        {folded && <OwnerMarkCount count={views.filter((v) => v.owner).length} />}
        <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{count}</span>
      </button>
      {bulk !== undefined && <BulkSectionToggle ids={memberIds} state={bulk} name={title} className="absolute top-1 right-1 h-6" />}
      {!folded && (
        <div className="flex flex-col gap-1 pt-0.5">
          {todos.map((todo, i) => (
            <TodoListItem
              key={todo.id}
              todo={todo}
              view={views[i]}
              selected={selectedId === todo.id}
              reorganizeSelected={reorganize?.selectedIds.has(todo.id)}
              onToggleReorganize={reorganize?.onToggle}
              slim={slim}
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
    </section>
  );
});
