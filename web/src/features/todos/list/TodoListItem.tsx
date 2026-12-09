import { memo, useContext, useId, useLayoutEffect, useState, type MouseEvent, type ReactNode } from "react";
import { formatDate, t } from "../../../i18n";
import { useStore } from "../../../lib/store";
import { reviewBadge } from "../../../lib/supervision";
import { cancellationReason, seenCanFile, supersededSummary } from "../../../lib/todo-details";
import {
  isDeliveredUnseen,
  isPersonalSlimRow,
  repoCountOf,
  selectSlimLine2Badges,
  slimSecondaryCue,
  type SlimCueTone,
  type SlimLine2BadgeKind,
} from "../../../lib/todo-slim-row";
import { stepsWords } from "../../../lib/todo-steps";
import { boundThread, threadLine, todoThreadsOn } from "../../../lib/todo-thread";
import { checksAsOpen, openMergePRs, type TriageSection } from "../../../lib/todo-triage";
import { todoLook } from "../../../lib/todo-wait-reason";
import {
  heldDelivery,
  isAutoDone,
  isCancelled,
  isOverdue,
  openAsk,
  responsibleOf,
  strikesThrough,
  TODO_TONE_CLASS,
  todoDueText,
  todoRestLook,
  type MergeTrainTodoBadge,
  type Todo,
} from "../../../lib/todos";
import { Button, cx } from "../../../ui/atoms";
import { contextMenuProps } from "../../../ui/context-menu";
import { Icon } from "../../../ui/icons";
import { StatusMark } from "../../../ui/StatusMark";
import { Tag } from "../../../views/assistant/parts";
import { ReviewBadge } from "../../../views/assistant/Supervision";
import { TaskWaitInfo } from "../../../views/assistant/TaskWaitInfo";
import { UltraMark } from "../../../views/chat/Ultracode";
import { TodoAskLine } from "../../../views/TodoAsk";
import { prLink } from "../../../views/TodoStageBar";
import { formatRowRepoGate, formatRowRepoGateTitle, repoGatePRLook, repoGateTone, shouldShowRowRepoGate, type RepoGateTone } from "../../tasks/repo-gate";

import { ReorganizeVisibilityContext } from "../dialogs/useTodoReorganize";
import { mergeTrainBadgeText } from "../merge-train-labels";
import { TodoBulkContext, useBulkRow } from "./bulk-store";
import type { TodoRowMenuOpener } from "./list-types";
import { BulkBox, BulkError } from "./TodoBulkParts";
import type { TodoRowView } from "./todo-row-view";
import { OwnerMark } from "./TodoRowMarks";

const TONE_CLASS = TODO_TONE_CLASS;

interface TodoGoalRowControl {
  done: number;
  total: number;
  blockedCount: number;
  expanded: boolean;
  onToggle: () => void;
}

const SLIM_CUE_TONE: Record<SlimCueTone, string> = {
  attention: "text-status-needs-ink font-medium",
  red: "text-red",
  green: "text-green",
  orange: "text-orange",
  muted: "text-ink-3",
};

function slimMergeTrainBadgeText(badge: MergeTrainTodoBadge): string {
  if (badge.state === "queued" && badge.position > 0) {
    return t("todos.slim_mergetrain_queued", { position: badge.position });
  }
  return mergeTrainBadgeText(badge);
}

function normalizeBadgeLabel(label?: string): string {
  return label?.trim().toLowerCase() ?? "";
}

export const TodoListItem = memo(function TodoListItem({
  todo,
  view,
  selected,
  reorganizeSelected,
  onToggleReorganize,
  slim,
  hideDirectionBadge,
  hideProjectBadge,
  contextGroupLabel,
  todosById,
  onSelect,
  onToggleDone,
  section,
  onRestore,
  onSeen,
  onMenu,
  goalSummary,
  parentGoalTitle,
  mergeTrainBadge,
}: {
  todo: Todo;
  view: TodoRowView;
  selected: boolean;
  /** Under todos_v2 (#14758), whether this row is selected in batch reorganize mode. */
  reorganizeSelected?: boolean;
  onToggleReorganize?: (id: string) => void;
  /** Under todos_v2 (#14830), compact 1-line personal / max 2-line task row layout. */
  slim?: boolean;
  /** Under todos_v2 (#17938), omit redundant inline direction tag when rows sit inside a direction group. */
  hideDirectionBadge?: boolean;
  /** Under todos_v2 (#18706), omit redundant inline project tag when rows sit inside a named project group. */
  hideProjectBadge?: boolean;
  /** Under todos_v2 (#18706), outer group/filter header label used to suppress matching project/direction badges. */
  contextGroupLabel?: string;
  /** Optional lookup map passed for waiting slim rows so raw `todo_...` wait targets resolve cleanly. */
  todosById?: ReadonlyMap<string, Todo>;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  /** Its status section (#3156): a PR to merge shows its link, a shelved one its Restore, a Just finished one Got it. */
  section?: TriageSection;
  onRestore?: (id: string) => void;
  /** Got it (#5707), on a row in Just finished (`section`, else the view's). */
  onSeen?: (id: string) => void;
  onMenu?: TodoRowMenuOpener;
  /** Under todos_v2 (#14661), compact child-task progress & inline expand toggle on a top-level parent goal row. */
  goalSummary?: TodoGoalRowControl;
  /** Under todos_v2 (#14661), parent goal title shown on a surfaced `needs_you` child blocker. */
  parentGoalTitle?: string;
  /** Under todos_v2 (#16433), non-coercive same-repo merge-train queue position badge. */
  mergeTrainBadge?: MergeTrainTodoBadge;
}) {
  const { status, dotState, activeCount } = view;
  const effectiveSection = section ?? view.section;
  const parkedRow = effectiveSection === "parked";
  // the PR it waits on: its current one, or an earlier one still open (#7935)
  const wait = (slim ? todo.primary_wait : undefined) ?? todo.wait;
  const legacyMerges = wait == null && parkedRow ? openMergePRs(todo, Date.now()) : [];
  const openPR = wait?.kind === "pr_merge" || legacyMerges.length > 0;
  // its state word and tone; a waiting one's say what it waits on, attention only on the owner (#11090)
  const repoGateLook = slim ? repoGatePRLook : undefined;
  const look = todoLook(todo, status, view.wait, undefined, undefined, repoGateLook);
  const hasRestStatus = wait != null || Boolean(todoRestLook(todo, status, undefined, repoGateLook));
  // its steps as the hub counts them (#11858, lib/todo-steps.ts): in place of Not started, or after its Agent count
  const steps = goalSummary ? undefined : stepsWords(todo, status);
  const held = heldDelivery(todo);
  const responsible = responsibleOf(todo);
  const thread = useStore((s) => todoThreadsOn(s.features)) ? boundThread(todo) : undefined;
  // a failed start still waiting on the owner reads open, not done, with why it did not start (#3713), in every grouping
  const open = checksAsOpen(todo, effectiveSection);
  const executionLabel = open && !hasRestStatus && (status === "queued" || status === "not_started" || status === "working")
    ? <span data-testid="todo-status" className="shrink-0 whitespace-nowrap">{look.label}</span>
    : null;
  const completeLabel = todo.kind === "concern" ? t("todos.report_concern_action") : t("todos.complete_todo");
  const failedOpen = open && Boolean(todo.start_error);
  // Selecting several (2026-12-01): a check box in place of the tick ring, and a click, Space or Shift+click picks the
  // row instead of opening it; its menu waits until selecting ends
  const bulk = useBulkRow(todo.id);
  const bulkStore = useContext(TodoBulkContext);
  const highlighted = bulk ? bulk.selected : selected;
  const activate = (e: MouseEvent) => (bulk ? bulkStore?.toggle(todo.id, e.shiftKey) : onSelect(todo.id));
  const onRowClick = (e: MouseEvent<HTMLDivElement>) => {
    if ((e.target as HTMLElement).closest("button, a, input, select, textarea, summary")) return;
    activate(e);
  };
  const cueId = useId();
  const completionDescription = slim && isDeliveredUnseen(todo) ? cueId : undefined;
  // the row's own button: opens the to-do, or while selecting is the row's checkbox
  const openButton = (
    <button
      type="button"
      data-testid="todo-row-open"
      aria-label={todo.title}
      aria-describedby={completionDescription}
      role={bulk ? "checkbox" : undefined}
      aria-checked={bulk ? bulk.selected : undefined}
      aria-current={!bulk && selected ? "true" : undefined}
      // a Shift+click picks a range, not the page's text
      onMouseDown={bulk ? (e) => e.shiftKey && e.preventDefault() : undefined}
      onClick={activate}
      className="absolute inset-0 cursor-pointer rounded-[inherit] focus-visible:outline-2 focus-visible:outline-accent"
    />
  );
  // Its menu (#4429): a right click opens it at the pointer, the menu key and Shift+F10 on the row; while selecting
  // (the owner, 2026-12-03), a right click picks the row and opens what the selection bar does, for all picked
  const menu = bulk
    ? contextMenuProps((at) => {
      if (!bulk.selected) bulkStore?.toggle(todo.id);
      bulkStore?.openMenu?.(at);
    })
    : onMenu ? contextMenuProps((at) => onMenu(todo, at, open)) : undefined;
  const reorganizeRegistry = useContext(ReorganizeVisibilityContext);
  useLayoutEffect(() => {
    if (!onToggleReorganize || !reorganizeRegistry) return;
    return reorganizeRegistry.register(todo.id);
  }, [onToggleReorganize, reorganizeRegistry, todo.id]);

  if (slim) {
    const due = todoDueText(todo);
    const overdue = isOverdue(todo);
    const highPriority = todo.priority === "high" && !todo.done_at;
    const remind = Boolean(todo.remind_at && !todo.reminded_at && !todo.done_at);
    const childSummary = todo.child_summary && todo.child_summary.total > 0 ? todo.child_summary : undefined;
    const normalizedContextLabel = normalizeBadgeLabel(contextGroupLabel);
    const normalizedDirectionLabel = normalizeBadgeLabel(view.directionLabel);
    const normalizedProjectLabel = normalizeBadgeLabel(view.projectLabel);
    const showDirectionBadge =
      !hideDirectionBadge &&
      Boolean(normalizedDirectionLabel) &&
      normalizedDirectionLabel !== normalizedContextLabel;
    const showProjectBadge =
      !hideProjectBadge &&
      Boolean(normalizedProjectLabel) &&
      normalizedProjectLabel !== normalizedContextLabel &&
      !(showDirectionBadge && normalizedProjectLabel === normalizedDirectionLabel);
    const personalSlim = isPersonalSlimRow(todo, {
      hasGoalSummary: Boolean(goalSummary) || Boolean(childSummary) || Boolean(mergeTrainBadge),
      hasParentGoal: Boolean(parentGoalTitle),
      effectiveSection,
    });

    if (personalSlim) {
      return (
        <div
          data-todo={todo.id}
          data-todo-row-layout="personal-slim"
          onClick={onRowClick}
          onContextMenu={menu && ((e) => {
            if (!(e.target as HTMLElement).closest("a[href]")) menu.onContextMenu(e);
          })}
          onKeyDown={(e) => {
            menu?.onKeyDown(e);
          }}
          className={cx(
            "group/item relative flex cursor-pointer items-center gap-2 rounded-control px-2.5 py-2 transition-colors",
            highlighted ? "bg-accent-tint/70" : "hover:bg-hover",
          )}
          title={bulk?.error}
        >
          {onToggleReorganize && (
            <input
              type="checkbox"
              data-testid="todo-reorganize-checkbox"
              data-todo-id={todo.id}
              aria-label={t("todos.reorganize_select_item", { title: todo.title })}
              checked={Boolean(reorganizeSelected)}
              onClick={(e) => e.stopPropagation()}
              onKeyDown={(e) => e.stopPropagation()}
              onChange={() => onToggleReorganize(todo.id)}
              className="relative z-10 size-4 shrink-0 cursor-pointer accent-accent"
            />
          )}
          {bulk ? <BulkBox checked={bulk.selected} failed={Boolean(bulk.error)} /> : (
            <button
              type="button"
              aria-label={open ? completeLabel : t("todos.reopen_todo")}
              onClick={(e) => {
                e.stopPropagation();
                onToggleDone(todo, open);
              }}
              className={cx(
                "touch-hit relative z-10 flex size-4 shrink-0 items-center justify-center rounded-full border transition-colors",
                !open
                  ? "border-accent-ink bg-accent-ink text-surface"
                  : cx(overdue ? "border-red" : "border-line-strong", "text-transparent hover:border-accent-ink hover:text-accent-ink"),
              )}
            >
              <Icon name="check" size={10} stroke={2.6} />
            </button>
          )}
          {openButton}
          <span className="flex min-w-0 flex-1 items-center gap-1.5">
            <span
              title={todo.title}
              className={cx(
                "truncate text-meta font-medium text-ink",
                !open && "font-normal text-ink-3",
                strikesThrough(todo, open) && "line-through",
              )}
              data-testid="todo-title"
            >
              {todo.title}
            </span>
            {(showDirectionBadge || showProjectBadge) && (
              <span className="flex min-w-0 max-w-[42%] shrink-0 items-center gap-1 overflow-hidden">
                {showDirectionBadge && (
                  <span data-testid="todo-direction-tag" title={view.directionLabel} className="max-w-28 truncate rounded-chip bg-field px-1.5 py-0.5 text-submeta text-ink-2">
                    {view.directionLabel}
                  </span>
                )}
                {showProjectBadge && (
                  <span data-testid="todo-project-tag" title={view.projectLabel} className="max-w-24 truncate rounded-chip bg-field px-1.5 py-0.5 text-submeta text-ink-3">
                    {view.projectLabel}
                  </span>
                )}
              </span>
            )}
          </span>
          <span className="flex shrink-0 items-center gap-1.5 text-submeta text-ink-3 tabular-nums">
            {executionLabel}
            {highPriority && (
              <span
                data-testid="todo-priority-subtle"
                role="img"
                aria-label={t("todos.priority_high")}
                title={t("todos.priority_high")}
                className="inline-flex shrink-0 items-center text-ink-3"
              >
                <Icon name="flag" size={10} stroke={2} />
              </span>
            )}
            {due && (
              <span data-testid="todo-due-compact" className={cx("whitespace-nowrap", overdue && "text-red")}>
                {due}
              </span>
            )}
            {remind && todo.remind_at && (
              <span
                role="img"
                aria-label={t("todos.reminder_at", { when: formatDate(todo.remind_at, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }) })}
                className="inline-flex shrink-0"
              >
                <Icon name="bell" size={11} stroke={2} />
              </span>
            )}
            {effectiveSection === "just_done" && seenCanFile(todo) && !todo.view?.seen && onSeen && (
              <span className="relative z-10">
                <SeenButton onClick={() => onSeen(todo.id)} />
              </span>
            )}
            {onMenu && !bulk && (
              <button
                type="button"
                data-testid="todo-row-menu-btn"
                aria-label={t("todos.more_options")}
                aria-haspopup="menu"
                title={t("todos.more_options")}
                onClick={(e) => {
                  e.stopPropagation();
                  onMenu(todo, { anchor: e.currentTarget }, open);
                }}
                className="touch-hit relative z-10 flex h-6 w-0 max-w-0 shrink-0 pointer-events-none items-center justify-center rounded-chip text-ink-3 opacity-0 transition-all hover:bg-hover hover:text-ink focus-visible:w-6 focus-visible:max-w-6 focus-visible:pointer-events-auto focus-visible:opacity-100 focus-visible:outline-2 focus-visible:outline-accent group-hover/item:w-6 group-hover/item:max-w-6 group-hover/item:pointer-events-auto group-hover/item:opacity-100 group-focus-within/item:w-6 group-focus-within/item:max-w-6 group-focus-within/item:pointer-events-auto group-focus-within/item:opacity-100 [@media(hover:none)]:w-6 [@media(hover:none)]:max-w-6 [@media(hover:none)]:pointer-events-auto [@media(hover:none)]:opacity-100"
              >
                <Icon name="more" size={13} stroke={2} />
              </button>
            )}
          </span>
        </div>
      );
    }

    const pr = prLink(todo.pr_status?.url ?? todo.pr_url);
    const hasLine1PR = Boolean(!goalSummary && !childSummary && pr);
    const activeAsk = openAsk(todo);
    const repoCount = repoCountOf(todo);
    const showLine1Overdue = Boolean(due && overdue && open);
    const cue = slimSecondaryCue(todo, view, {
      effectiveSection,
      failedOpen,
      held,
      due,
      overdue,
      hideOverdueDue: showLine1Overdue,
      line1PrURL: hasLine1PR ? pr?.url : undefined,
      todosById,
      superseded: view.superseded,
      supersededById: view.supersededById,
      supersededByTitle: view.supersededByTitle,
    });
    const rowRepoGate = shouldShowRowRepoGate(todo.repo_gate, {
      effectiveSection,
      hasOpenAsk: Boolean(activeAsk),
      askOutcome: activeAsk?.outcome,
      done: Boolean(todo.done_at),
      hasLine1PR,
      hasActiveDeliveryPR: Boolean(pr || todo.repo_gate?.blocking_pr?.trim()),
      hasExecutionFailure: failedOpen,
      cueText: cue?.text,
    })
      ? todo.repo_gate
      : undefined;
    const rowRepoGateText = rowRepoGate ? formatRowRepoGate(rowRepoGate, { hasLine1PR }) : undefined;
    const rowRepoGateTitle = rowRepoGate ? formatRowRepoGateTitle(rowRepoGate) : undefined;
    const rowRepoGateToneClass: Record<RepoGateTone, string> = {
      green: "text-green font-medium",
      red: "text-red font-medium",
      orange: "text-orange font-medium",
      muted: "text-ink-3",
    };
    const showSeenAction = effectiveSection === "just_done" && seenCanFile(todo) && !todo.view?.seen && Boolean(onSeen);
    const showRestoreAction = section === "shelved" && todo.view?.section !== "someday" && Boolean(onRestore);
    const line2Budget = selectSlimLine2Badges(
      {
        goalBlocked: Boolean(goalSummary && goalSummary.blockedCount > 0),
        childNeedsYou: Boolean(!goalSummary && childSummary && childSummary.needs_you > 0),
        repoGate: Boolean(rowRepoGate && rowRepoGateText),
        mergeTrain: Boolean(mergeTrainBadge),
        parentGoal: Boolean(parentGoalTitle),
        childWorking: Boolean(childSummary && childSummary.working > 0),
        direction: showDirectionBadge,
        project: showProjectBadge,
        repoCount: Boolean(!rowRepoGate && repoCount > 0),
      },
      { hasCue: Boolean(cue), hasAction: showSeenAction || showRestoreAction },
    );
    const badgeMaxClass = cue ? "max-w-[42%]" : "max-w-[55%]";
    const renderLine2Badge = (kind: SlimLine2BadgeKind): ReactNode => {
      switch (kind) {
        case "parent_goal":
          return parentGoalTitle ? (
            <span key="parent_goal" data-testid="todo-parent-goal" className={cx("inline-flex min-w-0 shrink items-center gap-1 truncate", badgeMaxClass)}>
              <Icon name="layers" size={11} stroke={2} className="shrink-0" />
              <span className="truncate">{t("todos.goal_parent_hint", { title: parentGoalTitle })}</span>
            </span>
          ) : null;
        case "goal_blocked":
          return goalSummary && goalSummary.blockedCount > 0 ? (
            <span key="goal_blocked" data-testid="todo-goal-blocked" className={cx("shrink-0 truncate whitespace-nowrap font-medium text-status-needs-ink", badgeMaxClass)}>
              {t("todos.goal_blocked", { count: goalSummary.blockedCount })}
            </span>
          ) : null;
        case "child_needs_you":
          return !goalSummary && childSummary && childSummary.needs_you > 0 ? (
            <span key="child_needs_you" data-testid="todo-child-summary-needs-you" className={cx("shrink-0 truncate whitespace-nowrap font-medium text-status-needs-ink", badgeMaxClass)}>
              {t("todos.goal_blocked", { count: childSummary.needs_you })}
            </span>
          ) : null;
        case "child_working":
          return childSummary && childSummary.working > 0 ? (
            <span key="child_working" data-testid="todo-child-summary-working" className={cx("shrink-0 truncate whitespace-nowrap text-ink-2 tabular-nums", badgeMaxClass)}>
              {t("todos.child_summary_working", { count: childSummary.working })}
            </span>
          ) : null;
        case "mergetrain":
          return mergeTrainBadge ? (
            <span
              key="mergetrain"
              data-testid="todo-mergetrain-badge"
              data-mergetrain-state={mergeTrainBadge.state}
              data-mergetrain-position={mergeTrainBadge.position}
              title={mergeTrainBadge.repo_key}
              className={cx(
                "shrink-0 truncate rounded-chip px-1.5 text-submeta font-medium whitespace-nowrap tabular-nums",
                badgeMaxClass,
                mergeTrainBadge.state === "escalated"
                  ? "bg-field text-attention shadow-hairline"
                  : "bg-field text-ink-2",
              )}
            >
              {slimMergeTrainBadgeText(mergeTrainBadge)}
            </span>
          ) : null;
        case "direction":
          return showDirectionBadge && view.directionLabel ? (
            <span key="direction" data-testid="todo-direction-tag" className={cx("max-w-28 shrink-0 truncate text-ink-2", cue && "max-w-[42%]")}>
              {view.directionLabel}
            </span>
          ) : null;
        case "project":
          return showProjectBadge && view.projectLabel ? (
            <span key="project" data-testid="todo-project-tag" className={cx("max-w-24 shrink-0 truncate rounded-chip bg-field px-1.5 text-ink-3", cue && "max-w-[42%]")}>
              {view.projectLabel}
            </span>
          ) : null;
        case "repo_gate":
          return rowRepoGate && rowRepoGateText ? (
            <span
              key="repo_gate"
              data-testid="todo-row-repo-gate"
              data-gate-state={rowRepoGate.state}
              title={rowRepoGateTitle}
              className={cx("shrink-0 truncate whitespace-nowrap tabular-nums", cue ? "max-w-[42%]" : "max-w-44", rowRepoGateToneClass[repoGateTone(rowRepoGate.state)])}
            >
              {rowRepoGateText}
            </span>
          ) : null;
        case "repo_count":
          return repoCount > 0 ? (
            <span key="repo_count" data-testid="todo-repo-count" className="shrink-0 whitespace-nowrap tabular-nums">
              {t("todos.slim_repo_count", { count: repoCount })}
            </span>
          ) : null;
      }
    };
    const hasLine2 = Boolean(
      line2Budget.shown.length > 0 ||
      cue ||
      showSeenAction ||
      showRestoreAction,
    );

    return (
      <div
        data-todo={todo.id}
        data-todo-row-layout="task-slim"
        onClick={onRowClick}
        onContextMenu={menu && ((e) => {
          if (!(e.target as HTMLElement).closest("a[href]")) menu.onContextMenu(e);
        })}
        onKeyDown={(e) => {
          menu?.onKeyDown(e);
        }}
        className={cx(
          "group/item relative flex cursor-pointer gap-2 rounded-control px-2.5 py-2 transition-colors",
          highlighted ? "bg-accent-tint/70" : "hover:bg-hover",
        )}
        title={bulk?.error}
      >
        {onToggleReorganize && (
          <input
            type="checkbox"
            data-testid="todo-reorganize-checkbox"
            data-todo-id={todo.id}
            aria-label={t("todos.reorganize_select_item", { title: todo.title })}
            checked={Boolean(reorganizeSelected)}
            onClick={(e) => e.stopPropagation()}
            onKeyDown={(e) => e.stopPropagation()}
            onChange={() => onToggleReorganize(todo.id)}
            className="relative z-10 mt-0.5 size-4 shrink-0 cursor-pointer accent-accent"
          />
        )}
        {bulk ? <BulkBox checked={bulk.selected} failed={Boolean(bulk.error)} className="mt-0.5" /> : (
          <button
            type="button"
            aria-label={open ? completeLabel : t("todos.reopen_todo")}
            onClick={(e) => {
              e.stopPropagation();
              onToggleDone(todo, open);
            }}
            className={cx(
              "touch-hit relative z-10 mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full border transition-colors",
              !open
                ? "border-accent-ink bg-accent-ink text-surface"
                : cx(overdue ? "border-red" : "border-line-strong", "text-transparent hover:border-accent-ink hover:text-accent-ink"),
            )}
          >
            <Icon name="check" size={10} stroke={2.6} />
          </button>
        )}
        {openButton}

        <div className="min-w-0 flex-1">
          {/* Line 1: status dot + truncated title + compact right anchor */}
          <div className="flex min-w-0 items-center gap-1.5" data-testid="todo-slim-line1">
            {open && <StatusMark state={dotState} size="sm" label={!executionLabel} />}
            <span
              title={todo.title}
              className={cx(
                "min-w-0 flex-1 truncate text-meta font-semibold text-ink",
                !view.ultracode && !open && "font-normal text-ink-3",
                !view.ultracode && strikesThrough(todo, open) && "line-through",
              )}
              data-testid="todo-title"
            >
              {todo.title}
            </span>
            {view.ultracode && <UltraMark size={11} />}
            <span className="flex shrink-0 items-center gap-1.5 text-submeta text-ink-3 tabular-nums">
              {executionLabel}
              {highPriority && (
                <span
                  data-testid="todo-priority-subtle"
                  role="img"
                  aria-label={t("todos.priority_high")}
                  title={t("todos.priority_high")}
                  className="inline-flex shrink-0 items-center text-ink-3"
                >
                  <Icon name="flag" size={10} stroke={2} />
                </span>
              )}
              {showLine1Overdue && (
                <span data-testid="todo-due-compact" className="whitespace-nowrap font-medium text-red" title={t("todos.was_due", { when: due! })}>
                  {due}
                </span>
              )}
              {goalSummary ? (
                <button
                  type="button"
                  data-testid="todo-goal-toggle"
                  aria-expanded={goalSummary.expanded}
                  aria-label={t(goalSummary.expanded ? "todos.goal_collapse" : "todos.goal_expand", {
                    title: todo.title,
                    done: goalSummary.done,
                    total: goalSummary.total,
                  })}
                  onClick={(e) => {
                    e.stopPropagation();
                    goalSummary.onToggle();
                  }}
                  className="touch-hit relative z-10 inline-flex h-5 shrink-0 items-center gap-1 rounded-full bg-field px-1.5 text-submeta font-medium whitespace-nowrap text-ink-2 tabular-nums transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent"
                >
                  <Icon
                    name="chevron"
                    size={10}
                    stroke={2.4}
                    className="shrink-0 opacity-70 transition-transform"
                    style={{ transform: goalSummary.expanded ? "none" : "rotate(-90deg)" }}
                  />
                  <span data-testid="todo-goal-progress">{t("todos.goal_progress", { done: goalSummary.done, total: goalSummary.total })}</span>
                </button>
              ) : childSummary ? (
                <span
                  data-testid="todo-child-summary-badge"
                  className="inline-flex h-5 shrink-0 items-center rounded-full bg-field px-1.5 text-submeta font-medium whitespace-nowrap text-ink-2 tabular-nums"
                >
                  {t("todos.goal_progress", { done: childSummary.done, total: childSummary.total })}
                </span>
              ) : pr ? (
                <span data-testid="todo-slim-pr" className="whitespace-nowrap font-medium text-ink-2">
                  {pr.text}
                </span>
              ) : (
                <span className="whitespace-nowrap" data-testid="todo-age">
                  {view.age}
                </span>
              )}
              {onMenu && !bulk && (
                <button
                  type="button"
                  data-testid="todo-row-menu-btn"
                  aria-label={t("todos.more_options")}
                  aria-haspopup="menu"
                  title={t("todos.more_options")}
                  onClick={(e) => {
                    e.stopPropagation();
                    onMenu(todo, { anchor: e.currentTarget }, open);
                  }}
                  className="touch-hit relative z-10 flex h-6 w-0 max-w-0 shrink-0 pointer-events-none items-center justify-center rounded-chip text-ink-3 opacity-0 transition-all hover:bg-hover hover:text-ink focus-visible:w-6 focus-visible:max-w-6 focus-visible:pointer-events-auto focus-visible:opacity-100 focus-visible:outline-2 focus-visible:outline-accent group-hover/item:w-6 group-hover/item:max-w-6 group-hover/item:pointer-events-auto group-hover/item:opacity-100 group-focus-within/item:w-6 group-focus-within/item:max-w-6 group-focus-within/item:pointer-events-auto group-focus-within/item:opacity-100 [@media(hover:none)]:w-6 [@media(hover:none)]:max-w-6 [@media(hover:none)]:pointer-events-auto [@media(hover:none)]:opacity-100"
                >
                  <Icon name="more" size={13} stroke={2} />
                </button>
              )}
            </span>
          </div>

          {/* Line 2: budgeted metadata badges + guaranteed readable wait/decision cue (#17696) */}
          {hasLine2 && (
            <div
              className="mt-1 flex min-w-0 items-center gap-1.5 text-submeta text-ink-3"
              data-testid="todo-slim-line2"
              data-badge-count={line2Budget.shown.length}
              data-omitted-badges={line2Budget.omittedCount || undefined}
            >
              {line2Budget.shown.map(renderLine2Badge)}
              {cue && (
                <span
                  id={completionDescription}
                  data-testid={cue.testId}
                  data-ask={cue.askOutcome}
                  title={cue.text}
                  className={cx("min-w-0 flex-1 truncate", SLIM_CUE_TONE[cue.tone])}
                >
                  {cue.text}
                </span>
              )}
              {showSeenAction && onSeen && (
                <span className="relative z-10 ml-auto shrink-0">
                  <SeenButton onClick={() => onSeen(todo.id)} />
                </span>
              )}
              {showRestoreAction && onRestore && (
                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation();
                    onRestore(todo.id);
                  }}
                  className="touch-hit relative z-10 ml-auto shrink-0 whitespace-nowrap font-medium text-accent-ink hover:underline"
                >
                  {t("todos.restore")}
                </button>
              )}
            </div>
          )}
          {bulk?.error && <BulkError error={bulk.error} />}
        </div>
      </div>
    );
  }

  // The default row (D-5, as Apple's Reminders): line 1 its tick ring (red while it is overdue), its title and the flag of
  // high priority; line 2 only what is an exception (a state someone acts on, its due date, what its Agent asks or does),
  // so a to-do nobody has to act on and with no date is one line. What line 2 leaves out (Not started, its Agents, its
  // steps, who is responsible, not handed over yet) a screen reader still hears.
  const due = todoDueText(todo);
  const overdue = open && isOverdue(todo);
  const high = todo.priority === "high" && !todo.done_at;
  const remind = Boolean(todo.remind_at && !todo.reminded_at && !todo.done_at);
  const stateShown = open && !parkedRow && (look.tone !== "off" || (status === "not_started" && todo.view?.reason === "rest"));
  // bold where the row asks for the user: the sidebar's To-dos badge counts it, it needs them, its work is unread
  const emphasis = open && (Boolean(view.owner) || dotState === "needs_you" || dotState === "unread");
  const urgent = view.urgentLine && !parkedRow && todo.wait == null;
  const seenAction = effectiveSection === "just_done" && seenCanFile(todo) && !todo.view?.seen && Boolean(onSeen);
  const review = !todo.done_at && Boolean(reviewBadge(todo));
  const dueWords = due && t(overdue ? "todos.was_due" : "todos.due", { when: due });
  const statusLine = !parkedRow && (
    <span key="state" className={stateShown ? "shrink-0 whitespace-nowrap" : "sr-only"} data-testid="todo-status-line">
      <span className={cx("font-medium", TONE_CLASS[look.tone])} data-testid="todo-status">{steps?.label ?? view.supervisorLabel ?? look.label}</span>
      <span className="sr-only">
        {!todo.done_at && activeCount > 0 && <>·{t("todos.agent_count", { count: activeCount })}</>}
        {steps?.after && <>·<span data-testid="todo-steps">{steps.after}</span></>}
        {responsible && (
          <>
            ·
            <span data-testid="todo-responsible" data-kind={responsible.kind} title={t("todos.responsible_label", { name: responsible.name })}>
              {responsible.name}
            </span>
          </>
        )}
        {/* its steps were handed out: what is next once they are all closed, else nothing about handing it over */}
        {!todo.done_at && activeCount === 0 && (steps?.tail !== undefined ? (
          steps.tail && <span data-testid="todo-steps-next">· {steps.tail}</span>
        ) : !responsible && !hasRestStatus ? (
          <span>· {t("todos.not_handed")}</span>
        ) : null)}
      </span>
    </span>
  );
  const parts = [
    stateShown && statusLine,
    (due || remind) && (
      <span key="due" className="flex shrink-0 items-center gap-1">
        {due && (
          <span data-testid="todo-due" data-overdue={overdue || undefined} title={dueWords} className={cx("whitespace-nowrap tabular-nums", overdue && "text-red")}>
            <span aria-hidden>{due}</span>
            <span className="sr-only">{dueWords}</span>
          </span>
        )}
        {remind && todo.remind_at && (
          <span role="img" aria-label={t("todos.reminder_at", { when: formatDate(todo.remind_at, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }) })} className="inline-flex">
            <Icon name="bell" size={11} stroke={2} />
          </span>
        )}
      </span>
    ),
    urgent && (
      // what its Agent asks or does, else what it last reported; nobody on it (#3618) leads in the caution color
      <span key="urgent" className="min-w-0 truncate" data-testid="todo-urgent" data-orphaned={view.orphaned || undefined}>
        {view.urgentLead && <span className={cx("font-medium", view.orphaned ? "text-orange" : "text-ink-2")}>{view.urgentLead}</span>}
        {view.urgentText}
      </span>
    ),
  ].filter(Boolean);
  const supersededInfo = !failedOpen
    ? supersededSummary(todo, {
      superseded: view.superseded,
      target: view.supersededById || view.supersededByTitle
        ? { id: view.supersededById, title: view.supersededByTitle }
        : undefined,
      todosById,
    })
    : null;
  const line2 = parts.length > 0 || seenAction || review;

  return (
    <div
      data-todo={todo.id}
      onClick={onRowClick}
      // a right click on its PR link keeps the browser's menu (Copy link, open in a new tab)
      onContextMenu={menu && ((e) => {
        if (!(e.target as HTMLElement).closest("a[href]")) menu.onContextMenu(e);
      })}
      // Shift+F10 / ContextMenu key opens the row's menu
      onKeyDown={(e) => {
        menu?.onKeyDown(e);
      }}
      className={cx(
        "group/item relative flex cursor-pointer gap-2.5 rounded-control px-2.5 pt-1.5 transition-colors",
        highlighted ? "bg-accent/10" : "hover:bg-hover",
      )}
      title={bulk?.error}
    >
      {/* Batch reorganize selection checkbox under todos_v2 (#14758) */}
      {onToggleReorganize && (
        <input
          type="checkbox"
          data-testid="todo-reorganize-checkbox"
          data-todo-id={todo.id}
          aria-label={t("todos.reorganize_select_item", { title: todo.title })}
          checked={Boolean(reorganizeSelected)}
          onClick={(e) => e.stopPropagation()}
          onKeyDown={(e) => e.stopPropagation()}
          onChange={() => onToggleReorganize(todo.id)}
          className="relative z-10 mt-0.5 size-4 shrink-0 cursor-pointer accent-accent"
        />
      )}
      {/* Checkbox button: touch-hit makes the 16px circle a 44px target on touch, its own (no row underneath); its ring
          is red while the to-do is overdue */}
      {bulk ? <BulkBox checked={bulk.selected} failed={Boolean(bulk.error)} className="mt-0.5" /> : (
        <button
          type="button"
          aria-label={open ? completeLabel : t("todos.reopen_todo")}
          data-overdue={overdue || undefined}
          onClick={(e) => {
            e.stopPropagation();
            onToggleDone(todo, open);
          }}
          className={cx(
            "touch-hit relative z-10 mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full border transition-colors",
            !open
              ? "border-accent-ink bg-accent-ink text-surface"
              : cx(overdue ? "border-red" : "border-line-strong", "text-transparent hover:border-accent-ink hover:text-accent-ink"),
          )}
        >
          <Icon name="check" size={10} stroke={2.6} />
        </button>
      )}
      {openButton}

      {/* Body: a hairline under it, inset to the text, between this row and the next */}
      <div className={cx("min-w-0 flex-1 border-b pb-1.5", highlighted ? "border-transparent" : "border-line")}>
        <div className="flex min-w-0 items-center gap-1.5">
          <span
            title={todo.title}
            className={cx(
              "min-w-0 truncate text-meta",
              !view.ultracode && !open ? "text-ink-3" : "text-ink",
              emphasis ? "font-semibold" : "font-normal",
              !view.ultracode && strikesThrough(todo, open) && "line-through",
            )}
            data-testid="todo-title"
          >
            {todo.title}
          </span>
          {view.ultracode && <UltraMark size={11} />}
          {todo.kind === "concern" && <Tag><span data-testid="todo-concern">{t("todos.concern")}</span></Tag>}
          {view.projectLabel && <Tag><span data-testid="todo-project-tag">{view.projectLabel}</span></Tag>}
          {view.owner && <OwnerMark need={view.owner} />}
          {(thread || high) && (
            <span className="ml-auto flex shrink-0 items-center gap-1.5 text-ink-3">
              {thread && (
                <span data-testid="todo-thread-mark" role="img" aria-label={t("todos.thread_mark")} title={threadLine(thread)} className="inline-flex">
                  <Icon name="chat" size={12} stroke={2} />
                </span>
              )}
              {high && (
                <span data-testid="todo-priority-high" role="img" aria-label={t("todos.priority_high")} title={t("todos.priority_high")} className="inline-flex text-orange">
                  <Icon name="flag" size={12} stroke={2} />
                </span>
              )}
            </span>
          )}
        </div>

        {/* Line 2: only the exceptions, each once; a row with none keeps its words for a screen reader only */}
        <div className={line2 ? "mt-0.5 flex min-w-0 items-center gap-1.5 text-label text-ink-3" : "sr-only"} data-testid="todo-row-line2">
          {!stateShown && statusLine}
          {parts.flatMap((part, i) => (i === 0 ? [part] : [<span key={`dot${i}`} aria-hidden className="shrink-0">·</span>, part]))}
          {seenAction && onSeen ? (
            <span className="relative z-10 ml-auto flex shrink-0 items-center gap-1.5">
              {!todo.done_at && <ReviewBadge todo={todo} />}
              <SeenButton onClick={() => onSeen(todo.id)} />
            </span>
          ) : (
            !todo.done_at && <ReviewBadge todo={todo} className="ml-auto" />
          )}
        </div>

        {/* Why its last call failed while several were acted on at once */}
        {bulk?.error && <BulkError error={bulk.error} />}

        {/* Surfaced blocker parent goal context under todos_v2 (#14661) */}
        {parentGoalTitle && (
          <div className="mt-0.5 flex min-w-0 items-center gap-1 text-xs text-ink-3" data-testid="todo-parent-goal">
            <Icon name="layers" size={11} stroke={2} className="shrink-0" />
            <span className="truncate">{t("todos.goal_parent_hint", { title: parentGoalTitle })}</span>
          </div>
        )}

        {/* Parent goal progress & accessible inline fold toggle under todos_v2 (#14661) */}
        {goalSummary && (
          <div className="mt-1 flex flex-wrap items-center gap-1.5" data-testid="todo-goal-summary">
            <button
              type="button"
              data-testid="todo-goal-toggle"
              aria-expanded={goalSummary.expanded}
              aria-label={t(goalSummary.expanded ? "todos.goal_collapse" : "todos.goal_expand", {
                title: todo.title,
                done: goalSummary.done,
                total: goalSummary.total,
              })}
              onClick={(e) => {
                e.stopPropagation();
                goalSummary.onToggle();
              }}
              className="touch-hit relative z-10 inline-flex h-5 shrink-0 items-center gap-1 rounded-full bg-field px-2 text-xs font-medium whitespace-nowrap text-ink-2 tabular-nums transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent"
            >
              <Icon
                name="chevron"
                size={10}
                stroke={2.4}
                className="shrink-0 opacity-70 transition-transform"
                style={{ transform: goalSummary.expanded ? "none" : "rotate(-90deg)" }}
              />
              <span data-testid="todo-goal-progress">{t("todos.goal_progress", { done: goalSummary.done, total: goalSummary.total })}</span>
            </button>
            {goalSummary.blockedCount > 0 && (
              <span data-testid="todo-goal-blocked" className="inline-flex shrink-0">
                <Tag tone="attention">{t("todos.goal_blocked", { count: goalSummary.blockedCount })}</Tag>
              </span>
            )}
          </div>
        )}

        {/* What it waits on from the user, with the one tap that answers it (#2056) */}
        <div className="relative z-10">
          <TodoAskLine todo={todo} className="mt-1" />
        </div>

        {(todo.wait != null || parkedRow) && <div className="relative z-10 mt-1" data-testid={openPR ? "todo-pr-line" : undefined}><TaskWaitInfo todo={todo} merges={legacyMerges} /></div>}

        {/* Why its agent did not start, while it waits on the owner (DESIGN_SYSTEM 5.6: what failed, in red) */}
        {failedOpen && <div className="mt-0.5 truncate text-submeta text-red" data-testid="todo-start-failed">{t("todos.start_failed", { error: todo.start_error ?? "" })}</div>}

        {/* Calm notice when a failed start is covered by another active or finished to-do (#21809) */}
        {!failedOpen && supersededInfo && (
          <div className="mt-0.5 truncate text-submeta text-ink-3" data-testid="todo-superseded">{supersededInfo.text}</div>
        )}

        {/* Why it was cancelled, or why the legacy hub auto-closed it */}
        {isCancelled(todo) && cancellationReason(todo) && (
          <div className="mt-0.5 truncate text-xs text-ink-3" data-testid="todo-cancelled-reason">{cancellationReason(todo)}</div>
        )}
        {isAutoDone(todo) && todo.done_reason && (
          <div className="mt-0.5 truncate text-submeta text-ink-3">{todo.done_reason}</div>
        )}

        {/* Where its finished work is held short of live */}
        {held && (
          <div className="mt-0.5 truncate text-submeta text-ink-3">
            <span className="font-medium text-orange">{t(`todos.delivery_${held.state}`)}</span>
            {held.gate && <> · {t("todos.delivery_gate", { gate: held.gate })}</>}
            {held.unblock && ["user", "agent", "other", "supervisor"].includes(held.unblock) && <> · {t(`todos.unblock_${held.unblock}`)}</>}
          </div>
        )}

        {/* Shelved: one tap brings it back (#3156); nothing is deleted */}
        {section === "shelved" && todo.view?.section !== "someday" && onRestore && (
          <div className="relative z-10 mt-1.5" onClick={(e) => e.stopPropagation()}>
            <Button tone="secondary" icon="undo" onClick={() => onRestore(todo.id)} className="h-7 text-label whitespace-nowrap">
              {t("todos.restore")}
            </Button>
          </div>
        )}
      </div>
    </div>
  );
});

/** Got it on an ordinary, unsupervised Delivered · awaiting review row (#5707): files it under Done at once. A small
 * capsule at the end of the status line, under the time (#6578), so the row is as tall as any other: its 20 px hang
 * over the 18 px line (the negative margin keeps them out of the line's height), and `touch-hit` gives a finger 44 px.
 * Its press stays its own and never opens the row. Supervised work and unaccepted deliveries get no such receipt. */
function SeenButton({ onClick }: { onClick: () => void | Promise<void> }) {
  const [pending, setPending] = useState(false);
  return (
    <button
      type="button"
      data-testid="todo-seen"
      disabled={pending}
      aria-busy={pending}
      onClick={async (e) => {
        e.stopPropagation();
        setPending(true);
        try {
          await onClick();
        } finally {
          setPending(false);
        }
      }}
      className="touch-hit -my-1 inline-flex h-5 shrink-0 items-center gap-1 rounded-full bg-surface px-2 text-[11.5px] font-medium whitespace-nowrap text-ink-2 shadow-btn transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent"
    >
      <Icon name="check" size={11} stroke={2.2} />
      {t("todos.seen")}
    </button>
  );
}
