// A live card pinned to the top of its conversation (#23000), drawn as the owner chose it (option B, 12-05): a card at
// the top of the chat column, in the assistant's bubble gray with the cards' radius. Folded it is its count row: the
// card's title with its status under it, its counts (the hub's `View.counts`, at most four, each a number in its color
// over its label) and a chevron, all one button. Open, the card grows in place under the count row, which stays on top
// as its index; the card is in the page's flow, so the conversation under it moves down and nothing is drawn over it
// (no dim, no shadow, no line, no fade). The body takes at most 60% of the page's height, less what the conversation
// needs to keep its newest turn whole above the composer, and ends between two of its blocks, so no row is cut in half;
// past that it scrolls, coming to rest with a whole section or row under the count row, at its end too. While the card
// is drawn, the conversation under it shows nothing drawn in part at its top once it rests: what crosses its top edge is
// hidden down to the gap under it (styles.css); while it scrolls the edge fades. Loaded by PinnedCardSlot.tsx only when
// there is one. The iPhone's is apple/Persona/Views/Chat/PinnedCard.swift.
import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from "react";
import { formatList, formatNumber, t } from "../../i18n";
import type { AssistantView, View, ViewCount } from "../../lib/extension-wire";
import { LiveCard } from "../../ui/AssistantCard";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { PINNED_BREAK, pinnedInk } from "../extensions/pinned-look";

/** What a pinned card says under its title: the text of its leading section keyed `status` (the progress card's update
 *  time), which its open body leaves out; "" without one. The hub's words, never a line of its fallback. */
export function pinnedStatus(view: View): string {
  const first = view.sections?.[0];
  if (first?.key !== "status") return "";
  for (const it of first.items ?? []) if (it?.type === "text" && typeof it.text === "string" && it.text) return it.text;
  return "";
}

/** The counts the count row shows: the hub's, in its order, at most four; never counted from the card's rows. */
export function pinnedCounts(view: View): ViewCount[] {
  const counts: unknown[] = Array.isArray(view.counts) ? view.counts : [];
  return counts.filter((c): c is ViewCount => !!c && typeof (c as ViewCount).label === "string" && Number.isFinite((c as ViewCount).count)).slice(0, 4);
}

// A block whose last few pixels pass the limit still fits: they are its own padding (a row's is 6 px, a button's 8),
// and the limit itself is a fraction of the window's height, rounded.
const SLACK = 4;

/**
 * The open body's height: none of its own (all of it shows) when it fits in `most`; else the lowest bottom of one of its
 * blocks that fits, so its edge falls between two rows; none (the limit cuts it) when not even the first block fits.
 */
export function snappedHeight(full: number, most: number, breaks: number[]): number | undefined {
  if (full <= most) return undefined;
  let best = 0;
  for (const b of breaks) if (b <= most + SLACK && b > best) best = b;
  return best > 0 ? Math.min(best, most) : undefined;
}

/** How tall the conversation's top edge fades while a pinned card is drawn (styles.css, `[data-pinned-card]`), so a
 *  line half under it dims rather than shows cut, as under the iPhone's card. */
export const CONVERSATION_FADE = 24;

/**
 * The open body's limit once the conversation under the card keeps its newest turn whole above the composer: `most`
 * less what the conversation lacks for that (`lack`), but never under half of `most` (a turn taller than the page then
 * shows its end, its top under the conversation's faded edge).
 */
export function leaveRoom(most: number, lack: number): number {
  return Math.max(most - Math.max(0, lack), most / 2);
}

/** The last laid-out block of the chat's content: its newest turn (a wrapper with `display: contents` is looked into). */
function lastBlock(el: Element): HTMLElement | undefined {
  for (let i = el.children.length - 1; i >= 0; i--) {
    const child = el.children[i] as HTMLElement;
    if (getComputedStyle(child).display === "contents") {
      const inner = lastBlock(child);
      if (inner) return inner;
    } else if (child.getBoundingClientRect().height > 0) return child;
  }
  return undefined;
}

/** How much taller the conversation under the card must be to show its newest turn whole, with the padding under it and
 *  clear of its faded top edge; 0 when it already does, or when the page has no conversation (ChatView's). */
function conversationLack(panel: HTMLElement): number {
  const page = panel.closest("[data-pinned-card]")?.parentElement;
  const chat = page?.querySelector<HTMLElement>("[data-chat-scroll]");
  const content = chat?.querySelector<HTMLElement>("[data-chat-content]");
  const newest = content ? lastBlock(content) : undefined;
  if (!chat || !content || !newest) return 0;
  const under = parseFloat(getComputedStyle(content).paddingBottom) || 0;
  return newest.getBoundingClientRect().height + under + CONVERSATION_FADE - chat.clientHeight;
}

/**
 * How far down from the conversation's top edge to hide, once it rests, so nothing there is drawn in part: to the bottom of
 * the lowest box that crosses the edge (`boxes`: its text's lines and its painted boxes, a card's ground, an icon), plus
 * a pixel; 0 when nothing crosses it. A box reaching more than `most` below the edge is left to the fade.
 */
export function coverFrom(edge: number, most: number, boxes: { top: number; bottom: number }[]): number {
  let bottom = edge;
  for (const b of boxes) if (b.top < edge - 0.5 && b.bottom > edge + 0.5 && b.bottom - edge <= most) bottom = Math.max(bottom, b.bottom);
  return bottom > edge ? Math.ceil(bottom - edge) + 1 : 0;
}

/** Whether an element draws something of its own a cut would show: a ground, a border, a shadow, a picture. */
function paints(el: Element): boolean {
  if (el.tagName.toLowerCase() === "svg" || el.tagName === "IMG" || el.tagName === "CANVAS" || el.tagName === "VIDEO") return true;
  const s = getComputedStyle(el);
  const ground = s.backgroundColor && s.backgroundColor !== "transparent" && s.backgroundColor !== "rgba(0, 0, 0, 0)";
  return Boolean(ground) || parseFloat(s.borderTopWidth) > 0 || (!!s.boxShadow && s.boxShadow !== "none");
}

/** The laid-out blocks of the chat's content, in order (a wrapper with `display: contents` is looked into). */
function blocks(el: Element, out: HTMLElement[] = []): HTMLElement[] {
  for (const child of Array.from(el.children) as HTMLElement[]) {
    if (getComputedStyle(child).display === "contents") blocks(child, out);
    else out.push(child);
  }
  return out;
}

/** The boxes of the conversation's blocks that cross its top edge: their text's lines and their painted boxes. */
function edgeBoxes(content: HTMLElement, edge: number): { top: number; bottom: number }[] {
  const boxes: { top: number; bottom: number }[] = [];
  for (const block of blocks(content)) {
    const r = block.getBoundingClientRect();
    if (r.top >= edge || r.bottom <= edge) continue;
    for (const el of [block, ...Array.from(block.querySelectorAll("*"))]) if (paints(el)) boxes.push(el.getBoundingClientRect());
    const text = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
    for (let n = text.nextNode(); n; n = text.nextNode()) {
      if (!n.textContent?.trim()) continue;
      const range = document.createRange();
      range.selectNodeContents(n);
      if (typeof range.getClientRects === "function") boxes.push(...Array.from(range.getClientRects()));
    }
  }
  return boxes;
}

/**
 * While the card is drawn, the conversation under it shows nothing drawn in part at its top once it rests: what crosses
 * its top edge is hidden down to the gap under it (`coverFrom`, styles.css `--pinned-cover`), as under the iPhone's card.
 * While it scrolls, the edge only fades.
 */
function useConversationCover(section: RefObject<HTMLElement | null>) {
  useEffect(() => {
    const chat = section.current?.parentElement?.querySelector<HTMLElement>("[data-chat-scroll]");
    const content = chat?.querySelector<HTMLElement>("[data-chat-content]");
    if (!chat || !content) return;
    let timer = 0;
    const cover = () => {
      const edge = chat.getBoundingClientRect().top;
      chat.style.setProperty("--pinned-cover", `${coverFrom(edge, chat.clientHeight / 2, edgeBoxes(content, edge))}px`);
      chat.style.setProperty("--pinned-fade", "0px");
    };
    const later = (ms: number) => {
      window.clearTimeout(timer);
      timer = window.setTimeout(cover, ms);
    };
    const moving = () => {
      chat.style.removeProperty("--pinned-cover");
      chat.style.removeProperty("--pinned-fade");
      later(150);
    };
    later(0);
    chat.addEventListener("scroll", moving, { passive: true });
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(() => later(50));
    sizes?.observe(chat);
    sizes?.observe(content);
    return () => {
      window.clearTimeout(timer);
      chat.removeEventListener("scroll", moving);
      sizes?.disconnect();
      chat.style.removeProperty("--pinned-cover");
      chat.style.removeProperty("--pinned-fade");
    };
  }, [section]);
}

/** Where an element starts inside a box around it (positioned), by layout alone: a transform (a block fading in) never
 *  moves it, and the box's scrolling neither. */
function topIn(el: HTMLElement, box: HTMLElement): number {
  let top = 0;
  for (let at: HTMLElement | null = el; at && at !== box; at = at.offsetParent as HTMLElement | null) top += at.offsetTop;
  return top;
}

/** Where an element ends inside a box around it, by layout alone (`topIn`). */
const bottomIn = (el: HTMLElement, box: HTMLElement) => topIn(el, box) + el.offsetHeight;

/** Where the open body's own scroll may rest (styles.css, `[data-pinned-scroll]`): its start, a section's, a row's. */
const SCROLL_STOPS = `section, [${PINNED_BREAK}]`;

/**
 * The blank room under the open body's end so its scroll can rest there with a whole section or row under the count row:
 * up to the first stop (`starts`) from which the rest of the card fits in `visible`, or none when that would leave more
 * than half of it blank (the end then rests where it falls) or when all of it fits. The iPhone's `pinnedCardScrollStops`.
 */
export function endRoom(full: number, visible: number, starts: number[]): number {
  if (full <= visible + 1) return 0;
  const end = full - visible;
  const fits = starts.filter((s) => s >= end && s - end <= visible / 2);
  return fits.length ? Math.ceil(Math.min(...fits) - end) : 0;
}

/** While open, keeps the body's height at `snappedHeight` of what it holds under its limit: 60% of the window, less what
 *  the conversation under it needs to keep its newest turn whole (`leaveRoom`). Again as the card changes or its renderer
 *  loads (its size), as the conversation's newest turn does, and as the window changes. */
function useSnappedHeight(scroller: RefObject<HTMLDivElement | null>, content: RefObject<HTMLDivElement | null>, open: boolean) {
  useLayoutEffect(() => {
    const el = scroller.current;
    const inner = content.current;
    if (!open || !el || !inner) return;
    const snap = () => {
      el.style.height = "";
      inner.style.paddingBottom = "";
      // without a height of its own the body is as tall as the limit (max-h-[60vh]) lets it be, and the conversation
      // under it has what is left
      const most = leaveRoom(el.clientHeight, conversationLack(el));
      const breaks = Array.from(inner.querySelectorAll<HTMLElement>(`[${PINNED_BREAK}]`), (b) => bottomIn(b, el));
      const height = snappedHeight(el.scrollHeight, most, breaks) ?? (el.scrollHeight > most ? most : undefined);
      if (height !== undefined) el.style.height = `${Math.floor(height)}px`;
      const room = endRoom(el.scrollHeight, el.clientHeight, Array.from(inner.querySelectorAll<HTMLElement>(SCROLL_STOPS), (b) => topIn(b, el)));
      if (room > 0) inner.style.paddingBottom = `${room}px`;
    };
    snap();
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(snap);
    sizes?.observe(inner);
    const chat = el.closest("[data-pinned-card]")?.parentElement?.querySelector("[data-chat-content]");
    if (chat) sizes?.observe(chat);
    window.addEventListener("resize", snap);
    return () => {
      sizes?.disconnect();
      window.removeEventListener("resize", snap);
    };
  }, [scroller, content, open]);
}

export default function PinnedCard({ conversation, card }: { conversation: string; card: AssistantView }) {
  const [open, setOpen] = useState(false);
  // its scroll rests on its stops once a hand scrolls it: not while it opens, as its sections fade up into place
  const [resting, setResting] = useState(false);
  const rest = () => setResting(true);
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const section = useRef<HTMLElement>(null);
  useSnappedHeight(scroller, content, open);
  useConversationCover(section);
  const title = card.view.title || t("chat-pinnedcard.title_fallback");
  const status = pinnedStatus(card.view);
  const counts = pinnedCounts(card.view);
  const panel = `pinned-card-${card.id}`;
  // one button: its name says what it does, the status and each count ("1 Your call"), as the row shows them
  const name = formatList(
    [t(open ? "chat-pinnedcard.collapse" : "chat-pinnedcard.expand", { title }), status, ...counts.map((c) => `${formatNumber(c.count)} ${c.label}`)].filter(Boolean),
    { type: "conjunction", style: "narrow" },
  );
  return (
    <section ref={section} aria-label={title} data-testid="pinned-card" data-pinned-card className="shrink-0 py-2">
      <div className="mx-auto w-full max-w-[880px] px-5 sm:px-8">
        <div className="overflow-hidden rounded-card bg-neutral-bubble">
          <button
            type="button"
            aria-expanded={open}
            aria-controls={open ? panel : undefined}
            aria-label={name}
            data-testid="pinned-card-toggle"
            onClick={() => {
              setOpen((v) => !v);
              setResting(false);
            }}
            className="flex w-full items-center gap-2 py-2.5 pr-3 pl-4 text-left transition-colors hover:bg-hover focus-visible:-outline-offset-2"
          >
            {/* narrow, the counts take what their words need and the title the rest; wide, the counts half the row,
                evenly */}
            <span className="flex min-w-0 flex-1 flex-col">
              <span className="line-clamp-2 text-meta leading-snug font-semibold break-words text-ink">{title}</span>
              {status && <span data-testid="pinned-card-status" className="mt-0.5 truncate text-label text-ink-2 tabular-nums">{status}</span>}
            </span>
            {counts.length > 0 && (
              <span className="flex shrink-0 items-start sm:flex-1">
                {counts.map((c, i) => (
                  <span key={i} data-testid="pinned-card-count" className="flex min-w-11 flex-col items-center px-1.5 sm:flex-1">
                    <span className="text-xl leading-tight font-semibold tabular-nums" style={{ color: pinnedInk(c.color) }}>{formatNumber(c.count)}</span>
                    <span className="max-w-24 truncate text-label text-ink-2">{c.label}</span>
                  </span>
                ))}
              </span>
            )}
            <Icon name="chevron" size={14} stroke={2} className={cx("shrink-0 text-ink-3 transition-transform duration-150", open && "rotate-180")} />
          </button>
          {open && (
            // in the page's flow under the count row: the conversation under the card moves down to leave it room
            <div
              id={panel}
              ref={scroller}
              data-testid="pinned-card-panel"
              data-pinned-scroll={resting || undefined}
              onWheel={rest}
              onTouchStart={rest}
              onPointerDown={rest}
              onKeyDown={rest}
              className="relative max-h-[60vh] overflow-y-auto overscroll-contain scrollbar-thin"
            >
              <div ref={content}>
                <LiveCard conversation={conversation} id={card.id} first={card} pinned />
              </div>
            </div>
          )}
        </div>
      </div>
    </section>
  );
}
