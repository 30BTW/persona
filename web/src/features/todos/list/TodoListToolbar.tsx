import { t } from "../../../i18n";
import { TODO_KIND_FILTERS, TODO_LIST_FILTERS, TODO_LIST_FILTERS_V2, TODO_LIST_SORTS, type TodoKindFilter, type TodoListFilter, type TodoListSort } from "../../../lib/todo-list-filter";
import { cx, IconButton, Menu, useMenu } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import type { MenuItem } from "../../../ui/menu-model";
import { SearchField } from "../../../ui/SearchField";
import { setPref } from "../preferences";

import type { useTodoReorganize } from "../dialogs/useTodoReorganize";
import { TodoCategoryFilter } from "../categories/TodoCategoryFilter";
import { filterLabel, kindFilterLabel, sortLabel } from "./list-labels";
import type { TodoGrouping } from "./list-types";
import { GROUPING_KEY } from "./list-types";
import { BulkModeButton } from "./TodoBulkParts";
import type { TodoBulk } from "./useTodoBulk";
import type { useTodoList } from "./useTodoList";

export function TodoListToolbar({
  model, todosV2, todosLoaded, reorganize, bulk, manageCategories,
}: {
  model: ReturnType<typeof useTodoList>;
  todosV2: boolean;
  todosLoaded: boolean;
  reorganize: Pick<ReturnType<typeof useTodoReorganize>, "reorganizeMode" | "toggleReorganizeMode">;
  /** Selecting several to-dos (2026-12-01): its Select sits before the grouping in the single v2 row. */
  bulk?: TodoBulk;
  manageCategories?: () => void;
}) {
  const {
    requestMode, search, setSearch, listFilter, listSort, filterCounts, chooseFilter, chooseSort,
    effectiveKindFilter, setKindFilter, grouping, chosenGrouping, setGrouping, byDirection, directionPending, byRequest, byDue,
    categories, categoryFilter, setCategoryFilter,
  } = model;
  const { reorganizeMode, toggleReorganizeMode } = reorganize;
  const showDirection = byDirection || directionPending;
  const showRequest = byRequest || (chosenGrouping === "request" && !todosLoaded);
  const chooseGrouping = (next: TodoGrouping) => {
    setPref(GROUPING_KEY, next);
    setGrouping(next);
  };
  const categoryGrouping = categories.length ? [{ v: "category" as const, label: t("todo-categories.group") }] : [];
  const categoryControl = categories.length > 0 && !requestMode && (
    <TodoCategoryFilter categories={categories} value={categoryFilter} onChange={setCategoryFilter} />
  );

  return todosV2 ? (
    <div className="flex flex-col gap-1.5 px-2.5 py-2" data-testid="todos-v2-toolbar">
      <div className="flex items-center gap-1.5">
        {!requestMode && (
          <>
            <div className="min-w-0 flex-1">
              <SearchField tone="inset" value={search} onChange={setSearch} placeholder={t("todos.search_placeholder")} />
            </div>
            <TodoListControls filter={listFilter} sort={listSort} counts={filterCounts} todosV2={todosV2} onFilter={chooseFilter} onSort={chooseSort}
              kind={{ value: effectiveKindFilter, onChange: setKindFilter }} />
            {bulk && <BulkModeButton bulk={bulk} />}
            <button
              type="button"
              aria-label={reorganizeMode ? t("todos.reorganize_done") : t("todos.reorganize_toggle")}
              title={reorganizeMode ? t("todos.reorganize_done") : t("todos.reorganize_toggle")}
              aria-pressed={reorganizeMode}
              data-testid="todos-reorganize-toggle"
              onClick={toggleReorganizeMode}
              className={cx(
                "touch-hit flex size-7 shrink-0 items-center justify-center rounded-control transition-colors focus-visible:outline-2 focus-visible:outline-accent",
                reorganizeMode
                  ? "bg-accent-ink text-surface hover:brightness-105"
                  : "text-ink-3 hover:bg-hover hover:text-ink",
              )}
            >
              <Icon name="layers" size={14} />
            </button>
          </>
        )}
        {/* grouping stays available in request mode, pushed right when the search row is hidden */}
        <div className={cx("flex shrink-0 items-center", requestMode && "ml-auto")}>
          <TodoGroupingMenu
            grouping={grouping}
            options={[
              { v: "status", label: t("todos.grouping_v2_status") },
              // the hub's due buckets (#19376): only a board that carries them offers the choice
              ...(byDue ? [{ v: "due" as const, label: t("todos.grouping_v2_due") }] : []),
              ...(showDirection ? [{ v: "direction" as const, label: t("todos.grouping_v2_direction") }] : []),
              { v: "folder", label: t("todos.grouping_v2_folder") },
              ...categoryGrouping,
              ...(showRequest ? [{ v: "request" as const, label: t("todos.grouping_v2_request") }] : []),
            ]}
            icon
            onChange={chooseGrouping}
            manageCategories={manageCategories}
          />
        </div>
      </div>
      {categoryControl}
    </div>
  ) : (
    <>
    <div className="flex items-center gap-2 p-3">
      {/* the graph shows every request: a search or a due-date filter has nothing to narrow there */}
      {!requestMode && (
        <>
          <div className="min-w-0 flex-1">
            <SearchField tone="inset" value={search} onChange={setSearch} placeholder={t("todos.search_placeholder")} />
          </div>
          <TodoListControls filter={listFilter} sort={listSort} counts={filterCounts} todosV2={todosV2} onFilter={chooseFilter} onSort={chooseSort} />
        </>
      )}
      {/* one button naming the grouping, its menu the same choices (D-5) */}
      <div className={cx("flex shrink-0 items-center", requestMode && "ml-auto")}>
        <TodoGroupingMenu
          grouping={grouping}
          options={[
            { v: "status", label: t("todos.grouping_status") },
            { v: "folder", label: t("todos.grouping_folder") },
            ...categoryGrouping,
            ...(showDirection ? [{ v: "direction" as const, label: t("todos.grouping_direction") }] : []),
            ...(showRequest ? [{ v: "request" as const, label: t("todos.grouping_request") }] : []),
          ]}
          onChange={chooseGrouping}
          manageCategories={manageCategories}
        />
      </div>
      {bulk && !requestMode && <BulkModeButton bulk={bulk} />}
    </div>
    {categoryControl && <div className="px-3 pb-2">{categoryControl}</div>}
    </>
  );
}

/** The grouping as one labeled button whose menu picks another (#14830, #16939; the default list's since D-5): `options`
 *  in the menu's order, `icon` a mark of the grouping before its name (todos_v2). */
function TodoGroupingMenu({
  grouping,
  options,
  icon = false,
  onChange,
  manageCategories,
}: {
  grouping: TodoGrouping;
  options: readonly { v: TodoGrouping; label: string }[];
  icon?: boolean;
  onChange: (g: TodoGrouping) => void;
  manageCategories?: () => void;
}) {
  const menu = useMenu();
  const activeLabel = options.find((o) => o.v === grouping)?.label ?? options[0]?.label;
  const items: MenuItem[] = [
    { key: "grouping-heading", label: t("todos.grouping_label"), heading: true, onSelect: () => {} },
    ...options.map((o): MenuItem => ({
      key: `grouping-${o.v}`,
      label: o.label,
      checked: o.v === grouping,
      radio: true,
      onSelect: () => onChange(o.v),
    })),
  ];
  if (manageCategories) items.push({
    key: "manage-categories", icon: "tag", divider: true, label: t("todo-categories.manage"), onSelect: manageCategories,
  });
  return (
    <>
      <span data-testid="todos-grouping-menu" data-grouping={grouping} className="relative inline-flex shrink-0">
        <button
          type="button"
          data-testid="todos-grouping-trigger"
          aria-label={`${t("todos.grouping_label")}: ${activeLabel}`}
          aria-haspopup="menu"
          aria-expanded={Boolean(menu.anchor)}
          onClick={menu.open}
          className={cx(
            "touch-hit inline-flex h-8 shrink-0 items-center gap-1 rounded-control bg-inset px-2.5 text-submeta font-medium whitespace-nowrap shadow-hairline transition-colors focus-visible:outline-2 focus-visible:outline-accent",
            grouping !== "status" || Boolean(menu.anchor)
              ? "bg-surface text-ink"
              : "text-ink-2 hover:bg-hover hover:text-ink",
          )}
        >
          {icon && (
            <Icon
              name={grouping === "direction" ? "target" : grouping === "folder" ? "folder" : grouping === "category" ? "tag" : grouping === "due" ? "calendar" : "list"}
              size={12}
              stroke={2}
              className="shrink-0 text-ink-3"
            />
          )}
          <span data-testid="todos-grouping-label">{activeLabel}</span>
          <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 opacity-60" />
        </button>
      </span>
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} align="right" width={180} items={items} />}
    </>
  );
}

/** Beside the search field: the filter as a chip that clears it, and one menu whose sections pick the to-do type
 *  (v2 only, folded in from the former standalone segmented control), the filter (with how many each shows) and the
 *  order inside the sections. Both lists start as All and Recent activity, the list as it was. */
function TodoListControls({
  filter,
  sort,
  counts,
  todosV2,
  onFilter,
  onSort,
  kind,
}: {
  filter: TodoListFilter;
  sort: TodoListSort;
  counts: Record<TodoListFilter, number>;
  todosV2?: boolean;
  onFilter: (f: TodoListFilter) => void;
  onSort: (s: TodoListSort) => void;
  /** v2 only: the to-do type choice that used to be its own segmented control, folded into this menu (#18023). */
  kind?: { value: TodoKindFilter; onChange: (k: TodoKindFilter) => void };
}) {
  const menu = useMenu();
  const filterOptions = todosV2 ? TODO_LIST_FILTERS_V2 : TODO_LIST_FILTERS;
  const items: MenuItem[] = [
    ...(kind ? [
      { key: "kind", label: t("todos.kind_filter_label"), heading: true, onSelect: () => {} },
      ...TODO_KIND_FILTERS.map((k): MenuItem => ({
        key: `kind-${k}`,
        label: kindFilterLabel(k),
        checked: kind.value === k,
        radio: true,
        onSelect: () => kind.onChange(k),
      })),
    ] : []),
    { key: "show", label: t("todos.filter_show"), heading: true, divider: Boolean(kind), onSelect: () => {} },
    ...filterOptions.map((f): MenuItem => ({ key: `filter-${f}`, label: filterLabel(f), hint: String(counts[f]), checked: f === filter, radio: true, onSelect: () => onFilter(f) })),
    { key: "sort", label: t("todos.sort_by"), heading: true, divider: true, onSelect: () => {} },
    ...TODO_LIST_SORTS.map((s): MenuItem => ({ key: `sort-${s}`, label: sortLabel(s, todosV2), checked: s === sort, radio: true, onSelect: () => onSort(s) })),
  ];
  return (
    <>
      {filter !== "all" && (
        <button
          type="button"
          data-testid="todos-filter-chip"
          aria-label={t("todos.filter_clear", { filter: filterLabel(filter) })}
          onClick={() => onFilter("all")}
          className="touch-hit flex h-7 shrink-0 items-center gap-1 rounded-full bg-accent-tint px-2.5 text-[12px] font-medium whitespace-nowrap text-accent-ink hover:bg-accent-tint/70"
        >
          {filterLabel(filter)}
          <Icon name="x" size={10} stroke={2.4} />
        </button>
      )}
      {/* a dot while the filter, the type or the order is not the default, as iOS fills its mark: the list is not as it was */}
      <span data-testid="todos-filter" data-filter={filter} data-sort={sort} data-kind={kind?.value ?? "all"} className="relative inline-flex shrink-0">
        <IconButton icon="filter" label={t("todos.filter_label")} onClick={menu.open} active={Boolean(menu.anchor)} />
        {(filter !== "all" || sort !== "recent" || (kind && kind.value !== "all")) && (
          <span data-testid="todos-filter-changed" aria-hidden className="pointer-events-none absolute top-0.5 right-0.5 size-1.5 rounded-full bg-accent" />
        )}
      </span>
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} align="right" width={224} items={items} />}
    </>
  );
}

/** What waits on the user outside the active filters, over the sections: Needs you is filtered too, never silently. */
export function HiddenWaitingLine({ count, filterLabelText, onShowAll }: { count: number; filterLabelText: string; onShowAll: () => void }) {
  return (
    <div data-testid="todos-hidden-waiting" className="mx-1 mb-1 flex items-center gap-2 rounded-control bg-status-needs/10 px-2.5 py-2 text-[12px] text-ink-2">
      <span className="size-1.5 shrink-0 rounded-full bg-status-needs" aria-hidden />
      <span className="min-w-0 flex-1">{t("todos.filter_hidden_waiting", { count, filter: filterLabelText })}</span>
      <button type="button" onClick={onShowAll} className="shrink-0 font-medium whitespace-nowrap text-accent-ink hover:underline">
        {t("todos.filter_show_all")}
      </button>
    </div>
  );
}
