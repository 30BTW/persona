import { useEffect, useLayoutEffect, type FocusEvent as ReactFocusEvent, type PointerEvent as ReactPointerEvent, type RefObject } from "react";
import { createPortal } from "react-dom";
import { t } from "../../../i18n";
import type { ConversationSubtaskStatus } from "../../../lib/conversation-subtask-status";
import { Icon } from "../../../ui/icons";
import { SubtaskRunMark } from "./SubtaskRunMark";

const TIP_MAX_ROWS = 6;
const TIP_GAP = 8;

export type SubtaskTooltipProps = {
  kind: "running" | "deferred";
  badge: "starting" | "running" | "deferred";
  status?: ConversationSubtaskStatus;
  tipId: string;
  tipRef: RefObject<HTMLDivElement | null>;
  anchorRef: RefObject<HTMLSpanElement | null>;
  onClose: () => void;
  onStay: () => void;
  onLeave: () => void;
};

/** The lazy structured preview for a sidebar subtask badge. The first screen only draws the badge; this chunk and its
 *  tooltip-only copy load on the first hover or focus. */
export default function SubtaskTooltip({ kind, badge, status, tipId, tipRef, anchorRef, onClose, onStay, onLeave }: SubtaskTooltipProps) {
  useLayoutEffect(() => {
    const a = anchorRef.current;
    const card = tipRef.current;
    if (!a || !card) return;
    const rect = a.getBoundingClientRect();
    const screenW = document.documentElement.clientWidth || window.innerWidth;
    const screenH = document.documentElement.clientHeight || window.innerHeight;
    const width = card.offsetWidth;
    const height = card.offsetHeight;
    const left = Math.max(TIP_GAP, Math.min(rect.left, screenW - width - TIP_GAP));
    const top = rect.bottom + TIP_GAP + height <= screenH - TIP_GAP
      ? rect.bottom + TIP_GAP
      : Math.max(TIP_GAP, rect.top - height - TIP_GAP);
    card.style.left = `${left}px`;
    card.style.top = `${top}px`;
  });

  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.defaultPrevented) return;
      if (event.target === anchorRef.current) {
        if (event.key === "Tab" && !event.shiftKey) {
          const first = tipRef.current?.querySelector<HTMLElement>("[data-tooltip-action]");
          if (first) {
            event.preventDefault();
            first.focus({ preventScroll: true });
          }
          return;
        }
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault();
          event.stopPropagation();
          onClose();
          anchorRef.current?.click();
          return;
        }
      }
      if (event.key !== "Escape") return;
      event.preventDefault();
      event.stopPropagation();
      onClose();
      if (tipRef.current?.contains(document.activeElement)) anchorRef.current?.focus({ preventScroll: true });
    };
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) return;
      if (anchorRef.current?.contains(target) || tipRef.current?.contains(target)) return;
      onClose();
    };
    window.addEventListener("keydown", onKey, true);
    window.addEventListener("pointerdown", onPointerDown, true);
    window.addEventListener("scroll", onClose, true);
    window.addEventListener("resize", onClose);
    return () => {
      window.removeEventListener("keydown", onKey, true);
      window.removeEventListener("pointerdown", onPointerDown, true);
      window.removeEventListener("scroll", onClose, true);
      window.removeEventListener("resize", onClose);
    };
  }, [anchorRef, tipRef, onClose]);

  const total = kind === "running" ? (status?.activeCount ?? 0) : (status?.deferred ?? 0);
  const summary = kind === "running" && status
    ? [
      status.starting > 0 ? `${t("sidebar.subtask_starting")} ${status.starting}` : "",
      status.running > 0 ? `${t("sidebar.subtask_tip_running")} ${status.running}` : "",
    ].filter(Boolean).join(" · ")
    : "";
  const runningRows = kind === "running" && status
    ? status.items
      .filter((item) => item.phase === "running" || item.phase === "starting")
      .sort((a, b) => (a.phase === b.phase ? a.key.localeCompare(b.key) : a.phase === "starting" ? -1 : 1))
      .slice(0, TIP_MAX_ROWS)
    : [];
  const deferredRows = kind === "deferred" && status ? status.deferredItems.slice(0, TIP_MAX_ROWS) : [];
  const headerTitle = kind === "running" ? t("sidebar.subtask_tip_running_title") : t("sidebar.subtask_tip_deferred_title");
  const hint = kind === "running" ? t("sidebar.subtask_tip_hint_running") : t("sidebar.subtask_tip_hint_deferred");
  const starting = kind === "running" && (badge === "starting" || status?.phase === "starting");
  const onTipBlur = (event: ReactFocusEvent<HTMLDivElement>) => {
    const next = event.relatedTarget as Node | null;
    if (next && (tipRef.current?.contains(next) || anchorRef.current?.contains(next))) return;
    onClose();
  };
  const onTipPointerLeave = (event: ReactPointerEvent<HTMLDivElement>) => {
    if (event.pointerType !== "touch") onLeave();
  };

  return createPortal(
    <div
      ref={tipRef}
      id={tipId}
      role="tooltip"
      data-subtask-tooltip={kind}
      onPointerEnter={onStay}
      onPointerLeave={onTipPointerLeave}
      onBlur={onTipBlur}
      className="fixed z-50 w-80 max-w-[calc(100vw-1.5rem)] rounded-card border border-tooltip-border bg-tooltip-bg p-3 text-tooltip-fg shadow-overlay"
    >
      <div className="flex items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-1.5">
          {kind === "running"
            ? <SubtaskRunMark starting={starting} tone="tooltip" />
            : <Icon name="clock" size={12} className="shrink-0 text-tooltip-muted" />}
          <span className="truncate text-sm font-semibold">{headerTitle}</span>
          <span className="shrink-0 rounded-full border border-tooltip-border px-1.5 text-submeta text-tooltip-muted tabular-nums">{t("sidebar.subtask_tip_total", { count: total })}</span>
        </div>
        {summary && <span className="shrink-0 text-submeta text-tooltip-muted tabular-nums">{summary}</span>}
      </div>
      {kind === "deferred" && <p className="mt-1 text-label leading-snug text-tooltip-muted">{t("sidebar.subtask_tip_deferred_note")}</p>}
      <ul className="mt-2 flex flex-col gap-0.5">
        {runningRows.map((item) => (
          <li
            key={item.key}
            data-tooltip-row=""
            className="flex min-w-0 items-center gap-2 px-1.5 py-1 text-meta"
          >
            <SubtaskRunMark starting={item.phase === "starting"} tone="tooltip" />
            <span className="min-w-0 flex-1 truncate">{item.title || t("lib-format.untitled_session")}</span>
            <span className="shrink-0 text-submeta text-tooltip-muted tabular-nums">{t(item.phase === "starting" ? "sidebar.subtask_starting" : "sidebar.subtask_tip_running")}</span>
          </li>
        ))}
        {deferredRows.map((item) => (
          <li
            key={item.key}
            data-tooltip-row=""
            className="flex min-w-0 items-center gap-2 px-1.5 py-1 text-meta"
          >
            <Icon name="clock" size={11} className="shrink-0 text-tooltip-muted" />
            <span className="min-w-0 flex-1 truncate">{item.title || t("lib-format.untitled_session")}</span>
          </li>
        ))}
      </ul>
      <div className="mt-2 flex items-center justify-between gap-2 border-t border-tooltip-border pt-2 text-label text-tooltip-muted">
        <span className="min-w-0 truncate">{hint}</span>
        <span
          tabIndex={0}
          data-tooltip-action=""
          onPointerDown={(event) => {
            event.preventDefault();
            event.stopPropagation();
            onClose();
            anchorRef.current?.click();
          }}
          onKeyDown={(event) => {
            if (event.key !== "Enter" && event.key !== " ") return;
            event.preventDefault();
            event.stopPropagation();
            onClose();
            anchorRef.current?.click();
          }}
          className="inline-flex shrink-0 cursor-pointer items-center gap-0.5 font-medium text-tooltip-fg hover:underline focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
        >
          {t("sidebar.subtask_tip_view_all")}
          <Icon name="chevronRight" size={11} stroke={2} />
        </span>
      </div>
    </div>,
    document.body,
  );
}
