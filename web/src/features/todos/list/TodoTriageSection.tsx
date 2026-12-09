import { memo, useMemo, useState } from "react";
import { t } from "../../../i18n";
import { stateName } from "../../../lib/state-labels";
import type { GoalFoldResult, GoalSummary } from "../../../lib/todo-goal-fold";
import type { TriageGroup, TriageRule, TriageSection } from "../../../lib/todo-triage";
import type { MergeTrainTodoBadge, Todo } from "../../../lib/todos";
import { useFolded } from "../../../lib/use-folded";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";

import type { TodoReorganizeSelection } from "../dialogs/useTodoReorganize";
import { useBulkSection } from "./bulk-store";
import { CanWaitGroup, CanWaitRecommendations, isCanWaitDecision } from "./CanWaitDecisions";
import { ClosedHistoryMore } from "./ClosedHistoryMore";
import type { ClosedHistory, TodoRowMenuOpener } from "./list-types";
import type { TodoRowView } from "./todo-row-view";
import { BulkSectionToggle } from "./TodoBulkParts";
import { TodoListItem } from "./TodoListItem";
import { ownerCount, OwnerMarkCount } from "./TodoRowMarks";
import { useTodoSearchFold } from "./useTodoSearchFold";

const SECTION_TONE: Record<TriageSection, string> = {
  waiting: "text-status-needs-ink",
  can_wait: "text-ink-2",
  working: "text-orange",
  parked: "text-ink-2",
  just_done: "text-green",
  check: "text-ink-2",
  other: "text-ink-2",
  todo: "text-ink-2",
  shelved: "text-ink-3",
  done: "text-ink-3",
  cancelled: "text-ink-3",
};

/** A section's title: agent states share the state names; only a section made entirely of unaccepted deliveries uses
 *  the awaiting-review wording. */
function sectionTitle(section: TriageSection, rules: readonly TriageRule[]): string {
  if (section === "waiting") return stateName("needs_you");
  if (section === "working") return stateName("working");
  if (section === "just_done" && rules.length > 0 && rules.every((rule) => rule === "finished_unseen")) {
    return t("todos.section_awaiting_review");
  }
  if (section === "just_done") return stateName("just_finished");
  return t(`todos.section_${section}`);
}

/** One status section (docs/assistant/todo-status-sop.md): a folding title with its count, a row per group of related
 *  to-dos. Every section starts open but Shelved and Done (#5707). */
export const TodoTriageSection = memo(function TodoTriageSection({
  section,
  someday = false,
  folded: foldedFirst,
  forceOpen,
  groups,
  count,
  views,
  goalFold,
  todosById,
  reorganize,
  slim,
  mergeTrainByTodo,
  selectedId,
  onSelect,
  onToggleDone,
  onRestore,
  onSeen,
  onMenu,
  closedHistory,
}: {
  section: TriageSection;
  /** The server's Someday group shares folding behavior with the legacy Inactive group. */
  someday?: boolean;
  /** Whether it starts folded: Shelved and Done (plus Parked under todos_v2). */
  folded: boolean;
  /** Temporary non-persistent override (e.g. while search is active) so matching rows in folded sections stay visible. */
  forceOpen?: boolean;
  groups: TriageGroup[];
  /** To-dos its rows list (a merged row holds several): the number its title shows (#3712, the same on iOS). */
  count: number;
  views: ReadonlyMap<string, TodoRowView>;
  /** Goal folding summary when todos_v2 is active (#14661); undefined otherwise. */
  goalFold?: GoalFoldResult;
  /** Loaded to-dos indexed by ID for resolving parent goal titles on unnested children under todos_v2 (#16939). */
  todosById?: ReadonlyMap<string, Todo>;
  reorganize?: TodoReorganizeSelection;
  /** Under todos_v2 (#14830), compact row and folded-section presentation. */
  slim?: boolean;
  mergeTrainByTodo?: Readonly<Record<string, MergeTrainTodoBadge>>;
  selectedId: string | undefined;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  onRestore: (id: string) => void;
  /** Got it on a Just finished row; unset while the hub keeps no seen marks. */
  onSeen?: (id: string) => void;
  onMenu: TodoRowMenuOpener;
  /** Older Done/Cancelled rows beyond the default closed window (#15683). */
  closedHistory?: ClosedHistory;
}) {
  const holds = groups.some(
    (g) =>
      g.members.some((m) => m.id === selectedId) ||
      Boolean(goalFold?.goals.get(g.lead.id)?.children.some((c) => c.todo.id === selectedId)),
  );
  const [storedFolded, toggleStoredFold] = useFolded(`todos-section:${section}`, foldedFirst, { follow: true, holds });
  const [folded, toggle] = useTodoSearchFold(storedFolded, toggleStoredFold, forceOpen);
  const title = someday ? t("todos.section_someday") : sectionTitle(section, groups.flatMap((g) => [...g.triage.values()].map((t) => t.rule)));
  const { ref: sectionRef, ids: memberIds, state: bulk } = useBulkSection<HTMLElement>(folded);
  const bulkShown = bulk !== undefined;
  const batchActions = !bulkShown && !reorganize;
  const canWaitGroups = section === "waiting" ? groups.filter((g) => g.members.every(isCanWaitDecision)) : [];
  const canWaitKeys = new Set(canWaitGroups.map((g) => g.key));
  const canWaitTodos = canWaitGroups.flatMap((g) => g.members);
  const olderCanWaitTodos = section === "can_wait" && batchActions
    ? groups.flatMap((g) => g.members).filter(isCanWaitDecision) : [];
  const renderRow = (g: TriageGroup) => (
    <TodoTriageRow
      key={g.key}
      group={g}
      views={views}
      goalInfo={goalFold?.goals.get(g.lead.id)}
      surfacedParent={goalFold?.surfacedParent}
      todosById={todosById}
      reorganize={reorganize}
      slim={slim}
      forceOpen={forceOpen}
      mergeTrainByTodo={mergeTrainByTodo}
      selectedId={selectedId}
      onSelect={onSelect}
      onToggleDone={onToggleDone}
      onRestore={onRestore}
      onSeen={onSeen}
      onMenu={onMenu}
    />
  );
  return (
    <section ref={sectionRef} className={cx("mt-1 first:mt-0", bulkShown && "relative")} data-testid="todo-section" data-section={section} data-count={groups.length} data-todos={count}>
      <button type="button" aria-expanded={!folded} onClick={() => {
        if (folded && closedHistory?.hasMore) closedHistory.onLoad();
        toggle();
      }} className={cx("flex h-8 w-full min-w-0 items-center gap-1.5 rounded-control px-2 text-left text-label hover:bg-hover", bulkShown && "pr-20")}>
        <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 text-ink-3 opacity-60 transition-transform" style={{ transform: folded ? "rotate(-90deg)" : "none" }} />
        <span className={cx("shrink-0 truncate font-semibold whitespace-nowrap", !(slim && folded && section === "parked") && "min-w-0 flex-1", SECTION_TONE[section])}>{title}</span>
        {slim && folded && section === "parked" && (
          <span data-testid="todo-section-folded-hint" className="min-w-0 flex-1 truncate text-submeta text-ink-3">
            · {t("todos.parked_folded_hint")}
          </span>
        )}
        {folded && <OwnerMarkCount count={ownerCount(groups.flatMap((g) => g.members), views)} />}
        <span className="shrink-0 text-[11px] text-ink-3 tabular-nums">{count}</span>
      </button>
      {bulkShown && <BulkSectionToggle ids={memberIds} state={bulk} name={title} className="absolute top-1 right-1 h-6" />}
      {!folded && section === "shelved" && !someday && <p className="px-2.5 pb-1 text-[11.5px] text-ink-3">{t("todos.shelved_hint")}</p>}
      {!folded && (
        // the default rows sit on the list, a hairline between them and none under the last (D-5: in CSS, so a reorder
        // redraws no row); todos_v2's rows keep their gap
        <div className={cx("flex flex-col pt-0.5", slim ? "gap-1" : "[&>:last-child>[data-todo]:last-child>:last-child]:border-transparent")}>
          {olderCanWaitTodos.length > 0 && <CanWaitRecommendations todos={olderCanWaitTodos} />}
          {groups.filter((g) => !canWaitKeys.has(g.key)).map(renderRow)}
          {canWaitTodos.length > 0 && (
            <CanWaitGroup todos={canWaitTodos} selectedId={selectedId} forceOpen={forceOpen} batchActions={batchActions}>
              {canWaitGroups.map(renderRow)}
            </CanWaitGroup>
          )}
          {closedHistory && <ClosedHistoryMore active={!folded} {...closedHistory} />}
        </div>
      )}
    </section>
  );
});

/** Keeps the pinned display order of still-present members while appending newly joined members at the end. */
function mergePinnedOrder(pinned: readonly string[], members: readonly Todo[]): string[] {
  const present = new Set(members.map((m) => m.id));
  const out = pinned.filter((id) => present.has(id));
  const seen = new Set(out);
  for (const m of members) if (!seen.has(m.id)) out.push(m.id);
  return out;
}

/** A section's row: the group's lead, and its related to-dos under "N related" (same PR, issue, title or plan). */
function TodoTriageRow({
  group,
  views,
  goalInfo,
  surfacedParent,
  todosById,
  reorganize,
  slim,
  forceOpen,
  mergeTrainByTodo,
  selectedId,
  onSelect,
  onToggleDone,
  onRestore,
  onSeen,
  onMenu,
}: {
  group: TriageGroup;
  views: ReadonlyMap<string, TodoRowView>;
  goalInfo?: GoalSummary;
  surfacedParent?: ReadonlyMap<string, Todo>;
  todosById?: ReadonlyMap<string, Todo>;
  reorganize?: TodoReorganizeSelection;
  slim?: boolean;
  forceOpen?: boolean;
  mergeTrainByTodo?: Readonly<Record<string, MergeTrainTodoBadge>>;
  selectedId: string | undefined;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  onRestore: (id: string) => void;
  onSeen?: (id: string) => void;
  onMenu: TodoRowMenuOpener;
}) {
  // When selection lands on a non-lead member (deep link, click, or a live tick demoting the selected lead),
  // latch the row open so it stays expanded even if that member later becomes lead again (#12417).
  const selectedOtherId = group.members.slice(1).some((m) => m.id === selectedId) ? selectedId : undefined;
  const [opened, setOpened] = useState(selectedOtherId !== undefined);
  const [seenSelectedOtherId, setSeenSelectedOtherId] = useState(selectedOtherId);
  // While expanded, pin member positions so live activity ticks that swap `group.lead` never jump rows under the cursor.
  const [pinnedOrder, setPinnedOrder] = useState<string[] | null>(() => (selectedOtherId !== undefined ? group.members.map((m) => m.id) : null));

  if (selectedOtherId !== seenSelectedOtherId) {
    setSeenSelectedOtherId(selectedOtherId);
    if (selectedOtherId !== undefined && !opened) {
      setOpened(true);
      setPinnedOrder(group.members.map((m) => m.id));
    }
  }

  // Under todos_v2 (#14661), expand folded goal children on demand or when deep-linked directly to a folded child.
  const selectedFoldedChildId = goalInfo?.children.some((c) => c.todo.id === selectedId && !c.blocker) ? selectedId : undefined;
  const [goalExpandedState, setGoalExpanded] = useState(selectedFoldedChildId !== undefined);
  const [seenFoldedChildId, setSeenFoldedChildId] = useState(selectedFoldedChildId);
  if (selectedFoldedChildId !== seenFoldedChildId) {
    setSeenFoldedChildId(selectedFoldedChildId);
    if (selectedFoldedChildId !== undefined && !goalExpandedState) setGoalExpanded(true);
  }
  const [goalFolded, toggleGoalExpanded] = useTodoSearchFold(!goalExpandedState, () => setGoalExpanded((v) => !v), forceOpen);
  const goalExpanded = !goalFolded;

  if (opened && pinnedOrder) {
    const nextOrder = mergePinnedOrder(pinnedOrder, group.members);
    if (nextOrder.length !== pinnedOrder.length || nextOrder.some((id, i) => id !== pinnedOrder[i])) {
      setPinnedOrder(nextOrder);
    }
  }

  const displayMembers = useMemo(() => {
    if (!opened || !pinnedOrder) return group.members;
    const byId = new Map(group.members.map((m) => [m.id, m]));
    const ordered: Todo[] = [];
    for (const id of pinnedOrder) {
      const m = byId.get(id);
      if (m) {
        ordered.push(m);
        byId.delete(id);
      }
    }
    for (const m of byId.values()) ordered.push(m);
    return ordered;
  }, [opened, pinnedOrder, group.members]);

  const lead = displayMembers[0] ?? group.lead;
  const others = displayMembers.slice(1);
  const toggleOpen = () => {
    if (opened) {
      setOpened(false);
      setPinnedOrder(null);
    } else {
      setOpened(true);
      setPinnedOrder(group.members.map((m) => m.id));
    }
  };
  const item = (td: Todo, isLead = false) => (
    <TodoListItem
      key={td.id}
      todo={td}
      view={views.get(td.id)!}
      selected={selectedId === td.id}
      reorganizeSelected={reorganize?.selectedIds.has(td.id)}
      onToggleReorganize={reorganize?.onToggle}
      slim={slim}
      todosById={slim && td.wait != null ? todosById : undefined}
      mergeTrainBadge={mergeTrainByTodo?.[td.id]}
      onSelect={onSelect}
      onToggleDone={onToggleDone}
      section={group.triage.get(td.id)?.section}
      onRestore={onRestore}
      onSeen={onSeen}
      onMenu={onMenu}
      goalSummary={
        isLead && goalInfo
          ? {
              done: goalInfo.done,
              total: goalInfo.total,
              blockedCount: goalInfo.blockedCount,
              expanded: goalExpanded,
              onToggle: toggleGoalExpanded,
            }
          : undefined
      }
      parentGoalTitle={
        surfacedParent?.get(td.id)?.title ??
        (slim && td.part_of ? todosById?.get(td.part_of)?.title : undefined)
      }
    />
  );
  return (
    <div data-testid="todo-triage-row" data-id={lead.id} data-group-key={group.key} data-members={displayMembers.length}>
      {item(lead, true)}
      {goalExpanded && goalInfo && goalInfo.children.length > 0 && (
        <div
          data-testid="todo-goal-children"
          data-parent={lead.id}
          className="ml-6 mt-1 flex flex-col gap-1 border-l border-line pl-2"
        >
          {goalInfo.children.map((child) => (
            <TodoListItem
              key={child.todo.id}
              todo={child.todo}
              view={views.get(child.todo.id)!}
              selected={selectedId === child.todo.id}
              reorganizeSelected={reorganize?.selectedIds.has(child.todo.id)}
              onToggleReorganize={reorganize?.onToggle}
              slim={slim}
              todosById={slim && child.todo.wait != null ? todosById : undefined}
              mergeTrainBadge={mergeTrainByTodo?.[child.todo.id]}
              onSelect={onSelect}
              onToggleDone={onToggleDone}
              section={child.section}
              onRestore={onRestore}
              onSeen={onSeen}
              onMenu={onMenu}
            />
          ))}
        </div>
      )}
      {others.length > 0 && (
        <button
          type="button"
          aria-expanded={opened}
          onClick={toggleOpen}
          className="ml-9 flex h-7 items-center gap-1 rounded-control px-1.5 text-[11.5px] whitespace-nowrap text-ink-3 hover:bg-hover hover:text-ink-2"
        >
          <Icon name="chevron" size={10} stroke={2.4} className="transition-transform" style={{ transform: opened ? "none" : "rotate(-90deg)" }} />
          {t("todos.related", { count: others.length })}
          {!opened && <OwnerMarkCount count={ownerCount(others, views)} />}
        </button>
      )}
      {opened && others.length > 0 && <div className="ml-6 flex flex-col gap-1 border-l border-line pl-2">{others.map((m) => item(m))}</div>}
    </div>
  );
}
