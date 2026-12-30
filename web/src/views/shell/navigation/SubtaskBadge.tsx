import { useId, useRef, useState, type FocusEvent as ReactFocusEvent, type PointerEvent as ReactPointerEvent, type ReactNode } from "react";
import type { ConversationSubtaskStatus } from "../../../lib/conversation-subtask-status";
import { Icon } from "../../../ui/icons";
import { lazyOverlay } from "../../LazyOverlay";
import { dismissRowHover } from "../../SidebarRowHover";
import { t } from "../../../i18n";
import { SubtaskRunMark } from "./SubtaskRunMark";
import type { SubtaskTooltipProps } from "./SubtaskTooltip";

const Tip = lazyOverlay<SubtaskTooltipProps>(() => import("./SubtaskTooltip").then((m) => m.default));

export type SubtaskBadgeKind = "running" | "deferred";

/** A sidebar subtask badge with a structured hover/focus preview. Desktop hover waits 250 ms; keyboard focus opens at
 *  once; Escape closes and keeps focus on the badge; a click or tap opens the full progress list through the row link
 *  that owns the badge. The preview is a lazy `role="tooltip"` portal referenced by the badge's `aria-describedby`,
 *  with display-only task rows and a focusable View all action. */
export function useSubtaskPreview({ kind, status, enabled }: {
  kind: SubtaskBadgeKind;
  status?: ConversationSubtaskStatus;
  enabled: boolean;
}): ReactNode {
  const tipId = useId();
  const anchor = useRef<HTMLSpanElement>(null);
  const tip = useRef<HTMLDivElement>(null);
  const timer = useRef<number>(undefined);
  const [open, setOpen] = useState(false);
  const stop = () => window.clearTimeout(timer.current);
  const hide = () => {
    stop();
    setOpen(false);
  };
  const scheduleClose = () => {
    stop();
    timer.current = window.setTimeout(() => setOpen(false), 150);
  };
  const running = kind === "running";
  const starting = status?.phase === "starting";
  const badge = running ? (starting ? "starting" : "running") : "deferred";
  const count = running ? (status?.activeCount ?? 0) : (status?.deferred ?? 0);
  const title = running
    ? t(starting ? "sidebar.subtask_starting_count" : "sidebar.subtask_running_count", { count })
    : `${t("assistant-tasks.tray_can_wait")} ${count}`;
  const onAnchorPointerEnter = (event: ReactPointerEvent<HTMLSpanElement>) => {
    if (event.pointerType === "touch") return;
    event.stopPropagation();
    dismissRowHover();
    stop();
    timer.current = window.setTimeout(() => setOpen(true), 250);
  };
  const onAnchorPointerLeave = (event: ReactPointerEvent<HTMLSpanElement>) => {
    if (event.pointerType !== "touch") scheduleClose();
  };
  const onAnchorFocus = () => {
    stop();
    setOpen(true);
  };
  const onAnchorBlur = (event: ReactFocusEvent<HTMLSpanElement>) => {
    const next = event.relatedTarget as Node | null;
    if (next && tip.current?.contains(next)) return;
    hide();
  };

  if (!enabled) return null;
  // role="group" names this in-row status badge without nesting an unregistered button control in the row link.
  return (
    <>
      <span
        ref={anchor}
        role="group"
        tabIndex={0}
        data-subtask-badge={badge}
        aria-label={title}
        aria-describedby={open ? tipId : undefined}
        className={`inline-flex h-5 shrink-0 items-center gap-1 whitespace-nowrap rounded-full bg-field px-1.5 text-submeta leading-none tabular-nums focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${kind === "running" ? "min-w-5 justify-center font-semibold text-ink-2" : "font-medium text-ink-3"}`}
        onPointerEnter={onAnchorPointerEnter}
        onPointerLeave={onAnchorPointerLeave}
        onFocus={onAnchorFocus}
        onBlur={onAnchorBlur}
      >
        {kind === "running" ? (
          <>
            <SubtaskRunMark starting={running && starting} />
            {count}
          </>
        ) : (
          <>
            <Icon name="clock" size={11} stroke={2} />
            {count}
          </>
        )}
      </span>
      {open && (
        <Tip
          kind={kind}
          badge={badge}
          status={status}
          tipId={tipId}
          tipRef={tip}
          anchorRef={anchor}
          onClose={hide}
          onStay={stop}
          onLeave={scheduleClose}
        />
      )}
    </>
  );
}
