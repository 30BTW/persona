import { Fragment, useId, useLayoutEffect, useReducer, useRef, useState, type ComponentProps, type MouseEvent, type ReactNode, type RefObject } from "react";
import { EASE } from "../../ui/atoms";
import { placePickerCard } from "../../ui/overlay";

const CARD_WIDTH = 280;
const EDGE = 8;
type Place = { side: "inside" | "left" | "right"; top: number; height: number; clippedTitle: boolean };
export type PickerButton = ComponentProps<"button">;

/** Presentation only. Callers own their selection, IME, and what confirming a row does. */
export function PickerMenu<T>({ items, current, label, itemKey, group, renderRow, onHover, onPick,
  title, detail, hasDetails, describedBy, header, footer, empty, root, mode, wide = true, onBlur,
}: {
  items: T[]; current: number; label: string; itemKey: (item: T) => string;
  group?: (item: T) => string; renderRow: (item: T, props: PickerButton) => ReactNode;
  onHover: (i: number) => void; onPick: (item: T) => void;
  title?: string; detail?: ReactNode; hasDetails: boolean; describedBy?: (item: T, index: number) => string | undefined;
  header?: ReactNode; footer?: ReactNode; empty?: ReactNode;
  root?: RefObject<HTMLDivElement | null>; mode: "at" | "plus" | "slash"; wide?: boolean;
  onBlur?: ComponentProps<"div">["onBlur"];
}) {
  const detailId = useId();
  const panel = useRef<HTMLDivElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const active = useRef<HTMLButtonElement>(null);
  const glide = useRef<HTMLSpanElement>(null);
  const card = useRef<HTMLDivElement>(null);
  const pointer = useRef<{ x: number; y: number }>(null);
  const hovered = useRef<string>(undefined);
  const [place, setPlace] = useState<Place>({ side: "inside", top: 0, height: 0, clippedTitle: false });
  const [, measure] = useReducer((n: number) => n + 1, 0);
  const width = wide ? 480 : 320;
  const activeKey = items[current] && itemKey(items[current]);
  useLayoutEffect(() => {
    const p = panel.current;
    const popup = p?.parentElement;
    const anchor = popup?.offsetParent;
    if (!p || !popup || !anchor) return;
    // New-chat composers can sit midway down the page. Size against the actual anchor
    // and visible keyboard viewport, including when an ancestor scrolls.
    const clipEdges = (node: Element): { top: number; bottom: number } | null => {
      const cs = getComputedStyle(node);
      const clips = cs.overflowX !== "visible" || cs.overflowY !== "visible"
        || cs.clipPath !== "none" || cs.contain.includes("paint");
      if (!clips) return null;
      const rect = node.getBoundingClientRect();
      // overflow clips at the padding box, so exclude the border widths.
      return {
        top: rect.top + Number.parseFloat(cs.borderTopWidth || "0"),
        bottom: rect.bottom - Number.parseFloat(cs.borderBottomWidth || "0"),
      };
    };
    const fit = () => {
      const box = anchor.getBoundingClientRect();
      const view = window.visualViewport;
      const top = view?.offsetTop ?? 0;
      const bottom = top + (view?.height ?? innerHeight);
      // An overflow/clip ancestor (the new-chat Starter's centered scroll region) can
      // sit well inside the visual viewport and hard-clip the popup. Size the panel
      // against the tightest such edges, not just the viewport, or its header search
      // box is cut in half at the top (and a flipped panel at the bottom).
      let ceiling = top;
      let floor = bottom;
      let node: Element | null = popup;
      while (node && node !== document.documentElement) {
        const edges = clipEdges(node);
        if (edges) {
          ceiling = Math.max(ceiling, edges.top);
          floor = Math.min(floor, edges.bottom);
        }
        node = node.parentElement;
      }
      const above = (mode === "plus" ? box.bottom : box.top - EDGE) - ceiling - EDGE;
      const below = floor - box.bottom - 2 * EDGE;
      const flip = mode !== "plus" && above < 144 && below > above;
      popup.style.bottom = flip ? "auto" : "";
      popup.style.top = flip ? "calc(100% + 8px)" : "";
      p.style.setProperty("--picker-room", Math.max(1, flip ? below : above) + "px");
      measure();
    };
    const scroll = (event: Event) => { if (!(event.target instanceof Node && p.contains(event.target))) fit(); };
    fit();
    const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(fit);
    observer?.observe(anchor);
    // A reflow of a clipping ancestor (sidebar toggle, header wrap, text scale) moves its
    // clip edge without resizing the anchor; observe those edges too.
    let clipNode: Element | null = popup;
    while (clipNode && clipNode !== document.documentElement) {
      if (clipEdges(clipNode)) observer?.observe(clipNode);
      clipNode = clipNode.parentElement;
    }
    window.addEventListener("resize", fit);
    window.visualViewport?.addEventListener("resize", fit);
    window.addEventListener("scroll", scroll, true);
    return () => {
      observer?.disconnect();
      window.removeEventListener("resize", fit);
      window.visualViewport?.removeEventListener("resize", fit);
      window.removeEventListener("scroll", scroll, true);
    };
  }, [mode]);
  const hover = (event: MouseEvent, i: number, key: string) => {
    const { clientX: x, clientY: y } = event;
    if (pointer.current?.x === x && pointer.current.y === y) return;
    pointer.current = { x, y };
    if ((hovered.current ?? activeKey) === key) return;
    hovered.current = key;
    onHover(i);
  };
  useLayoutEffect(() => {
    const l = list.current, row = active.current;
    const fromPointer = activeKey !== undefined && hovered.current === activeKey;
    if (!fromPointer) hovered.current = undefined;
    if (glide.current) glide.current.style.transitionProperty = fromPointer ? "none" : "";
    // A hovered row is already under the pointer, even if part of it is clipped at the scroll edge.
    if (!l || !row || fromPointer) return;
    if (row.offsetTop < l.scrollTop) l.scrollTop = row.offsetTop;
    else if (row.offsetTop + row.offsetHeight > l.scrollTop + l.clientHeight) l.scrollTop = row.offsetTop + row.offsetHeight - l.clientHeight;
  }, [current, activeKey]);

  useLayoutEffect(() => {
    const p = panel.current, row = active.current, g = glide.current;
    if (g) Object.assign(g.style, { transform: `translateY(${row?.offsetTop ?? 0}px)`, height: `${row?.offsetHeight ?? 0}px` });
    if (!p || !hasDetails) return;
    const { side, top, height } = placePickerCard(p, list.current, row, card.current, { width, cardWidth: CARD_WIDTH, edge: EDGE });
    const label = side === "inside" ? row?.querySelector<HTMLElement>("[data-picker-title]") : undefined;
    const clippedTitle = !!label && label.scrollWidth > label.clientWidth;
    setPlace(old => old.side === side && old.top === top && old.height === height && old.clippedTitle === clippedTitle
      ? old : { side, top, height, clippedTitle });
  });

  const inside = place.side === "inside";
  return (
    <div ref={root} data-composer-panel={mode === "slash" ? undefined : mode} data-slash-palette={mode === "slash" || undefined}
      className={`absolute left-0 z-20 max-w-full ${mode === "plus" ? "bottom-0" : "bottom-full mb-2"}`}
      style={{ width, animation: `fade-in 150ms ${EASE} both` }}
      onBlur={onBlur} onMouseDown={e => { if (!(e.target as Element).closest("input")) e.preventDefault(); }}>
      {/* the card's corner (14 px) less its hairline and padding (7 px) is about the rows' 8 px, so a lit row follows it */}
      <div ref={panel} className="relative flex max-h-[min(400px,calc(var(--kb-h)*0.5),var(--picker-room,400px))] flex-col rounded-card border border-line bg-surface p-1.5 shadow-overlay">
        {header}
        {items.length > 0 && (
          <div ref={list} role="listbox" aria-label={label} onScroll={detail && !inside ? measure : undefined} className="relative min-h-0 overflow-y-auto overscroll-contain">
            <span ref={glide} aria-hidden className="pointer-events-none absolute inset-x-0 top-0 rounded-control bg-hover transition-transform motion-reduce:transition-none"
              style={{ transitionDuration: "160ms", transitionTimingFunction: EASE }} />
            {items.map((item, i) => {
              const heading = group?.(item);
              const key = itemKey(item);
              return <Fragment key={key}>
                {heading && (i === 0 || heading !== group?.(items[i - 1])) && (
                  <div data-picker-group className="flex h-6 items-center px-2.5 text-xs font-medium text-ink-3">{heading}</div>
                )}
                {renderRow(item, {
                  ref: i === current ? active : undefined, type: "button", role: "option",
                  "aria-selected": i === current, "aria-describedby": describedBy?.(item, i) ?? (detail && i === current ? detailId : undefined),
                  onMouseMove: event => hover(event, i, key), onClick: () => onPick(item),
                })}
              </Fragment>;
            })}
          </div>
        )}
        {empty}
        {/* Keep room for details below the list even when the focused row has none. The card can also sit beside it. */}
        {(detail || (inside && hasDetails)) && (
          <div ref={card} id={detail ? detailId : undefined} data-picker-detail={detail ? true : undefined}
            data-slash-card={detail && mode === "slash" ? true : undefined}
            className={inside
              ? "mt-1 max-h-[min(8rem,18dvh,calc(var(--picker-room,400px)*0.34))] shrink-0 overflow-y-auto overscroll-contain border-t border-line px-2.5 pt-2 pb-1 text-meta leading-normal [overflow-wrap:anywhere]"
              : "absolute overflow-y-auto overscroll-contain rounded-card border border-line bg-surface p-3.5 shadow-overlay [overflow-wrap:anywhere]"}
            style={inside
              ? { height: "8rem", visibility: detail ? undefined : "hidden" }
              : { width: CARD_WIDTH, left: place.side === "right" ? (panel.current?.offsetWidth || width) + EDGE : -(CARD_WIDTH + EDGE), top: place.top, maxHeight: place.height }}>
            {inside ? <>
              {place.clippedTitle && <div className="font-medium text-ink">{title}</div>}
              {detail}
            </> : <>
              <div className="text-sm font-medium text-ink">{title}</div>
              <div className="mt-2 text-meta leading-normal">{detail}</div>
            </>}
          </div>
        )}
        {footer}
      </div>
    </div>
  );
}
