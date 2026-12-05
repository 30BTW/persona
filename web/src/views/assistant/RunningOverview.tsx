import { useMemo, useState } from "react";
import { t } from "../../i18n";
import type { AssistantEntries, RunningTask } from "../../lib/assistant-entries";
import {
  buildRunningOverview,
  type OverviewGroup,
  type OverviewStep,
  type RunningTrayMode,
} from "../../lib/assistant-overview";
import { backgroundWorkLine, type BackgroundWork } from "../../lib/background-work";
import type { TaskPlan } from "../../lib/feed";
import { sessionTitle } from "../../lib/format";
import { openAgent, openTask } from "../../lib/handoff";
import { stateName } from "../../lib/state-labels";
import { SOURCE_INLINE, SOURCE_NARROW, taskSourceId } from "../../lib/task-source";
import type { Todo } from "../../lib/todos";
import type { PlanStep, Session } from "../../lib/types";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import { ProgressTaskRow, taskMeterLabel } from "./TaskRows";
import { TaskSourceLabel } from "./TaskSourceLabel";

/** Compact segmented control for switching the In progress tray between Overview and Details. */
export function RunningModeToggle({
  mode,
  onChange,
}: {
  mode: RunningTrayMode;
  onChange: (next: RunningTrayMode) => void;
}) {
  const options: { value: RunningTrayMode; label: string; hint: string }[] = [
    { value: "overview", label: t("assistant-tasks.tray_view_overview"), hint: t("assistant-tasks.tray_view_overview_hint") },
    { value: "details", label: t("assistant-tasks.tray_view_details"), hint: t("assistant-tasks.tray_view_details_hint") },
  ];
  return (
    <div
      role="radiogroup"
      aria-label={t("assistant-tasks.tray_view_mode")}
      data-running-view-toggle
      className="flex h-7 shrink-0 items-center rounded-control bg-field p-0.5 @max-sm/running-tray:mr-auto"
    >
      {options.map((opt) => (
        <button
          key={opt.value}
          type="button"
          role="radio"
          aria-checked={mode === opt.value}
          aria-description={opt.hint}
          title={opt.hint}
          data-running-view={opt.value}
          onClick={() => onChange(opt.value)}
          className={cx(
            "flex h-6 items-center justify-center whitespace-nowrap rounded-chip px-2 text-xs font-medium transition-[background-color,color,box-shadow] duration-150",
            mode === opt.value ? "bg-surface text-ink shadow-btn" : "text-ink-3 hover:text-ink",
          )}
        >
          {opt.label}
        </button>
      ))}
    </div>
  );
}

function StepRow({ step }: { step: OverviewStep }) {
  const done = step.state === "done";
  return (
    <div data-overview-step={step.todoId} data-overview-step-state={step.state} className="flex items-center gap-2 py-1.5 pl-6 pr-3">
      <span className="flex w-4 shrink-0 justify-center">
        {done ? (
          <Icon name="check" size={13} className="text-green" />
        ) : step.state === "working" ? (
          <StatusMark state="working" size="sm" />
        ) : (
          <StatusMark state="idle" size="sm" />
        )}
      </span>
      <button
        type="button"
        data-overview-step-task={step.todoId}
        aria-label={t("assistant-tasks.overview_open_task_label", { title: step.title })}
        onClick={() => openTask(step.todoId)}
        className="min-w-0 flex-1 text-left hover:underline"
      >
        <div className={cx("truncate text-xs font-medium", done ? "text-ink-2 line-through" : "text-ink")} title={step.title}>
          {step.title}
        </div>
        {step.statusText && (
          <div data-overview-step-status className="truncate text-submeta text-ink-2" title={step.statusText}>
            {step.statusText}
          </div>
        )}
      </button>
      {step.state === "queued" && (
        <span data-overview-step-queued className="shrink-0 rounded-full bg-field px-1.5 py-0.5 text-submeta font-medium text-ink-2">
          {stateName("queued")}
        </span>
      )}
      {step.agent && (
        <button
          type="button"
          data-overview-open-agent={`${step.agent.machineId}/${step.agent.sessionId}`}
          aria-label={t("assistant-tasks.overview_open_agent_label", { title: step.title })}
          onClick={() => openAgent(step.agent!.machineId, step.agent!.sessionId)}
          className="inline-flex shrink-0 items-center gap-1 rounded-chip bg-field px-2 py-1 text-submeta font-medium text-ink-2 hover:bg-hover hover:text-ink"
        >
          <Icon name="agent" size={12} />
          <span>{t("assistant-tasks.overview_open_agent")}</span>
        </button>
      )}
    </div>
  );
}

function planStepStatusLabel(status: PlanStep["status"]): string {
  switch (status) {
    case "done":
      return t("assistant-tasks.overview_plan_status_done");
    case "in_progress":
      return t("assistant-tasks.overview_plan_status_in_progress");
    case "pending":
      return t("assistant-tasks.overview_plan_status_pending");
    case "skipped":
      return t("assistant-tasks.overview_plan_status_skipped");
    case "failed":
      return t("assistant-tasks.overview_plan_status_failed");
  }
}

function PlanStepRow({ step, index }: { step: PlanStep; index: number }) {
  const statusLabel = planStepStatusLabel(step.status);
  return (
    <div
      data-overview-plan-step={index}
      data-overview-plan-step-status={step.status}
      className="flex items-center gap-2 py-1 pl-6 pr-3"
    >
      <span className="flex w-4 shrink-0 justify-center">
        {step.status === "done" ? (
          <Icon name="check" size={13} className="text-green" />
        ) : step.status === "in_progress" ? (
          <StatusMark state="working" size="sm" label={false} />
        ) : step.status === "failed" ? (
          <Icon name="alertCircle" size={13} className="text-red" />
        ) : step.status === "skipped" ? (
          <Icon name="minus" size={13} className="text-ink-3" />
        ) : (
          <StatusMark state="idle" size="sm" label={false} />
        )}
      </span>
      <span className="sr-only">{statusLabel}</span>
      <span
        className={cx(
          "min-w-0 flex-1 truncate text-xs",
          step.status === "done"
            ? "text-ink-2 line-through"
            : step.status === "in_progress"
              ? "font-medium text-ink"
              : step.status === "failed"
                ? "font-medium text-red"
                : step.status === "skipped"
                  ? "text-ink-3 line-through"
                  : "text-ink-2",
        )}
        title={step.text}
      >
        {step.text}
      </span>
      {(step.status === "skipped" || step.status === "failed") && (
        <span
          data-overview-plan-step-badge={step.status}
          className={cx(
            "shrink-0 rounded-full bg-field px-1.5 py-0.5 text-submeta font-medium",
            step.status === "failed" ? "text-red" : "text-ink-3",
          )}
        >
          {statusLabel}
        </span>
      )}
    </div>
  );
}

function OverviewGroupRow({
  group,
  conversation,
  todo,
  open,
  onToggle,
}: {
  group: OverviewGroup;
  conversation: string;
  /** The group's to-do, for where it came from (#18618). */
  todo?: Todo;
  open: boolean;
  onToggle: () => void;
}) {
  const sourceTodo = todo && taskSourceId(todo, conversation) ? todo : undefined;
  const progressLabel = group.progress
    ? taskMeterLabel(group.progress.source, group.progress.done, group.progress.total)
    : undefined;
  const groupState = group.externalWaiting ? "external" : group.queued ? "queued" : "active";
  const hasChildSteps = group.steps.length > 0;
  const hasPlanItems = !hasChildSteps && (group.planItems?.length ?? 0) > 0;
  const canExpand = hasChildSteps || hasPlanItems;

  const headerBody = (
    <>
      <span className="mt-1 flex w-4 shrink-0 justify-center">
        <StatusMark state={group.hasActiveAgent ? "working" : "idle"} size="sm" label={!group.hasActiveAgent && !group.queued} />
      </span>
      <div className="@container/task-row min-w-0 flex-1">
        <div className="flex min-w-0 items-center gap-2">
          {/* a row with a source keeps its label beside the title; the others are as they were */}
          <span className={cx("min-w-0 truncate text-sm font-semibold", !sourceTodo && "flex-1")} title={group.title}>
            {group.title}
          </span>
          {sourceTodo && <TaskSourceLabel todo={sourceTodo} conversation={conversation} className={SOURCE_INLINE} />}
          {(group.queued || group.hasActiveAgent) && (
            <span data-overview-queued-badge={group.queued || undefined} className="shrink-0 rounded-full bg-field px-1.5 py-0.5 text-submeta font-medium text-ink-2">
              {stateName(group.queued ? "queued" : "working")}
            </span>
          )}
          {progressLabel && (
            <span data-overview-progress-text className="ml-auto shrink-0 text-xs text-ink-2 tabular-nums">
              {progressLabel}
            </span>
          )}
        </div>
        {/* too narrow beside the title, the source leads the summary line (#18618) */}
        {sourceTodo && (
          <div className={cx("mt-0.5 flex min-w-0 items-start gap-1.5", !group.summary && "@min-[20rem]/task-row:hidden")}>
            <TaskSourceLabel todo={sourceTodo} conversation={conversation} className={SOURCE_NARROW} />
            {group.summary && (
              <p data-overview-group-summary className="min-w-0 flex-1 truncate text-xs text-ink-2" title={group.summary}>
                {group.summary}
              </p>
            )}
          </div>
        )}
        {!sourceTodo && group.summary && (
          <p data-overview-group-summary className="mt-0.5 truncate text-xs text-ink-2" title={group.summary}>
            {group.summary}
          </p>
        )}
        {group.progress && (
          <div className="mt-1.5 flex items-center gap-2">
            <div
              role="progressbar"
              aria-label={group.title}
              aria-valuemin={0}
              aria-valuemax={group.progress.total}
              aria-valuenow={group.progress.done}
              aria-valuetext={progressLabel}
              className="task-count-meter min-w-0 flex-1 overflow-hidden rounded-full bg-field"
            >
              <span
                className={cx("block h-full origin-left rounded-full", group.externalWaiting || group.queued ? "bg-ink-3" : "bg-accent")}
                style={{ width: `${Math.max(0, Math.min(100, group.progress.ratio * 100))}%` }}
              />
            </div>
          </div>
        )}
      </div>
    </>
  );

  return (
    <div data-overview-group={group.todoId} data-overview-group-state={groupState}>
      {canExpand ? (
        <button
          type="button"
          data-overview-group-toggle={group.todoId}
          aria-expanded={open}
          onClick={onToggle}
          className="flex w-full min-w-0 items-start gap-2.5 px-3 py-2.5 text-left hover:bg-hover"
        >
          {headerBody}
          <span className="mt-0.5 flex w-4 shrink-0 justify-center">
            <Icon name={open ? "chevron" : "chevronRight"} size={14} className="text-ink-3" />
          </span>
        </button>
      ) : (
        <div className="flex w-full min-w-0 items-start gap-2 pr-3 hover:bg-hover">
          <button
            type="button"
            data-overview-open-task={group.todoId}
            aria-label={t("assistant-tasks.overview_open_task_label", { title: group.title })}
            onClick={() => openTask(group.todoId)}
            className="flex min-w-0 flex-1 items-start gap-2.5 py-2.5 pl-3 text-left"
          >
            {headerBody}
          </button>
          {group.agent && (
            <button
              type="button"
              data-overview-open-agent={`${group.agent.machineId}/${group.agent.sessionId}`}
              aria-label={t("assistant-tasks.overview_open_agent_label", { title: group.title })}
              onClick={() => openAgent(group.agent!.machineId, group.agent!.sessionId)}
              className="mt-2 inline-flex shrink-0 items-center gap-1 rounded-chip bg-field px-2 py-1 text-submeta font-medium text-ink-2 hover:bg-hover hover:text-ink"
            >
              <Icon name="agent" size={12} />
              <span>{t("assistant-tasks.overview_open_agent")}</span>
            </button>
          )}
        </div>
      )}
      {canExpand && open && (
        <div
          data-overview-steps={group.todoId}
          data-overview-steps-source={hasChildSteps ? "children" : "plan"}
          className="border-t border-line/60 bg-field/30 pb-2 pt-1"
        >
          {hasChildSteps
            ? group.steps.map((step) => <StepRow key={step.todoId} step={step} />)
            : group.planItems!.map((step, index) => (
                <PlanStepRow key={`${index}:${step.text}`} step={step} index={index} />
              ))}
          <div className="flex flex-wrap items-center gap-2 pl-9 pr-3 pt-1.5">
            <button
              type="button"
              data-overview-open-task={group.todoId}
              onClick={() => openTask(group.todoId)}
              className="inline-flex items-center gap-1 rounded-chip bg-surface px-2 py-1 text-xs font-medium text-ink-2 shadow-btn hover:text-ink"
            >
              <span>{t("assistant-tasks.open_task")}</span>
              <Icon name="chevronRight" size={12} />
            </button>
            {group.agent && (
              <button
                type="button"
                data-overview-open-agent={`${group.agent.machineId}/${group.agent.sessionId}`}
                aria-label={t("assistant-tasks.overview_open_agent_label", { title: group.title })}
                onClick={() => openAgent(group.agent!.machineId, group.agent!.sessionId)}
                className="inline-flex items-center gap-1 rounded-chip bg-surface px-2 py-1 text-xs font-medium text-ink-2 shadow-btn hover:text-ink"
              >
                <Icon name="agent" size={12} />
                <span>{t("assistant-tasks.overview_open_agent")}</span>
              </button>
            )}
          </div>
        </div>
      )}
    </div>
  );
}

function StandaloneAgentRow({ session, activity }: { session: Session; activity?: BackgroundWork }) {
  const title = sessionTitle(session);
  const line = backgroundWorkLine(activity) ?? session.activity?.trim();
  return (
    <button
      type="button"
      data-overview-standalone-agent={`${session.machine_id}/${session.session_id}`}
      onClick={() => openAgent(session.machine_id, session.session_id)}
      className="flex w-full min-w-0 items-center gap-3 px-3 py-2 text-left hover:bg-hover"
    >
      <span className="flex w-4 shrink-0 justify-center">
        <StatusMark state="working" size="sm" />
      </span>
      <div className="min-w-0 flex-1">
        <span className="block truncate text-sm font-semibold" title={title}>
          {title}
        </span>
        {line && <p className="truncate text-xs text-ink-2" title={line}>{line}</p>}
      </div>
      <span className="max-w-[40%] shrink-0 truncate text-right text-xs text-ink-2">{stateName("working")}</span>
      <span className="flex w-4 shrink-0 justify-center">
        <Icon name="chevronRight" className="text-ink-3" />
      </span>
    </button>
  );
}

export function RunningNotStartedSection({ items, conversation }: { items: readonly RunningTask[]; conversation: string }) {
  const [open, setOpen] = useState(false);
  if (!items.length) return null;
  return (
    <div data-running-not-started className="divide-y divide-line">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen((value) => !value)}
        className="flex w-full items-center gap-2 px-3 py-2 text-left text-xs text-ink-2 hover:bg-hover"
      >
        <Icon name={open ? "chevron" : "chevronRight"} size={12} className="shrink-0" />
        <span>{t("assistant-tasks.tray_not_started", { count: items.length })}</span>
      </button>
      {open && items.map((item) => (
        <ProgressTaskRow key={item.key} card={item.card} conversation={conversation} countsOpen={item.countsOpen} />
      ))}
    </div>
  );
}

export function RunningOverviewList({
  entries,
  todos,
  sessions,
  plans,
  conversation,
  showShelved,
  toggleShelved,
}: {
  entries: AssistantEntries;
  todos: readonly Todo[];
  sessions: readonly Session[];
  plans?: Record<string, TaskPlan>;
  conversation: string;
  showShelved: boolean;
  toggleShelved: () => void;
}) {
  const overview = useMemo(
    () => buildRunningOverview({ running: entries.running, shelved: entries.shelved, todos, sessions, plans }),
    [entries.running, entries.shelved, todos, sessions, plans],
  );
  const todoById = useMemo(() => new Map(todos.map((todo) => [todo.id, todo])), [todos]);
  const [expandedGroups, setExpandedGroups] = useState<ReadonlySet<string>>(() => new Set());
  const [showExternal, setShowExternal] = useState(false);

  const toggleGroup = (key: string) =>
    setExpandedGroups((prev) => {
      const next = new Set(prev);
      if (!next.delete(key)) next.add(key);
      return next;
    });

  const activeCount = overview.active.length;
  const queuedCount = overview.queued.length;
  const externalCount = overview.external.length;
  const standaloneCount = overview.standaloneAgents.length;
  const hasAny = activeCount > 0 || queuedCount > 0 || externalCount > 0 || standaloneCount > 0;

  let summaryText: string | undefined;
  if (queuedCount === 0 && activeCount > 0 && externalCount > 0) {
    summaryText = t("assistant-tasks.overview_summary_both", { active: activeCount, external: externalCount });
  } else {
    const parts: string[] = [];
    if (activeCount > 0) parts.push(t("assistant-tasks.overview_summary_active", { count: activeCount }));
    if (queuedCount > 0) parts.push(t("assistant-tasks.overview_summary_queued", { count: queuedCount }));
    if (externalCount > 0) parts.push(t("assistant-tasks.overview_summary_external", { count: externalCount }));
    if (parts.length > 0) summaryText = parts.join(" · ");
  }

  return (
    <div data-running-overview className="divide-y divide-line">
      {summaryText && (
        <div data-overview-summary className="bg-field/40 px-3 py-1.5 text-xs font-medium text-ink-2">
          {summaryText}
        </div>
      )}
      {overview.active.length > 0 && (
        <div data-overview-active className="divide-y divide-line">
          {overview.active.map((group) => (
            <OverviewGroupRow
              key={group.key}
              group={group}
              conversation={conversation}
              todo={todoById.get(group.todoId)}
              open={expandedGroups.has(group.key)}
              onToggle={() => toggleGroup(group.key)}
            />
          ))}
        </div>
      )}
      {overview.standaloneAgents.length > 0 && (
        <div data-overview-standalone-agents className="divide-y divide-line">
          <div className="px-3 py-1.5 text-submeta font-medium text-ink-3">
            {t("assistant-tasks.overview_standalone_agents")}
          </div>
          {overview.standaloneAgents.map((item) => (
            <StandaloneAgentRow key={item.key} session={item.session} activity={item.activity} />
          ))}
        </div>
      )}
      {overview.queued.length > 0 && (
        <div data-overview-queued className="divide-y divide-line">
          <div data-overview-queued-header className="px-3 py-1.5 text-submeta font-medium text-ink-3">
            {t("assistant-tasks.overview_queued_group", { count: overview.queued.length })}
          </div>
          {overview.queued.map((group) => (
            <OverviewGroupRow
              key={group.key}
              group={group}
              conversation={conversation}
              todo={todoById.get(group.todoId)}
              open={expandedGroups.has(group.key)}
              onToggle={() => toggleGroup(group.key)}
            />
          ))}
        </div>
      )}
      {!hasAny && <p className="px-3 py-3 text-sm text-ink-2">{t("assistant-tasks.tray_empty_progress")}</p>}
      {overview.external.length > 0 && (
        <div>
          <button
            type="button"
            data-overview-external-toggle
            aria-expanded={showExternal}
            onClick={() => setShowExternal((v) => !v)}
            className="flex w-full items-center gap-2 px-3 py-2 text-left text-xs text-ink-2 hover:bg-hover"
          >
            <Icon name={showExternal ? "chevron" : "chevronRight"} size={12} className="shrink-0" />
            <span className="whitespace-nowrap">
              {t("assistant-tasks.overview_external_group", { count: overview.external.length })}
            </span>
          </button>
          {showExternal && (
            <div data-overview-external className="divide-y divide-line border-t border-line">
              {overview.external.map((group) => (
                <OverviewGroupRow
                  key={group.key}
                  group={group}
                  conversation={conversation}
                  todo={todoById.get(group.todoId)}
                  open={expandedGroups.has(group.key)}
                  onToggle={() => toggleGroup(group.key)}
                />
              ))}
            </div>
          )}
        </div>
      )}
      {entries.shelved.length > 0 && (
        <button
          type="button"
          data-progress-shelved
          aria-expanded={showShelved}
          onClick={toggleShelved}
          title={t("assistant-tasks.tray_shelved_hint")}
          className="flex w-full items-center gap-2 px-3 py-2 text-left text-xs text-ink-2 hover:bg-hover"
        >
          <Icon name={showShelved ? "chevron" : "chevronRight"} size={12} className="shrink-0" />
          <span className="whitespace-nowrap">{t("assistant-tasks.tray_shelved", { count: entries.shelved.length })}</span>
        </button>
      )}
      {showShelved &&
        entries.shelved.map(
          (item) =>
            item.kind === "task" && (
              <ProgressTaskRow
                key={item.key}
                card={item.card}
                conversation={conversation}
                activity={item.activity}
                countsOpen={item.countsOpen}
              />
            ),
        )}
      <RunningNotStartedSection items={overview.notStarted} conversation={conversation} />
    </div>
  );
}
