// The in-app Back / Forward arrows (like a browser's, bounded to the app's own page history) and their history menu.
// Mounted in the macOS bay tools (MacChrome.tsx) and the wide-screen sidebar header / rail; hidden on narrow screens
// where the drawer has no room for them. The buttons run the atomic Back / Restore navigation verbs; everything else
// here is presentation and menu keyboard behaviour.
import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { createPortal } from "react-dom";
import { t } from "../../../i18n";
import { goBack as goBackHistory, goForward as goForwardHistory, jumpToNavEntry, navHistorySnapshot, subscribeNavHistory, type NavEntry } from "../../../lib/nav-stack";
import { navHistoryAriaKeyshortcuts, navHistoryShortcutHint } from "../../../lib/shortcuts";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";

const LONG_PRESS_MS = 500;
const MOVE_CANCEL_PX = 8;

type MenuAnchor = { x: number; y: number };

type HistoryArrowProps = {
  kind: "back" | "forward";
  enabled: boolean;
  label: string;
  shortcut: string;
  expanded: boolean;
  sizeClass: string;
  onGoBack: () => void;
  onRestore: () => void;
  onOpenMenu: (e: React.MouseEvent<HTMLButtonElement>) => void;
  onPressStart: (e: React.PointerEvent<HTMLButtonElement>) => void;
  onPressMove: (e: React.PointerEvent<HTMLButtonElement>) => void;
  onPressEnd: () => void;
  onKeyOpen: (e: React.KeyboardEvent<HTMLButtonElement>) => void;
  onEnter: (e: React.SyntheticEvent<HTMLButtonElement>) => void;
  onLeave: () => void;
  describedBy?: string;
};

/** One arrow button: the Back arrow runs `onGoBack`, the Forward arrow restores the next entry through `onRestore`. */
function HistoryArrow({ kind, enabled, label, shortcut, expanded, sizeClass, onGoBack, onRestore, onOpenMenu, onPressStart, onPressMove, onPressEnd, onKeyOpen, onEnter, onLeave, describedBy }: HistoryArrowProps) {
  const className = cx(
    "touch-hit relative z-10 flex shrink-0 items-center justify-center rounded-control transition-[background-color,color,transform] duration-150",
    sizeClass,
    enabled ? "text-ink-3 hover:bg-hover hover:text-ink active:scale-[0.94]" : "cursor-default text-ink-3 opacity-55 dark:opacity-70",
  );
  return kind === "back"
    ? (
      <button
        type="button"
        data-nav-history-back
        aria-disabled={!enabled ? "true" : undefined}
        aria-keyshortcuts={shortcut}
        aria-haspopup="menu"
        aria-expanded={expanded ? "true" : undefined}
        aria-describedby={describedBy}
        onClick={onGoBack}
        onContextMenu={onOpenMenu}
        onPointerDown={onPressStart}
        onPointerMove={onPressMove}
        onPointerUp={onPressEnd}
        onPointerCancel={onPressEnd}
        onPointerLeave={() => { onPressEnd(); onLeave(); }}
        onKeyDown={onKeyOpen}
        onMouseEnter={onEnter}
        onMouseLeave={onLeave}
        onFocus={onEnter}
        onBlur={onLeave}
        className={className}
      >
        <Icon name="arrowLeft" size={15} stroke={1.8} aria-hidden />
        <span className="sr-only">{label}</span>
      </button>
    )
    : (
      <button
        type="button"
        data-nav-history-forward
        aria-disabled={!enabled ? "true" : undefined}
        aria-keyshortcuts={shortcut}
        aria-haspopup="menu"
        aria-expanded={expanded ? "true" : undefined}
        aria-describedby={describedBy}
        onClick={onRestore}
        onContextMenu={onOpenMenu}
        onPointerDown={onPressStart}
        onPointerMove={onPressMove}
        onPointerUp={onPressEnd}
        onPointerCancel={onPressEnd}
        onPointerLeave={() => { onPressEnd(); onLeave(); }}
        onKeyDown={onKeyOpen}
        onMouseEnter={onEnter}
        onMouseLeave={onLeave}
        onFocus={onEnter}
        onBlur={onLeave}
        className={className}
      >
        <Icon name="arrowRight" size={15} stroke={1.8} aria-hidden />
        <span className="sr-only">{label}</span>
      </button>
    );
}

/** The two arrow buttons plus the history menu opened by right-click, long press, or the keyboard's context key. */
export function NavHistoryArrows({ orientation = "horizontal", className }: { orientation?: "horizontal" | "vertical"; className?: string }) {
  const snap = useSyncExternalStore(subscribeNavHistory, navHistorySnapshot, navHistorySnapshot);
  const [menu, setMenu] = useState<MenuAnchor | null>(null);
  const [place, setPlace] = useState<{ left: number; top: number } | null>(null);
  const [tip, setTip] = useState<{ kind: "back" | "forward"; left: number; top: number } | null>(null);
  const tipId = useId();
  const menuRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLElement | null>(null);
  const press = useRef<{ timer: ReturnType<typeof setTimeout>; x: number; y: number } | null>(null);
  const suppressClick = useRef(false);

  const cancelPress = () => {
    if (press.current) clearTimeout(press.current.timer);
    press.current = null;
  };
  useEffect(() => cancelPress, []);

  const openMenuAt = (point: { x: number; y: number }, trigger: HTMLElement) => {
    triggerRef.current = trigger;
    setPlace(null);
    setTip(null);
    setMenu(point);
  };

  const closeMenu = (refocus = false) => {
    setMenu(null);
    setPlace(null);
    if (refocus) triggerRef.current?.focus?.({ preventScroll: true });
  };

  // Right-click and long press open the menu; the click that follows a long press is swallowed once.
  const openFromContext = (e: React.MouseEvent<HTMLButtonElement>) => {
    e.preventDefault();
    e.stopPropagation();
    openMenuAt({ x: e.clientX, y: e.clientY }, e.currentTarget);
  };
  const startPress = (e: React.PointerEvent<HTMLButtonElement>) => {
    if (e.pointerType === "mouse" && e.button !== 0) return;
    cancelPress();
    const trigger = e.currentTarget;
    const x = e.clientX;
    const y = e.clientY;
    const timer = setTimeout(() => {
      press.current = null;
      suppressClick.current = true;
      setTimeout(() => { suppressClick.current = false; }, 600);
      openMenuAt({ x, y }, trigger);
    }, LONG_PRESS_MS);
    press.current = { timer, x, y };
  };
  const movePress = (e: React.PointerEvent<HTMLButtonElement>) => {
    const started = press.current;
    if (started && (Math.abs(e.clientX - started.x) > MOVE_CANCEL_PX || Math.abs(e.clientY - started.y) > MOVE_CANCEL_PX)) cancelPress();
  };
  const openFromKeyboard = (e: React.KeyboardEvent<HTMLButtonElement>) => {
    if (e.key !== "ContextMenu" && !(e.shiftKey && e.key === "F10")) return;
    e.preventDefault();
    const rect = e.currentTarget.getBoundingClientRect();
    openMenuAt({ x: rect.left, y: rect.bottom + 4 }, e.currentTarget);
  };

  const showTip = (kind: "back" | "forward", e: React.SyntheticEvent<HTMLButtonElement>) => {
    if (menu) return;
    const rect = e.currentTarget.getBoundingClientRect();
    const vw = typeof window !== "undefined" && window.innerWidth ? window.innerWidth : 1024;
    const width = 240;
    const left = Math.min(Math.max(8, rect.left), Math.max(8, vw - width - 8));
    setTip({ kind, left, top: Math.round(rect.bottom + 6) });
  };
  const hideTip = () => setTip(null);

  const goBack = () => {
    if (suppressClick.current) { suppressClick.current = false; return; }
    goBackHistory();
  };
  // Restores a history entry: the next one for the Forward arrow (whose click passes an event), or the chosen row
  // in the menu (which passes its idx).
  const restore = (choice?: number | React.MouseEvent) => {
    if (suppressClick.current) { suppressClick.current = false; return; }
    if (typeof choice === "number") {
      jumpToNavEntry(choice);
      closeMenu();
    } else {
      goForwardHistory();
    }
  };

  // Keep the menu inside the viewport once its size is known.
  useLayoutEffect(() => {
    if (!menu) return;
    const el = menuRef.current;
    const width = el?.offsetWidth || 240;
    const height = el?.offsetHeight || 320;
    const margin = 8;
    const vw = typeof window !== "undefined" && window.innerWidth ? window.innerWidth : 1024;
    const vh = typeof window !== "undefined" && window.innerHeight ? window.innerHeight : 768;
    const left = Math.min(Math.max(margin, menu.x), Math.max(margin, vw - width - margin));
    const top = Math.min(Math.max(margin, menu.y), Math.max(margin, vh - height - margin));
    setPlace({ left, top });
  }, [menu, snap.entries.length]);

  useEffect(() => {
    if (!menu) return;
    const el = menuRef.current;
    const current = el?.querySelector<HTMLElement>('[aria-current="page"]');
    const first = el?.querySelector<HTMLElement>('[role="menuitem"]');
    (current ?? first)?.focus({ preventScroll: true });
    const outside = (e: Event) => {
      const target = e.target as Node | null;
      if (menuRef.current?.contains(target) || triggerRef.current?.contains(target)) return;
      setMenu(null);
      setPlace(null);
    };
    const escape = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      setMenu(null);
      setPlace(null);
      triggerRef.current?.focus?.({ preventScroll: true });
    };
    addEventListener("mousedown", outside, true);
    addEventListener("pointerdown", outside, true);
    addEventListener("keydown", escape, true);
    return () => {
      removeEventListener("mousedown", outside, true);
      removeEventListener("pointerdown", outside, true);
      removeEventListener("keydown", escape, true);
    };
  }, [menu]);

  const titleOf = (entry: NavEntry | null) => (entry ? entry.title || entry.path : "");
  const backTip = snap.canGoBack && snap.back
    ? `${t("sidebar.nav_history_back_to", { title: titleOf(snap.back) })} (${navHistoryShortcutHint("back")})`
    : t("sidebar.nav_history_back_unavailable");
  const forwardTip = snap.canGoForward && snap.forward
    ? `${t("sidebar.nav_history_forward_to", { title: titleOf(snap.forward) })} (${navHistoryShortcutHint("forward")})`
    : t("sidebar.nav_history_forward_unavailable");
  const sizeClass = orientation === "vertical" ? "size-8" : "size-7";

  const menuItems = snap.entries;
  const menuNode = menu && typeof document !== "undefined"
    ? createPortal(
      <div
        ref={menuRef}
        role="menu"
        aria-label={t("sidebar.nav_history_menu")}
        data-nav-history-menu
        className="fixed z-50 max-h-80 w-60 overflow-y-auto rounded-card bg-surface p-1 shadow-overlay outline-none"
        style={{ left: place?.left ?? menu.x, top: place?.top ?? menu.y, visibility: place ? "visible" : "hidden" }}
        onKeyDown={(e) => {
          if (e.key === "Tab") { closeMenu(); return; }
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
        {menuItems.length === 0
          ? <div className="px-2 py-1.5 text-meta text-ink-3">{t("sidebar.nav_history_empty")}</div>
          : menuItems.map((entry) => (
            <button
              key={entry.idx}
              type="button"
              role="menuitem"
              aria-current={entry.idx === snap.current ? "page" : undefined}
              data-nav-history-entry={entry.idx}
              title={entry.path}
              onClick={() => restore(entry.idx)}
              className={cx(
                "flex w-full items-center gap-2 rounded-row px-2 py-1.5 text-left text-meta",
                entry.idx === snap.current ? "bg-hover-2 font-medium text-ink" : "text-ink-2 hover:bg-hover hover:text-ink",
              )}
            >
              <span className="min-w-0 flex-1 truncate">{titleOf(entry)}</span>
              {entry.idx === snap.current && (
                <span className="flex shrink-0 items-center text-ink-3">
                  <Icon name="check" size={13} stroke={2} aria-hidden />
                  <span className="sr-only">{t("sidebar.nav_history_current")}</span>
                </span>
              )}
            </button>
          ))}
      </div>,
      document.body,
    )
    : null;

  return (
    <div
      data-nav-history-buttons
      className={cx("flex shrink-0 items-center", orientation === "vertical" ? "flex-col gap-0.5" : "gap-0.5", className)}
    >
      <HistoryArrow
        kind="back"
        enabled={snap.canGoBack}
        label={t("sidebar.nav_history_back")}
        shortcut={navHistoryAriaKeyshortcuts("back")}
        expanded={menu !== null}
        sizeClass={sizeClass}
        onGoBack={goBack}
        onRestore={restore}
        onOpenMenu={openFromContext}
        onPressStart={startPress}
        onPressMove={movePress}
        onPressEnd={cancelPress}
        onKeyOpen={openFromKeyboard}
        onEnter={(e) => showTip("back", e)}
        onLeave={hideTip}
        describedBy={tip?.kind === "back" ? tipId : undefined}
      />
      <HistoryArrow
        kind="forward"
        enabled={snap.canGoForward}
        label={t("sidebar.nav_history_forward")}
        shortcut={navHistoryAriaKeyshortcuts("forward")}
        expanded={menu !== null}
        sizeClass={sizeClass}
        onGoBack={goBack}
        onRestore={restore}
        onOpenMenu={openFromContext}
        onPressStart={startPress}
        onPressMove={movePress}
        onPressEnd={cancelPress}
        onKeyOpen={openFromKeyboard}
        onEnter={(e) => showTip("forward", e)}
        onLeave={hideTip}
        describedBy={tip?.kind === "forward" ? tipId : undefined}
      />
      {menuNode}
      {tip && typeof document !== "undefined"
        ? createPortal(
          <div
            id={tipId}
            role="tooltip"
            data-nav-history-tooltip
            className="pointer-events-none fixed z-50 max-w-72 rounded-control bg-tooltip-bg px-2 py-1 text-meta text-tooltip-fg shadow-overlay"
            style={{ left: tip.left, top: tip.top }}
          >
            {tip.kind === "back" ? backTip : forwardTip}
          </div>,
          document.body,
        )
        : null}
    </div>
  );
}
