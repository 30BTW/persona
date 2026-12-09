import { lazy, Suspense, type RefObject } from "react";
import type { DecisionQueueItem } from "../dialogs/DecisionQueuePanel";
import { SharedBlockersStrip } from "../../../components/SharedBlockersStrip";
import { t } from "../../../i18n";
import type { SessionLookup, Todo } from "../../../lib/todos";
import type { Machine } from "../../../lib/types";
import { Button, Loading } from "../../../ui/atoms";
import { Empty } from "../../../views/assistant/parts";
import { OfflineState, type useShownOffline } from "../../../views/ManagerParts";
import { TodoBoard } from "../../../views/TodoBoard";

import { TodoDecisionQueueTrigger } from "../dialogs/TodoDecisionQueueTrigger";
import { TodoReorganizeBar } from "../dialogs/TodoReorganizeBar";
import { ReorganizeVisibilityContext, type useTodoReorganize } from "../dialogs/useTodoReorganize";
import type { useTodoProjection } from "../useTodoProjection";
import type { useTodoSeen } from "../useTodoSeen";
import { TodoBulkContext, useBulkOn } from "./bulk-store";
import type { TodoRowMenuOpener } from "./list-types";
import { TodoBulkBar } from "./TodoBulkBar";
import { TodoListScroller } from "./TodoListScroller";
import { TodoListSections } from "./TodoListSections";
import { HiddenWaitingLine, TodoListToolbar } from "./TodoListToolbar";
import type { TodoBulk } from "./useTodoBulk";
import type { useTodoList } from "./useTodoList";

const TodoRequestGraph = lazy(() => import("../../../views/TodoRequestGraph"));

export function TodoList({
  model, projection, reorganize, seen, todos, todosLoaded, todosError, todosV2, offline,
  boardOn, calendarOn, split, activeId, listBox, lookup, machines, decisionQueueItems,
  setDecisionQueueOpen, openFromList, openPrerequisiteTodo, openDirectionSources, focusDetailPane, openRowMenu, toggleDone, onNew, bulk, manageCategories,
}: {
  model: ReturnType<typeof useTodoList>;
  projection: ReturnType<typeof useTodoProjection>;
  reorganize: ReturnType<typeof useTodoReorganize>;
  seen: ReturnType<typeof useTodoSeen>;
  todos: Todo[];
  todosLoaded: boolean;
  todosError: string | null;
  todosV2: boolean;
  offline: ReturnType<typeof useShownOffline>;
  boardOn: boolean;
  calendarOn: boolean;
  split: boolean;
  activeId?: string;
  listBox: RefObject<HTMLDivElement | null>;
  lookup: SessionLookup;
  machines: Machine[];
  decisionQueueItems: readonly DecisionQueueItem[];
  setDecisionQueueOpen: (open: boolean) => void;
  openFromList: (id: string) => void;
  openPrerequisiteTodo: (id: string) => void;
  openDirectionSources: (directionId: string) => void;
  focusDetailPane: (id: string) => void;
  openRowMenu: TodoRowMenuOpener;
  toggleDone: (todo: Todo, open?: boolean) => void;
  onNew: () => void;
  /** Selecting several to-dos and acting on them at once (2026-12-01). */
  bulk?: TodoBulk;
  manageCategories?: () => void;
}) {
  const {
    grouping, requestMode, directionPending, directionSections, directionUnlisted, directionRest,
    search, listFilter, categoryFilter, setCategoryFilter, activeBlocker, setSelectedBlockerKey, visibleTodoIds, sharedBlockers,
    hiddenWaitingCount, activeFilterSummary, hasAnyFilter, hasNonSearchFilter, clearAllFilters, clearSearchAndFilters,
    filteredUncompleted, filteredCompleted, filteredCancelled, hasCompleted, hasOlderClosed, retrying, retryTodos,
  } = model;
  const { boardProjection, serverBoard, sectionOf, projectedNeeds, projectName, tick, resolveDirection, reorganizeDirections } = projection;
  const { reorganizeMode, reorganizeRegistry, reorganizeProps } = reorganize;
  // while selecting, moving through the rows with the keys only moves: nothing opens beside the list
  const selecting = useBulkOn(bulk?.store ?? null);

  return (
    // the rows read whether the list is selecting several, and which (bulk-store.ts)
    <TodoBulkContext.Provider value={bulk?.store ?? null}>
      {!boardOn && !requestMode && (
        <div className="sr-only" role="status" aria-live="polite" aria-atomic="true" data-testid="todos-live-count">
          {hasAnyFilter
            ? t("todos.v2_live_filtered_count", {
                count: filteredUncompleted.length + filteredCompleted.length + filteredCancelled.length,
              })
            : ""}
        </div>
      )}
      {/* Search Bar / Compact Toolbar (List only; Board has no hidden filter) */}
      {!boardOn && <TodoListToolbar model={model} todosV2={todosV2} todosLoaded={todosLoaded} reorganize={reorganize} bulk={bulk} manageCategories={manageCategories} />}
      {!boardOn && todosV2 && !requestMode && decisionQueueItems.length >= 2 && (
        <TodoDecisionQueueTrigger decisionQueueItems={decisionQueueItems} setDecisionQueueOpen={setDecisionQueueOpen} />
      )}
      {!boardOn && todosV2 && !requestMode && sharedBlockers.length > 0 && (
        <SharedBlockersStrip
          blockers={sharedBlockers}
          selectedKey={activeBlocker?.key ?? null}
          onSelect={setSelectedBlockerKey}
          onOpenTodo={openPrerequisiteTodo}
          openableTodoIds={visibleTodoIds}
        />
      )}
      {!boardOn && todosV2 && !requestMode && reorganizeMode && (
        <TodoReorganizeBar todos={todos} reorganizeDirections={reorganizeDirections} reorganize={reorganize} />
      )}

      {/* List Content */}
      {boardOn ? (
        <TodoListScroller box={listBox}>
          {!todosLoaded && todos.length === 0 ? (
            <div className="flex justify-center py-16" data-testid="todos-loading"><Loading /></div>
          ) : todos.length === 0 && todosError ? (
            <Empty
              icon="todo"
              title={t("todos.load_failed")}
              action={<Button tone="secondary" icon="retry" busy={retrying} onClick={() => void retryTodos()}>{t("todos.retry")}</Button>}
            >
              {todosError}
            </Empty>
          ) : offline && todos.length === 0 ? (
            <OfflineState offline={offline} ring="ring-surface" className="py-14" />
          ) : boardProjection && (
            <TodoBoard
              todos={boardProjection.todos}
              lookup={lookup}
              triages={boardProjection.triages}
              serverBoard={serverBoard}
              sectionOf={sectionOf}
              projectedNeeds={projectedNeeds}
              projectName={projectName}
              tick={tick}
              selectedId={activeId}
              onOpen={openFromList}
              todosV2={todosV2}
              allTodos={todosV2 ? todos : undefined}
              effectiveDirectionOf={todosV2 ? resolveDirection : undefined}
            />
          )}
        </TodoListScroller>
      ) : requestMode ? (
        <Suspense fallback={<div className="flex justify-center py-16"><Loading /></div>}>
          <TodoRequestGraph todos={todos} lookup={lookup} machines={machines} selectedId={activeId} onOpenTodo={openFromList} />
        </Suspense>
      ) : (
        <ReorganizeVisibilityContext.Provider value={reorganizeRegistry}>
          <TodoListScroller
            box={listBox}
            activeId={activeId}
            syncOnMove={split && !selecting}
            enableKeyboardTriage={!calendarOn && !boardOn && !requestMode}
            onNavigate={openFromList}
            onFocusDetail={selecting ? undefined : focusDetailPane}
          >
            {(!todosLoaded && todos.length === 0) || (grouping === "direction" && directionPending) ? (
              <div className="flex justify-center py-16" data-testid="todos-loading">
                <Loading />
              </div>
            ) : todos.length === 0 && todosError ? (
              <Empty
                icon="todo"
                title={t("todos.load_failed")}
                action={
                  <Button tone="secondary" icon="retry" busy={retrying} onClick={() => void retryTodos()}>
                    {t("todos.retry")}
                  </Button>
                }
              >
                {todosError}
              </Empty>
            ) : (filteredUncompleted.length === 0 || (grouping === "direction" && directionSections.length === 0 && directionUnlisted === 0 && directionRest.length === 0)) && !hasCompleted && filteredCancelled.length === 0 && !hasOlderClosed ? (
              offline && todos.length === 0 ? (
                <OfflineState offline={offline} ring="ring-surface" className="py-14" />
              ) : search.trim() ? (
                <>
                  {hiddenWaitingCount > 0 && <HiddenWaitingLine count={hiddenWaitingCount} filterLabelText={activeFilterSummary} onShowAll={clearAllFilters} />}
                  <Empty
                    icon="search"
                    title={t("todos.no_match_title")}
                    action={
                      <Button tone="secondary" testId="todos-clear-search-filters" onClick={clearSearchAndFilters}>
                        {hasNonSearchFilter ? t("todos.v2_clear_search_and_filters") : t("todos.v2_clear_search")}
                      </Button>
                    }
                  >
                    {t("todos.no_match_body")}
                  </Empty>
                </>
              ) : listFilter !== "all" ? (
                // the filter left nothing (#3740): which, and the way back to every to-do
                <>
                  {hiddenWaitingCount > 0 && <HiddenWaitingLine count={hiddenWaitingCount} filterLabelText={activeFilterSummary} onShowAll={clearAllFilters} />}
                  <Empty
                    icon={listFilter === "stale" ? "clock" : "calendar"}
                    title={t(`todos.filter_empty_${listFilter}`)}
                    action={
                      <Button tone="secondary" onClick={clearAllFilters}>
                        {t("todos.filter_show_all")}
                      </Button>
                    }
                  >
                    {t("todos.filter_empty_body")}
                  </Empty>
                </>
              ) : activeBlocker ? (
                <>
                  {hiddenWaitingCount > 0 && <HiddenWaitingLine count={hiddenWaitingCount} filterLabelText={activeFilterSummary} onShowAll={clearAllFilters} />}
                  <Empty
                    icon="alertCircle"
                    title={t("todos.shared_blockers_empty")}
                    action={
                      <Button tone="secondary" onClick={() => setSelectedBlockerKey(null)}>
                        {t("todos.shared_blockers_clear")}
                      </Button>
                    }
                  >
                    {t("todos.filter_empty_body")}
                  </Empty>
                </>
              ) : categoryFilter !== null ? (
                <>
                  {hiddenWaitingCount > 0 && <HiddenWaitingLine count={hiddenWaitingCount} filterLabelText={activeFilterSummary} onShowAll={clearAllFilters} />}
                  <Empty icon="tag" title={t("todo-categories.empty")} action={
                    <Button tone="secondary" onClick={() => setCategoryFilter(null)}>{t("todo-categories.all")}</Button>
                  } />
                </>
              ) : (
                <Empty
                  icon="todo"
                  title={t("todos.empty_title")}
                  action={
                    <Button tone="accent" icon="plus" onClick={onNew}>
                      {t("todos.new_todo")}
                    </Button>
                  }
                >
                  {t("todos.empty_body")}
                </Empty>
              )
            ) : (
              <TodoListSections
                model={model}
                projection={projection}
                todosV2={todosV2}
                activeId={activeId}
                reorganizeProps={reorganizeProps}
                openFromList={openFromList}
                openDirectionSources={openDirectionSources}
                toggleDone={toggleDone}
                onSeen={seen.seenOn ? seen.onSeen : undefined}
                openRowMenu={openRowMenu}
              />
            )}
          </TodoListScroller>
          {bulk && <TodoBulkBar bulk={bulk} />}
        </ReorganizeVisibilityContext.Provider>
      )}
    </TodoBulkContext.Provider>
  );
}
