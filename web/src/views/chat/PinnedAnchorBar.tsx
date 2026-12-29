// Lazy-loaded single-row sticky reading anchor bar shown beneath the chat header (#25420).
// Appears only when the conversation has pinned messages AND the active pin is scrolled out of view
// (or while a temporary round-trip return point is active after jumping to a pin).
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { isScrollbarPress } from "../../lib/disclosure";
import { CHAT_PLACE_BOTTOM_GAP, firstLineInView } from "../../lib/handoff";
import { matchesPin } from "../../lib/message-pin-store";
import { unpinMessage, type MessagePin } from "../../lib/message-pins";
import { togglePanel, usePanel } from "../../lib/panel";
import { cx, Menu, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { scrollsAFold } from "./fold-scroll";

export interface ReturnPosition {
  atEnd: boolean;
  scrollTop: number;
  line?: string;
  offset?: number;
}

export interface PinnedAnchorBarProps {
  mid: string;
  sid: string;
  pins: readonly MessagePin[];
  scroller: HTMLDivElement | null;
  onJumpToPin: (pin: MessagePin) => void | Promise<unknown>;
  onReturnToEnd: () => void;
  onReturnToPosition: (point: ReturnPosition) => void;
  /** Incremented when the user sends a follow-up message so any stale round-trip return point clears. */
  sendEpoch?: number;
  /** Extension slot reserved for PR 2 (e.g. "Open in side panel" on desktop viewports). */
  extraActions?: (pin: MessagePin) => ReactNode;
}

function escapeSelector(value: string): string {
  return typeof CSS !== "undefined" && typeof CSS.escape === "function"
    ? CSS.escape(value)
    : value.replace(/["\\]/g, "\\$&");
}

/** Locate the pinned message element inside the chat scroller (exact item first, then owning line). */
export function locatePinnedElement(scroller: HTMLElement | null, pin: MessagePin | undefined): HTMLElement | null {
  if (!scroller || !pin) return null;
  const escapedId = escapeSelector(pin.id);
  const matches = scroller.querySelectorAll<HTMLElement>(`[data-items~="${escapedId}"]`);
  if (pin.role === "user" && /^\d+#\d+$/.test(pin.id)) {
    return [...matches].find((el) => matchesPin(pin, el.dataset.inputGeneration, el.dataset.inputTime)) ?? null;
  }
  for (const el of matches) {
    if (el.matches("[data-answer], [data-user-bubble]")) return el;
  }
  if (matches.length > 0) return matches[0]!;
  if (pin.lineId) {
    const lineEl = scroller.querySelector<HTMLElement>(`[data-line="${escapeSelector(pin.lineId)}"]`)?.firstElementChild;
    if (lineEl instanceof HTMLElement) return lineEl;
  }
  return null;
}

type PinPlacement = {
  inView: boolean;
  direction: "above" | "below";
};

function measurePinPlacement(scroller: HTMLElement, el: HTMLElement | null): PinPlacement {
  if (!el) return { inView: false, direction: "above" };
  const scRect = scroller.getBoundingClientRect();
  const elRect = el.getBoundingClientRect();
  if (scRect.height === 0 && elRect.height === 0) return { inView: false, direction: "above" };
  const pad = 8;
  const inView = elRect.bottom > scRect.top + pad && elRect.top < scRect.bottom - pad;
  const direction = elRect.top >= scRect.bottom - pad ? "below" : "above";
  return { inView, direction };
}

function isNearBottom(scroller: HTMLElement): boolean {
  const gap = scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight;
  return gap <= CHAT_PLACE_BOTTOM_GAP;
}

const SCROLL_KEYS = new Set([
  "PageUp",
  "PageDown",
  "ArrowUp",
  "ArrowDown",
  "Home",
  "End",
  " ",
  "Spacebar",
]);

function eventElement(target: EventTarget | null): Element | null {
  if (target instanceof Element) return target;
  if (target instanceof Node) return target.parentElement;
  return null;
}

function isEditableElement(node: EventTarget | null): boolean {
  const el = eventElement(node);
  if (!el) return false;
  if (el instanceof HTMLElement && el.isContentEditable) return true;
  return Boolean(el.closest('input, textarea, select, [contenteditable]:not([contenteditable="false"])'));
}

/** Mirrors ChatView's split-pane ownership rule so scroll keys in another pane or dialog never mark this pane. */
function keyTargetsThisPane(sc: HTMLElement, target: Element | null): boolean {
  const dialog = target?.closest('[role="dialog"], [aria-modal="true"]') ?? null;
  if (dialog && !dialog.contains(sc)) return false;
  const myPane = sc.closest("[data-split-pane]");
  if (!myPane) return true;
  const targetPane = target?.closest("[data-split-pane]") ?? null;
  if (targetPane) return targetPane === myPane;
  return myPane.getAttribute("data-focused") === "true";
}

function isScrollbarPointerEvent(sc: HTMLElement, e: PointerEvent): boolean {
  if (e.target !== sc) return false;
  const rect = sc.getBoundingClientRect();
  if (
    isScrollbarPress({
      targetIsView: true,
      clientX: typeof e.clientX === "number" && rect.width > 0 ? e.clientX : undefined,
      rectLeft: rect.left,
      rectRight: rect.right,
      clientWidth: sc.clientWidth,
      offsetWidth: sc.offsetWidth,
      dir: typeof getComputedStyle === "function" ? getComputedStyle(sc).direction : undefined,
    })
  ) {
    return true;
  }
  return (
    typeof e.clientY === "number" &&
    rect.height > 0 &&
    sc.offsetHeight > sc.clientHeight &&
    e.clientY >= rect.top + sc.clientHeight &&
    e.clientY <= rect.bottom
  );
}

/** Desktop-only side-panel toggle rendered inside PinnedAnchorBar's `extraActions` slot (#25420). */
export function PinnedSidePanelAction({
  mid,
  sid,
  pin,
  speaker,
  panelDrawn = true,
}: {
  mid: string;
  sid: string;
  pin: MessagePin;
  speaker?: string;
  panelDrawn?: boolean;
}) {
  const panel = usePanel();
  const isOpen = panelDrawn && panel?.kind === "message" && panel.mid === mid && panel.sid === sid && panel.id === pin.id;
  const label = t(isOpen ? "chat-messagepins.close_side_panel" : "chat-messagepins.open_side_panel");
  return (
    <button
      type="button"
      data-pinned-anchor-side-panel=""
      aria-pressed={isOpen}
      aria-label={label}
      title={label}
      onClick={() =>
        togglePanel({
          kind: "message",
          mid,
          sid,
          id: pin.id,
          generation: pin.generation,
          lineId: pin.lineId,
          role: pin.role,
          text: pin.text,
          excerpt: pin.excerpt,
          ts: pin.ts,
          speaker: pin.role === "assistant" ? speaker : undefined,
        })
      }
      className={cx(
        "touch-hit inline-flex size-7 shrink-0 items-center justify-center rounded-control transition-colors max-sm:hidden motion-reduce:transition-none",
        isOpen
          ? "bg-accent-tint/70 text-accent-ink hover:bg-accent-tint"
          : "text-ink-2 hover:bg-hover hover:text-ink",
      )}
    >
      <Icon name="sidebar" size={13} />
    </button>
  );
}

export default function PinnedAnchorBar({
  mid,
  sid,
  pins,
  scroller,
  onJumpToPin,
  onReturnToEnd,
  onReturnToPosition,
  sendEpoch = 0,
  extraActions,
}: PinnedAnchorBarProps) {
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [menuAnchor, setMenuAnchor] = useState<HTMLElement | null>(null);
  const [returnPoint, setReturnPoint] = useState<ReturnPosition | null>(null);
  const [placement, setPlacement] = useState<PinPlacement>({ inView: true, direction: "above" });

  const prevPinIds = useRef<string[]>([]);
  const prevSendEpoch = useRef(sendEpoch);
  const readerScrolled = useRef(false);

  // Switch active anchor to any newly added pin, and fall back gracefully when a pin is removed.
  useEffect(() => {
    const ids = pins.map((p) => p.id);
    const prev = prevPinIds.current;
    prevPinIds.current = ids;
    const added = ids.find((id) => !prev.includes(id));
    if (added) {
      setSelectedId(added);
    } else if (selectedId && !ids.includes(selectedId)) {
      setSelectedId(ids[ids.length - 1] ?? null);
    }
  }, [pins, selectedId]);

  // Reset transient state when switching conversations.
  useEffect(() => {
    setReturnPoint(null);
    setMenuAnchor(null);
    setSelectedId(null);
    readerScrolled.current = false;
  }, [mid, sid]);

  // Clear round-trip return point when the user sends a new follow-up message.
  useEffect(() => {
    if (prevSendEpoch.current !== sendEpoch) {
      prevSendEpoch.current = sendEpoch;
      setReturnPoint(null);
    }
  }, [sendEpoch]);

  // Clear round-trip return point if all pins are removed.
  useEffect(() => {
    if (pins.length === 0) setReturnPoint(null);
  }, [pins.length]);

  const activeIndex = useMemo(() => {
    if (pins.length === 0) return -1;
    if (selectedId) {
      const idx = pins.findIndex((p) => p.id === selectedId);
      if (idx >= 0) return idx;
    }
    return pins.length - 1;
  }, [pins, selectedId]);

  const activePin = activeIndex >= 0 ? pins[activeIndex] : undefined;

  // Observe whether the active pinned message is currently within the chat viewport,
  // and clear any temporary return point once the reader manually scrolls back to the bottom.
  useEffect(() => {
    if (!scroller || !activePin) return;

    let observedEl: HTMLElement | null = null;
    let intersection: IntersectionObserver | null = null;

    const updatePlacement = () => {
      const el = locatePinnedElement(scroller, activePin);
      if (el !== observedEl) {
        if (intersection && observedEl) intersection.unobserve(observedEl);
        observedEl = el;
        if (intersection && observedEl) intersection.observe(observedEl);
      }
      const next = measurePinPlacement(scroller, el);
      setPlacement((prev) => (prev.inView === next.inView && prev.direction === next.direction ? prev : next));
    };

    if (typeof IntersectionObserver !== "undefined") {
      intersection = new IntersectionObserver(
        (entries) => {
          const entry = entries.at(-1);
          if (!entry) return;
          const next = measurePinPlacement(scroller, observedEl);
          const inView = entry.isIntersecting || next.inView;
          setPlacement((prev) => (prev.inView === inView && prev.direction === next.direction ? prev : { inView, direction: next.direction }));
        },
        { root: scroller, threshold: [0, 0.05] },
      );
    }

    const onWheel = (e: WheelEvent) => {
      const target = eventElement(e.target);
      if (typeof e.deltaY === "number") {
        if (e.deltaY === 0 || scrollsAFold(target, scroller, e.deltaY)) return;
      } else if (scrollsAFold(target, scroller, 1) || scrollsAFold(target, scroller, -1)) {
        return;
      }
      readerScrolled.current = true;
    };

    let lastTouchY: number | null = null;
    const onTouchStart = (e: TouchEvent) => {
      lastTouchY = e.touches?.[0]?.clientY ?? null;
      const target = eventElement(e.target);
      if (scrollsAFold(target, scroller, 1) || scrollsAFold(target, scroller, -1)) return;
      readerScrolled.current = true;
    };

    const onTouchMove = (e: TouchEvent) => {
      const y = e.touches?.[0]?.clientY;
      if (lastTouchY === null || y === undefined) return;
      const movement = lastTouchY - y;
      lastTouchY = y;
      if (!movement || scrollsAFold(eventElement(e.target), scroller, movement)) return;
      readerScrolled.current = true;
    };

    const onTouchEnd = () => {
      lastTouchY = null;
    };

    const onPointerDown = (e: PointerEvent) => {
      if (!isScrollbarPointerEvent(scroller, e)) return;
      readerScrolled.current = true;
    };

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.isComposing) return;
      if (!SCROLL_KEYS.has(e.key)) return;
      const target = eventElement(e.target);
      const active = document.activeElement instanceof Element ? document.activeElement : null;
      if (isEditableElement(target) || isEditableElement(active)) return;
      const owner = target && target !== document.body && target !== document.documentElement ? target : active;
      if (!keyTargetsThisPane(scroller, owner)) return;
      readerScrolled.current = true;
    };

    const onScroll = () => {
      updatePlacement();
      if (readerScrolled.current && isNearBottom(scroller)) {
        setReturnPoint((prev) => (prev ? null : prev));
      }
    };

    updatePlacement();
    scroller.addEventListener("scroll", onScroll, { passive: true });
    scroller.addEventListener("wheel", onWheel, { passive: true });
    scroller.addEventListener("touchstart", onTouchStart, { passive: true });
    scroller.addEventListener("touchmove", onTouchMove, { passive: true });
    scroller.addEventListener("touchend", onTouchEnd, { passive: true });
    scroller.addEventListener("touchcancel", onTouchEnd, { passive: true });
    scroller.addEventListener("pointerdown", onPointerDown, { passive: true });
    window.addEventListener("keydown", onKeyDown);

    let resize: ResizeObserver | null = null;
    if (typeof ResizeObserver !== "undefined") {
      resize = new ResizeObserver(updatePlacement);
      resize.observe(scroller);
    }

    const content = scroller.querySelector<HTMLElement>("[data-chat-content]") ?? scroller;
    let mutations: MutationObserver | null = null;
    if (typeof MutationObserver !== "undefined") {
      mutations = new MutationObserver(() => {
        if (!observedEl || !observedEl.isConnected) updatePlacement();
      });
      mutations.observe(content, { childList: true, subtree: true });
    }

    return () => {
      scroller.removeEventListener("scroll", onScroll);
      scroller.removeEventListener("wheel", onWheel);
      scroller.removeEventListener("touchstart", onTouchStart);
      scroller.removeEventListener("touchmove", onTouchMove);
      scroller.removeEventListener("touchend", onTouchEnd);
      scroller.removeEventListener("touchcancel", onTouchEnd);
      scroller.removeEventListener("pointerdown", onPointerDown);
      window.removeEventListener("keydown", onKeyDown);
      intersection?.disconnect();
      resize?.disconnect();
      mutations?.disconnect();
    };
  }, [scroller, activePin]);

  const jumpTo = useCallback(
    (pin: MessagePin) => {
      readerScrolled.current = false;
      if (scroller && !returnPoint) {
        const atEnd = isNearBottom(scroller);
        const lineInfo = firstLineInView(scroller);
        setReturnPoint({
          atEnd,
          scrollTop: scroller.scrollTop,
          line: lineInfo.line,
          offset: lineInfo.offset,
        });
      }
      void onJumpToPin(pin);
    },
    [scroller, returnPoint, onJumpToPin],
  );

  const handleReturn = useCallback(() => {
    const point = returnPoint;
    if (!point) return;
    readerScrolled.current = false;
    setReturnPoint(null);
    if (point.atEnd) onReturnToEnd();
    else onReturnToPosition(point);
  }, [returnPoint, onReturnToEnd, onReturnToPosition]);

  const handleUnpin = useCallback(() => {
    if (!activePin) return;
    setMenuAnchor(null);
    unpinMessage(mid, sid, activePin.id);
    if (pins.length <= 1) setReturnPoint(null);
  }, [activePin, mid, sid, pins.length]);

  const switcherItems = useMemo<MenuItem[]>(() => {
    if (pins.length <= 1) return [];
    return pins.map((pin, idx) => ({
      key: pin.id,
      label: `${idx + 1}. ${pin.excerpt}`,
      icon: pin.id === activePin?.id ? "check" : "pin",
      onSelect: () => {
        setSelectedId(pin.id);
        setMenuAnchor(null);
        jumpTo(pin);
      },
    }));
  }, [pins, activePin?.id, jumpTo]);

  if (!activePin || (placement.inView && !returnPoint)) return null;

  const jumpLabel = t("chat-messagepins.jump_here");
  const returnLabel = t("chat-messagepins.return_position");
  const unpinLabel = t("chat-messagepins.unpin");
  const countLabel = `${activeIndex + 1}/${pins.length}`;

  return (
    <section
      aria-label={t("chat-messagepins.bar_region")}
      data-pinned-anchor-bar
      className="relative z-10 shrink-0 border-b border-line bg-inset/70"
    >
      <div className="mx-auto flex min-h-9 w-full reading items-center gap-1.5 px-5 py-1 sm:px-8">
        <button
          type="button"
          data-pinned-anchor-target
          aria-label={t("chat-messagepins.jump_to_excerpt", { excerpt: activePin.excerpt })}
          title={activePin.excerpt}
          onClick={() => jumpTo(activePin)}
          className="touch-hit flex min-w-0 flex-1 items-center gap-2 rounded-control px-1.5 py-1 text-left transition-colors hover:bg-hover"
        >
          <Icon name="pin" size={13} className="shrink-0 fill-current text-accent-ink" />
          <span data-pinned-anchor-excerpt className="min-w-0 flex-1 truncate text-xs font-medium text-ink">
            {activePin.excerpt}
          </span>
        </button>

        {pins.length > 1 && (
          <button
            type="button"
            data-pinned-anchor-switcher
            aria-haspopup="menu"
            aria-expanded={Boolean(menuAnchor)}
            aria-label={t("chat-messagepins.switch_pin", { current: activeIndex + 1, total: pins.length })}
            title={t("chat-messagepins.switch_pin", { current: activeIndex + 1, total: pins.length })}
            onClick={(e) => setMenuAnchor(menuAnchor ? null : e.currentTarget)}
            className={cx(
              "touch-hit inline-flex h-7 shrink-0 items-center gap-0.5 rounded-control px-2 text-xs font-medium whitespace-nowrap text-ink-2 tabular-nums transition-colors hover:bg-hover hover:text-ink",
              menuAnchor && "bg-hover text-ink",
            )}
          >
            <span>{countLabel}</span>
            <Icon name="chevron" size={11} stroke={2.1} className="text-ink-3" />
          </button>
        )}

        {!placement.inView && (
          <button
            type="button"
            data-pinned-anchor-jump
            aria-label={jumpLabel}
            title={jumpLabel}
            onClick={() => jumpTo(activePin)}
            className="touch-hit inline-flex h-7 shrink-0 items-center gap-1 rounded-control px-2 text-xs font-medium whitespace-nowrap text-ink-2 transition-colors hover:bg-hover hover:text-ink"
          >
            <Icon name={placement.direction === "below" ? "arrowDown" : "arrowUp"} size={12} />
            <span className="max-sm:sr-only">{jumpLabel}</span>
          </button>
        )}

        {returnPoint && (
          <button
            type="button"
            data-pinned-anchor-return
            aria-label={returnLabel}
            title={returnLabel}
            onClick={handleReturn}
            className="touch-hit inline-flex h-7 shrink-0 items-center gap-1 rounded-control bg-surface px-2 text-xs font-medium whitespace-nowrap text-accent-ink shadow-hairline transition-colors hover:bg-hover"
          >
            <Icon name="cornerUpLeft" size={12} />
            <span>{returnLabel}</span>
          </button>
        )}

        {extraActions?.(activePin)}

        <button
          type="button"
          data-pinned-anchor-unpin
          aria-label={unpinLabel}
          title={unpinLabel}
          onClick={handleUnpin}
          className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink"
        >
          <Icon name="x" size={13} />
        </button>
      </div>

      {menuAnchor && switcherItems.length > 0 && (
        <Menu anchor={menuAnchor} onClose={() => setMenuAnchor(null)} items={switcherItems} width={280} />
      )}
    </section>
  );
}
