// Lightweight viewport-aware anchored popover for the staged New Agent page.
// Renders in-tree with fixed viewport coordinates (no document.body portal) and reuses
// ui/overlay.ts placement and escape-stack primitives so popovers flip cleanly above/below
// their trigger, respect mobile visualViewport above soft keyboards, and close on Escape
// or outside pointerdown.
import { useEffect, useLayoutEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { keyboardFrame } from "../../lib/viewport";
import { cx } from "../../ui/atoms";
import { NARROW_QUERY, placeMenu, useEscapeClose, useMedia } from "../../ui/overlay";

export interface AnchoredPopoverProps {
  open: boolean;
  anchor: HTMLElement | null;
  onClose: () => void;
  label: string;
  width?: number;
  side?: "top" | "bottom";
  align?: "left" | "right";
  testId?: string;
  className?: string;
  children: ReactNode;
}

export function AnchoredPopover({
  open,
  anchor,
  onClose,
  label,
  width = 360,
  side = "top",
  align = "left",
  testId,
  className,
  children,
}: AnchoredPopoverProps) {
  const panelRef = useRef<HTMLDivElement>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const narrow = useMedia(NARROW_QUERY);
  const [style, setStyle] = useState<CSSProperties>({ visibility: "hidden" });
  const visible = Boolean(open && anchor);

  useEscapeClose(visible, onClose);

  useEffect(() => {
    if (!visible) return;
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (!target) return;
      if (panelRef.current?.contains(target) || anchor?.contains(target)) return;
      // Ignore clicks inside nested portaled menus or modal dialogs (e.g. confirmations or submenus).
      if (target instanceof Element && target.closest('[role="menu"], [data-menu], [data-model-panel], [aria-modal="true"], [role="alertdialog"]')) return;
      onCloseRef.current();
    };
    addEventListener("pointerdown", onPointerDown, true);
    return () => removeEventListener("pointerdown", onPointerDown, true);
  }, [visible, anchor]);

  useLayoutEffect(() => {
    if (!visible || !anchor || !panelRef.current) return;
    const reposition = () => {
      const el = panelRef.current;
      if (!el || !anchor) return;
      if (!anchor.isConnected) {
        onCloseRef.current();
        return;
      }
      const view = narrow ? keyboardFrame(innerHeight, window.visualViewport) : undefined;
      const clampedW = Math.min(width, Math.max(240, innerWidth - 16));
      el.style.width = `${clampedW}px`;
      const prevMaxH = el.style.maxHeight;
      const prevScrollTop = el.scrollTop;
      el.style.maxHeight = "none";
      const naturalH = el.offsetHeight;
      el.style.maxHeight = prevMaxH;
      el.scrollTop = prevScrollTop;
      const rect = anchor.getBoundingClientRect();
      const placed = placeMenu(rect, naturalH, {
        width: clampedW,
        align,
        side,
        screenW: innerWidth,
        screenH: innerHeight,
        view,
        gap: 8,
        beside: !narrow,
      });
      const above = placed.top + Math.min(naturalH, placed.maxHeight ?? naturalH) <= rect.top + 2;
      setStyle({
        left: placed.left,
        top: placed.top,
        width: placed.width,
        maxHeight: placed.maxHeight !== undefined ? `${placed.maxHeight}px` : undefined,
        transformOrigin: `${above ? "bottom" : "top"} ${align}`,
        ["--pop-dy" as string]: above ? "4px" : "-4px",
        animation: "pop-in 120ms var(--ease-out-strong) both",
      });
    };
    const onScroll = (e: Event) => {
      const target = e.target as Node | null;
      if (target && panelRef.current?.contains(target)) return;
      reposition();
    };
    reposition();
    const vv = window.visualViewport;
    window.addEventListener("resize", reposition);
    window.addEventListener("scroll", onScroll, true);
    vv?.addEventListener("resize", reposition);
    vv?.addEventListener("scroll", reposition);
    let ro: ResizeObserver | undefined;
    if (typeof ResizeObserver !== "undefined") {
      ro = new ResizeObserver(reposition);
      ro.observe(panelRef.current);
    }
    return () => {
      window.removeEventListener("resize", reposition);
      window.removeEventListener("scroll", onScroll, true);
      vv?.removeEventListener("resize", reposition);
      vv?.removeEventListener("scroll", reposition);
      ro?.disconnect();
    };
  }, [visible, anchor, width, side, align, narrow]);

  if (!visible) return null;

  return (
    <div
      ref={panelRef}
      role="dialog"
      aria-label={label}
      data-testid={testId}
      data-staged-popover
      style={style}
      className={cx(
        "fixed z-50 flex flex-col overflow-y-auto rounded-card border border-line/80 bg-surface p-3 shadow-overlay outline-none",
        className,
      )}
    >
      {children}
    </div>
  );
}
