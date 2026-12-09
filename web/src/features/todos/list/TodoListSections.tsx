import { t } from "../../../i18n";
import { stateName } from "../../../lib/state-labels";
import { latestReview } from "../../../lib/supervision";
import { sortTriageGroups } from "../../../lib/todo-list-filter";
import { sectionStartsFoldedV2 } from "../../../lib/todo-slim-row";
import { FOLDED_SECTIONS, sectionStartsFolded } from "../../../lib/todo-triage";
import { openAsk, type Todo } from "../../../lib/todos";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";

import type { TodoReorganizeSelection } from "../dialogs/useTodoReorganize";
import type { useTodoProjection } from "../useTodoProjection";
import { sectionSize } from "./list-labels";
import type { TodoRowMenuOpener } from "./list-types";
import { DONE_UNCATEGORIZED_ID } from "./list-types";
import { TodoDueSection } from "./TodoDueSection";
import { TodoDirectionSection, TodoProjectSection } from "./TodoGroupSections";
import { TodoListHistory } from "./TodoListHistory";
import { HiddenWaitingLine } from "./TodoListToolbar";
import { TodoTriageSection } from "./TodoTriageSection";
import type { useTodoList } from "./useTodoList";

export function TodoListSections({
  model, projection, todosV2, activeId, reorganizeProps, openFromList, openDirectionSources, toggleDone, onSeen, openRowMenu,
}: {
  model: ReturnType<typeof useTodoList>;
  projection: ReturnType<typeof useTodoProjection>;
  todosV2: boolean;
  activeId?: string;
  reorganizeProps?: TodoReorganizeSelection;
  openFromList: (id: string) => void;
  openDirectionSources?: (directionId: string) => void;
  toggleDone: (todo: Todo, open?: boolean) => void;
  onSeen?: (id: string) => void;
  openRowMenu: TodoRowMenuOpener;
}) {
  const {
    byStatus, grouping, hasSearch, listFilter, hiddenWaitingCount, activeFilterSummary, clearAllFilters,
    globalNeedsYouTodos, jumpToNeedsYou,
    statusSectionOrder, displayTriaged, hasOlderClosed, boardStatus, views, goalFold, onRestore, closedHistory,
    listSort, directionSections, directionRest, directionUnlisted, completedCountByDirection, reviewDirectionCompleted,
    groupSections, sectionViews, dueSections, dueSectionViews,
  } = model;
  const { serverBoard, fromView, tick, todosById, mergeTrainByTodo, sectionOf, foldChildren, directionLabel } = projection;
  const forceOpen = hasSearch || listFilter === "stale";
  const directionTagOf = (todo: Todo): string | undefined =>
    views.get(todo.id)?.directionLabel ||
    todo.effective_direction_name?.trim() ||
    (todo.effective_direction_id ? directionLabel(todo.effective_direction_id) : undefined) ||
    (todo.direction_id ? directionLabel(todo.direction_id) : undefined) ||
    (todo.supervision?.supervisor ? directionLabel(todo.supervision.supervisor) : undefined);

  return byStatus ? (
    <div className="flex flex-col gap-1" data-testid="todos-sections" data-todo-source={serverBoard ? "board" : fromView ? "view" : undefined}>
      {hiddenWaitingCount > 0 && <HiddenWaitingLine count={hiddenWaitingCount} filterLabelText={activeFilterSummary} onShowAll={clearAllFilters} />}
      {statusSectionOrder.map((sec) =>
        displayTriaged.sections[sec].length === 0 && !((sec === "done" || sec === "cancelled") && hasOlderClosed) ? null : (
          <TodoTriageSection
            key={sec}
            section={sec}
            someday={sec === "shelved" && Boolean(boardStatus)}
            // Under todos_v2 (#14830), low-noise sections (parked, shelved, done, cancelled) start compactly folded;
            // legacy mode keeps fresh outcomes open.
            folded={todosV2 ? sectionStartsFoldedV2(sec) : sectionStartsFolded(sec, displayTriaged.sections[sec], tick)}
            forceOpen={forceOpen}
            groups={sortTriageGroups(displayTriaged.sections[sec], listSort)}
            count={boardStatus ? boardStatus.sectionCounts[sec] : sectionSize(displayTriaged, sec)}
            views={views}
            goalFold={goalFold}
            todosById={todosV2 ? todosById : undefined}
            reorganize={reorganizeProps}
            slim={todosV2}
            mergeTrainByTodo={todosV2 ? mergeTrainByTodo : undefined}
            selectedId={activeId}
            onSelect={openFromList}
            onToggleDone={toggleDone}
            onRestore={onRestore}
            onSeen={onSeen}
            onMenu={openRowMenu}
            closedHistory={sec === "done" || sec === "cancelled" ? closedHistory : undefined}
          />
        ),
      )}
    </div>
    ) : (
    <div className="flex flex-col gap-1">
      {hiddenWaitingCount > 0 && <HiddenWaitingLine count={hiddenWaitingCount} filterLabelText={activeFilterSummary} onShowAll={clearAllFilters} />}
      {globalNeedsYouTodos.length > 0 && (
        <section
          data-testid="todos-global-needs-you"
          aria-label={stateName("needs_you")}
          className="mb-1 flex flex-col gap-1 rounded-card bg-field px-2 py-2 shadow-hairline"
        >
          <div className="flex items-center gap-1.5 px-1">
            <span className="size-1.5 shrink-0 rounded-full bg-status-needs" aria-hidden />
            <span className="min-w-0 flex-1 truncate text-submeta font-semibold text-status-needs-ink">
              {stateName("needs_you")}
            </span>
            <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{globalNeedsYouTodos.length}</span>
            <button
              type="button"
              data-testid="todos-global-needs-you-all"
              onClick={jumpToNeedsYou}
              className="touch-hit shrink-0 rounded-sm px-1 text-submeta font-medium whitespace-nowrap text-accent-ink hover:underline focus-visible:outline-2 focus-visible:outline-accent"
            >
              {t("todos.global_needs_you_view_all")}
            </button>
          </div>
          <div className="flex flex-col gap-0.5">
            {globalNeedsYouTodos.map((todo) => {
              const dir = directionTagOf(todo);
              const ask = openAsk(todo);
              const review = latestReview(todo.supervision);
              const detail = ask?.verdict?.trim() || review?.reason?.trim() || review?.note?.trim();
              const selected = activeId === todo.id;
              return (
                <button
                  key={todo.id}
                  type="button"
                  data-needs-you-jump={todo.id}
                  onClick={() => openFromList(todo.id)}
                  className={cx(
                    "flex w-full min-w-0 items-center gap-2 rounded-control px-2 py-1.5 text-left transition-colors focus-visible:outline-2 focus-visible:outline-accent max-sm:min-h-11",
                    selected ? "bg-hover-2 text-ink" : "bg-surface text-ink hover:bg-hover",
                  )}
                >
                  <span className="min-w-0 flex-1">
                    <span className="flex min-w-0 items-center gap-1.5 max-sm:flex-col max-sm:items-start">
                      <span className="min-w-0 text-meta font-medium [overflow-wrap:anywhere] sm:truncate">{todo.title}</span>
                      {dir && (
                        <span
                          data-needs-you-direction
                          title={dir}
                          className="max-w-[10rem] shrink-0 truncate rounded-full border border-line px-1.5 text-submeta font-medium text-ink-2"
                        >
                          {dir}
                        </span>
                      )}
                    </span>
                    {detail && <span className="block text-submeta text-ink-2 [overflow-wrap:anywhere] sm:truncate">{detail}</span>}
                  </span>
                  <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />
                </button>
              );
            })}
          </div>
        </section>
      )}
      {grouping === "due" ? (
        <>
          {dueSections.map((sec) => (
            <TodoDueSection
              key={sec.key}
              section={sec}
              views={dueSectionViews.get(sec.key)!}
              allTodosById={todosV2 ? todosById : undefined}
              reorganize={reorganizeProps}
              slim={todosV2}
              forceOpen={forceOpen}
              mergeTrainByTodo={todosV2 ? mergeTrainByTodo : undefined}
              selectedId={activeId}
              onSelect={openFromList}
              onToggleDone={toggleDone}
              onSeen={onSeen}
              onMenu={openRowMenu}
            />
          ))}
          {directionRest.map(({ sec, groups }) => (
            <TodoTriageSection
              key={sec}
              section={sec}
              folded={sectionStartsFoldedV2(sec)}
              forceOpen={forceOpen}
              groups={groups}
              count={groups.reduce((n, g) => n + g.members.length, 0)}
              views={views}
              todosById={todosById}
              reorganize={reorganizeProps}
              slim
              mergeTrainByTodo={mergeTrainByTodo}
              selectedId={activeId}
              onSelect={openFromList}
              onToggleDone={toggleDone}
              onRestore={onRestore}
              onSeen={onSeen}
              onMenu={openRowMenu}
            />
          ))}
        </>
      ) : grouping === "direction" ? (
        <>
          {directionSections.map((g) => {
            const dirKey = g.d.secretary ? DONE_UNCATEGORIZED_ID : g.d.id;
            return (
              <TodoDirectionSection
                key={g.d.id}
                direction={g.d}
                title={g.title}
                todos={g.todos}
                views={views}
                allTodosById={todosV2 ? todosById : undefined}
                sectionOf={todosV2 ? sectionOf : undefined}
                reorganize={reorganizeProps}
                slim={todosV2}
                foldChildren={foldChildren}
                forceOpen={forceOpen}
                mergeTrainByTodo={todosV2 ? mergeTrainByTodo : undefined}
                completedCount={todosV2 ? (completedCountByDirection.get(dirKey) ?? 0) : 0}
                onReviewCompleted={todosV2 ? reviewDirectionCompleted : undefined}
                onOpenDirectionSources={todosV2 ? openDirectionSources : undefined}
                selectedId={activeId}
                onSelect={openFromList}
                onToggleDone={toggleDone}
                onSeen={onSeen}
                onMenu={openRowMenu}
              />
            );
          })}
          {directionUnlisted > 0 && (
            <p data-testid="todos-direction-unlisted" className="px-2 pt-1 text-[12px] text-ink-3">
              {t("todos.direction_unlisted", { count: directionUnlisted })}
            </p>
          )}
          {directionRest.map(({ sec, groups }) => (
            <TodoTriageSection
              key={sec}
              section={sec}
              folded={todosV2 ? sectionStartsFoldedV2(sec) : FOLDED_SECTIONS.has(sec)}
              forceOpen={forceOpen}
              groups={groups}
              count={groups.reduce((n, g) => n + g.members.length, 0)}
              views={views}
              todosById={todosV2 ? todosById : undefined}
              reorganize={reorganizeProps}
              slim={todosV2}
              mergeTrainByTodo={todosV2 ? mergeTrainByTodo : undefined}
              selectedId={activeId}
              onSelect={openFromList}
              onToggleDone={toggleDone}
              onRestore={onRestore}
              onSeen={onSeen}
              onMenu={openRowMenu}
            />
          ))}
        </>
      ) : groupSections.map((g) => (
        <TodoProjectSection
          key={g.key}
          group={g}
          category={grouping === "category"}
          views={sectionViews.get(g.key)!}
          allTodosById={todosV2 ? todosById : undefined}
          sectionOf={todosV2 ? sectionOf : undefined}
          reorganize={reorganizeProps}
          slim={todosV2}
          foldChildren={foldChildren}
          forceOpen={forceOpen}
          mergeTrainByTodo={todosV2 ? mergeTrainByTodo : undefined}
          selectedId={activeId}
          hideUnsortedHeader={todosV2}
          onSelect={openFromList}
          onToggleDone={toggleDone}
          onSeen={onSeen}
          onMenu={openRowMenu}
        />
      ))}
      <TodoListHistory
        model={model}
        todosById={todosById}
        todosV2={todosV2}
        activeId={activeId}
        reorganizeProps={reorganizeProps}
        openFromList={openFromList}
        toggleDone={toggleDone}
        openRowMenu={openRowMenu}
      />
    </div>
  );
}
