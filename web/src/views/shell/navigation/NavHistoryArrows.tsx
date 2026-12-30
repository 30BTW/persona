// The in-app Back / Forward arrows (like a browser's, bounded to the app's own page history) and their history menu.
// Mounted in the macOS bay tools (MacChrome.tsx) and the wide-screen sidebar header / rail; hidden on narrow screens
// where the drawer has no room for them. The buttons run the atomic Back / Restore navigation verbs; everything else
// here is presentation and menu keyboard behaviour.
import { useEffect, useId, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../../i18n";
import { goBack as goBackHistory, goForward as goForwardHistory, jumpToNavEntry, navHistorySnapshot, subscribeNavHistory } from "../../../lib/nav-stack";
import { navHistoryAriaKeyshortcuts } from "../../../lib/shortcuts";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { NavHistoryMenu, NavHistoryTooltip, preloadNavHistoryOverlays } from "../../after-paint";

const LONG_PRESS_MS = 500;
const MOVE_CANCEL_PX = 8;

type MenuAnchor = { x: number; y: number };

export const preloadNavHistoryMenu = preloadNavHistoryOverlays;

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
  const [tip, setTip] = useState<{ kind: "back" | "forward"; left: number; top: number } | null>(null);
  const tipId = useId();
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
    setTip(null);
    setMenu(point);
  };

  const closeMenu = (refocus = false) => {
    setMenu(null);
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
    void preloadNavHistoryMenu().catch(() => {});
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
    void preloadNavHistoryMenu().catch(() => {});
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

  const sizeClass = orientation === "vertical" ? "size-8" : "size-7";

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
      {menu && (
        <NavHistoryMenu
          anchor={menu}
          entries={snap.entries}
          current={snap.current}
          triggerRef={triggerRef}
          onRestore={restore}
          onClose={closeMenu}
        />
      )}
      {tip && (
        <NavHistoryTooltip
          id={tipId}
          kind={tip.kind}
          left={tip.left}
          top={tip.top}
          enabled={tip.kind === "back" ? snap.canGoBack : snap.canGoForward}
          target={tip.kind === "back" ? snap.back : snap.forward}
        />
      )}
    </div>
  );
}
