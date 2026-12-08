import { memo, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import type { DispatchedTaskBucket, DispatchedTaskItem, DispatchedTasksModel } from "../../lib/agent-task-view";
import { href, navigate, type Route } from "../../lib/router";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import { GROUP_FILL } from "../SidebarParts";

interface DispatchedTasksPanelProps {
  model: DispatchedTasksModel;
  activeKey: string;
  activePopoverKey?: string;
  onOpenTask?: (item: DispatchedTaskItem, anchor: HTMLElement) => void;
  onNavigate?: () => void;
  trailing?: ReactNode;
}

const DONE_VISIBLE_CAP = 20;

export const DispatchedTasksPanel = memo(function DispatchedTasksPanel({
  model,
  activeKey,
  activePopoverKey,
  onOpenTask,
  onNavigate,
  trailing,
}: DispatchedTasksPanelProps) {
  const [bucket, setBucket] = useState<DispatchedTaskBucket>("active");
  const tabs: { key: DispatchedTaskBucket; label: string; count: number }[] = [
    { key: "active", label: t("sidebar.task_tab_active"), count: model.active.length },
    { key: "queued", label: t("sidebar.task_tab_queued"), count: model.queued.length },
    { key: "done", label: t("sidebar.task_tab_done"), count: model.done.length },
  ];

  const list = bucket === "active" ? model.active : bucket === "queued" ? model.queued : model.done;
  const shown = bucket === "done" ? list.slice(0, DONE_VISIBLE_CAP) : list;

  return (
    <div data-dispatched-panel className="mt-1.5 flex flex-col gap-1.5">
      <div className="flex items-center gap-1 border-b border-line/70 px-1">
        <div role="tablist" data-task-status-tabs className="flex min-w-0 flex-1 items-center gap-3">
          {tabs.map((tab) => {
            const selected = bucket === tab.key;
            return (
              <button
                key={tab.key}
                type="button"
                role="tab"
                aria-selected={selected}
                data-task-status-tab={tab.key}
                onClick={() => setBucket(tab.key)}
                className={cx(
                  "relative -mb-px flex h-7 shrink-0 items-center gap-1 border-b-2 px-0.5 text-[12px] transition-colors",
                  selected ? "border-ink font-medium text-ink" : "border-transparent text-ink-3 hover:text-ink-2",
                )}
              >
                {tab.key === "active" && (
                  <StatusMark state={model.active.some((i) => i.needs > 0) ? "needs_you" : "working"} size="sm" />
                )}
                <span className="truncate">{tab.label}</span>
                {tab.count > 0 && (
                  <span className={cx("shrink-0 text-[11px] tabular-nums", selected ? "text-ink-2" : "text-ink-3/80")}>
                    {tab.count}
                  </span>
                )}
              </button>
            );
          })}
        </div>
        {trailing}
      </div>

      {shown.length > 0 ? (
        <div className={GROUP_FILL}>
          {shown.map((item) => {
            const label = item.isFallback ? t("sidebar.other_dispatched") : item.title;
            const todoActive = Boolean(item.todo && activeKey === `todo:${item.todo.id}`);
            const popoverOpen = activePopoverKey === item.key;
            const to: Route = item.todo
              ? { name: "todos", id: item.todo.id, ...(item.todo.manager ? { manager: item.todo.manager } : {}) }
              : { name: "session", mid: item.sessions[0]!.machine_id, sid: item.sessions[0]!.session_id };
            const hasPopover = Boolean(onOpenTask && (item.total > 0 || item.todo));
            return (
              <a
                key={item.key}
                data-task-row={item.key}
                href={href(to)}
                aria-current={todoActive ? "page" : undefined}
                aria-haspopup={hasPopover ? "dialog" : undefined}
                aria-expanded={hasPopover ? popoverOpen : undefined}
                onClick={(e) => {
                  if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
                  e.preventDefault();
                  const anchor = e.currentTarget;
                  navigate(to);
                  if (onOpenTask && (item.total > 0 || item.todo)) {
                    onOpenTask(item, anchor);
                  } else {
                    onNavigate?.();
                  }
                }}
                className={cx(
                  "sidebar-row relative z-10 flex w-full items-center gap-2 rounded-[7px] px-2 text-meta transition-colors hover:bg-hover [@media(pointer:coarse)]:min-h-11",
                  (todoActive || popoverOpen) && "bg-hover-2 font-medium text-ink",
                )}
              >
                <span className="flex size-3.5 shrink-0 items-center justify-center">
                  {item.needs > 0 ? (
                    <StatusMark state="needs_you" size="sm" />
                  ) : item.working > 0 ? (
                    <StatusMark state="working" size="sm" />
                  ) : item.bucket === "done" ? (
                    <Icon name="check" size={12} stroke={2.2} className="text-ink-3" />
                  ) : (
                    <StatusMark state="idle" size="sm" />
                  )}
                </span>
                <span className="min-w-0 flex-1 truncate text-ink" title={label}>{label}</span>
                {item.needs > 0 ? (
                  <span className="shrink-0 whitespace-nowrap text-[11px] font-medium text-attention tabular-nums">
                    {t("sidebar.derived_needs", { count: item.needs })}
                  </span>
                ) : item.working > 0 ? (
                  <span className="shrink-0 whitespace-nowrap text-[11px] text-orange tabular-nums">
                    {item.working}/{item.total}
                  </span>
                ) : item.total > 0 ? (
                  <span className="shrink-0 whitespace-nowrap text-[11px] text-ink-3 tabular-nums">{item.total}</span>
                ) : null}
                {hasPopover && <Icon name="chevronRight" size={11} stroke={2} className="shrink-0 text-ink-3/70" />}
              </a>
            );
          })}
        </div>
      ) : bucket === "active" && (model.queued.length > 0 || model.done.length > 0) ? (
        <div className="flex items-center justify-center gap-2 px-2 py-3 text-[12px] text-ink-3">
          <span>{t("sidebar.no_match")}</span>
          <button
            type="button"
            onClick={() => setBucket(model.done.length > 0 ? "done" : "queued")}
            className="touch-hit rounded-control px-1.5 py-0.5 text-[12px] font-medium text-accent-ink hover:bg-hover"
          >
            {model.done.length > 0 ? t("sidebar.task_tab_done") : t("sidebar.task_tab_queued")}
          </button>
        </div>
      ) : (
        <p className="px-2 py-3 text-center text-[12px] text-ink-3">{t("sidebar.no_match")}</p>
      )}

      {bucket === "done" && list.length > shown.length && (
        <a
          href={href({ name: "todos" })}
          onClick={(e) => {
            if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
            e.preventDefault();
            navigate({ name: "todos" });
            onNavigate?.();
          }}
          className="flex h-7 items-center gap-1.5 rounded-[7px] px-2 text-[12px] text-ink-3 hover:bg-hover hover:text-ink-2"
        >
          <span className="min-w-0 flex-1 truncate">{t("sidebar.view_all_todos")}</span>
          <Icon name="chevronRight" size={11} stroke={2} />
        </a>
      )}
    </div>
  );
});
