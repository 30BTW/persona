// The on-demand overlays for NavHistoryArrows: the history dropdown menu (right-click, long press, or context key)
// and the destination tooltip (hover or focus). Neither is drawn on initial paint, so both stay off the first screen
// (and off the idle tier), prefetched after the first render via views/after-paint.tsx.
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../i18n";
import type { NavEntry } from "../lib/nav-stack";
import { currentPlatform, type NavHistoryDirection } from "../lib/shortcuts";
import { cx } from "../ui/atoms";
import { Icon } from "../ui/icons";

/** Only the lazy destination tooltip needs the history chord's visual spelling. */
export function navHistoryShortcutHint(dir: NavHistoryDirection, platform = currentPlatform()): string {
  return platform === "mac" ? (dir === "back" ? "⌘[" : "⌘]") : (dir === "back" ? "Alt+←" : "Alt+→");
}

export interface NavHistoryMenuProps {
  anchor: { x: number; y: number };
  entries: readonly NavEntry[];
  current: number;
  triggerRef: React.RefObject<HTMLElement | null>;
  onRestore: (idx: number) => void;
  onClose: (refocus?: boolean) => void;
}

export interface NavHistoryTooltipProps {
  id: string;
  kind: "back" | "forward";
  left: number;
  top: number;
  enabled: boolean;
  target: NavEntry | null;
}

const titleOf = (entry: NavEntry | null) => (entry ? entry.title || entry.path : "");

export function NavHistoryTooltip({ id, kind, left, top, enabled, target }: NavHistoryTooltipProps) {
  if (typeof document === "undefined") return null;
  const text = kind === "back"
    ? (enabled && target
      ? `${t("sidebar.nav_history_hint_back_to", { title: titleOf(target) })} (${navHistoryShortcutHint("back")})`
      : t("sidebar.nav_history_hint_back_unavailable"))
    : (enabled && target
      ? `${t("sidebar.nav_history_hint_forward_to", { title: titleOf(target) })} (${navHistoryShortcutHint("forward")})`
      : t("sidebar.nav_history_hint_forward_unavailable"));
  return createPortal(
    <div
      id={id}
      role="tooltip"
      data-nav-history-tooltip
      className="pointer-events-none fixed z-50 max-w-72 rounded-control bg-tooltip-bg px-2 py-1 text-meta text-tooltip-fg shadow-overlay"
      style={{ left, top }}
    >
      {text}
    </div>,
    document.body,
  );
}

/** Clamps and renders the history dropdown popover, delegating row selection to the atomic `onRestore` verb. */
export function NavHistoryPopover({ anchor, entries, current, triggerRef, onRestore, onClose }: NavHistoryMenuProps) {
  const [place, setPlace] = useState<{ left: number; top: number } | null>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const closeRef = useRef(onClose);
  closeRef.current = onClose;

  // Keep the menu inside the viewport once its size is known.
  useLayoutEffect(() => {
    const el = menuRef.current;
    const width = el?.offsetWidth || 240;
    const height = el?.offsetHeight || 320;
    const margin = 8;
    const vw = typeof window !== "undefined" && window.innerWidth ? window.innerWidth : 1024;
    const vh = typeof window !== "undefined" && window.innerHeight ? window.innerHeight : 768;
    const left = Math.min(Math.max(margin, anchor.x), Math.max(margin, vw - width - margin));
    const top = Math.min(Math.max(margin, anchor.y), Math.max(margin, vh - height - margin));
    setPlace({ left, top });
  }, [anchor, entries.length]);

  useEffect(() => {
    const el = menuRef.current;
    const active = el?.querySelector<HTMLElement>('[aria-current="page"]');
    const first = el?.querySelector<HTMLElement>('[role="menuitem"]');
    (active ?? first)?.focus({ preventScroll: true });
    const outside = (e: Event) => {
      const target = e.target as Node | null;
      if (menuRef.current?.contains(target) || triggerRef.current?.contains(target)) return;
      closeRef.current(false);
    };
    const escape = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      closeRef.current(true);
    };
    addEventListener("mousedown", outside, true);
    addEventListener("pointerdown", outside, true);
    addEventListener("keydown", escape, true);
    return () => {
      removeEventListener("mousedown", outside, true);
      removeEventListener("pointerdown", outside, true);
      removeEventListener("keydown", escape, true);
    };
  }, [anchor, triggerRef]);

  if (typeof document === "undefined") return null;

  return createPortal(
    <div
      ref={menuRef}
      role="menu"
      aria-label={t("sidebar.nav_history_menu")}
      data-nav-history-menu
      className="fixed z-50 max-h-80 w-60 overflow-y-auto rounded-card bg-surface p-1 shadow-overlay outline-none"
      style={{ left: place?.left ?? anchor.x, top: place?.top ?? anchor.y, visibility: place ? "visible" : "hidden" }}
      onKeyDown={(e) => {
        if (e.key === "Tab") { onClose(false); return; }
        if (e.key !== "ArrowDown" && e.key !== "ArrowUp" && e.key !== "Home" && e.key !== "End") return;
        const rows = [...(menuRef.current?.querySelectorAll<HTMLElement>('[role="menuitem"]') ?? [])];
        if (!rows.length) return;
        e.preventDefault();
        const at = rows.indexOf(document.activeElement as HTMLElement);
        const next = e.key === "Home" ? 0
          : e.key === "End" ? rows.length - 1
            : e.key === "ArrowDown" ? (at < 0 ? 0 : (at + 1) % rows.length)
              : (at < 0 ? rows.length - 1 : (at - 1 + rows.length) % rows.length);
        rows[next]?.focus();
      }}
    >
      {entries.length === 0
        ? <div className="px-2 py-1.5 text-meta text-ink-3">{t("sidebar.nav_history_empty")}</div>
        : entries.map((entry) => (
          <button
            key={entry.idx}
            type="button"
            role="menuitem"
            aria-current={entry.idx === current ? "page" : undefined}
            data-nav-history-entry={entry.idx}
            title={entry.path}
            onClick={() => onRestore(entry.idx)}
            className={cx(
              "flex w-full items-center gap-2 rounded-row px-2 py-1.5 text-left text-meta",
              entry.idx === current ? "bg-hover-2 font-medium text-ink" : "text-ink-2 hover:bg-hover hover:text-ink",
            )}
          >
            <span className="min-w-0 flex-1 truncate">{titleOf(entry)}</span>
            {entry.idx === current && (
              <span className="flex shrink-0 items-center text-ink-3">
                <Icon name="check" size={13} stroke={2} aria-hidden />
                <span className="sr-only">{t("sidebar.nav_history_current")}</span>
              </span>
            )}
          </button>
        ))}
    </div>,
    document.body,
  );
}
