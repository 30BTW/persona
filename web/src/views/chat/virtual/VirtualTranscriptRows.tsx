// Bidirectional deterministic DOM virtualization for the chat transcript. Uses @tanstack/react-virtual for the
// visible range (with our own measured-height cache and pin rules), renders only the rows in range plus pinned rows,
// and positions them absolutely inside a single reserved-height container so the DOM stays bounded while scrolling a
// long conversation down and back up on desktop and touch alike. Offscreen rows are genuinely unmounted: their
// previous measured height (or estimate) reserves their slot through the virtualizer's total size.
import { useRowSwap, type RowSwap } from "./row-swap";
import { useVirtualizer, type Range as VirtualRange, type VirtualItem } from "@tanstack/react-virtual";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type RefObject } from "react";
import { segmentFoldState } from "./fold-state";
import { forgetMeasuredHeight, getMeasuredHeight, heightCacheKey, setMeasuredHeight } from "./height-cache";
import { DEFAULT_VIRTUAL_VIEW as DEFAULT_VIEW, observeViewport, observeOffset } from "./scroll-observer";
import type { SemanticAnchor } from "./anchors";
import { isPinnedRow, observePinChanges } from "./pins";
import type { VirtualTranscriptController, VirtualTranscriptRow } from "./types";
import { exchangeSteps, segmentIdentity, type Segment } from "../../../lib/turns";
import { workBlocks } from "../../../lib/work-groups";
import { estimateTurnToolViews } from "../../../lib/turn-tool-view-estimate";
import { legacyEngineSwitch } from "../../../lib/engine-switch";
import { segmentHeight } from "./estimate";

// Estimates by segment object. Every new `rows` array gives the virtualizer a new item key function, and it then asks
// for every unmeasured row's estimate again: a hub push that only re-renders the chat (a working agent's new last
// line, every couple of seconds) rebuilt the work groups of every exchange of a long chat (#35601). A segment object
// does not change after it is built (ChatView keeps the unchanged ones across updates), so its estimate does not either.
const estimates = [new WeakMap<Segment, number>(), new WeakMap<Segment, number>()];

/** A cheap height estimate for a segment row the virtualizer has not measured yet. It mirrors the main blocks of
 *  SegmentView (bubble, work, reply, dividers) without running any of the heavy child renderers. */
export function estimateSegmentHeight(seg: Segment, collaborationRoles?: boolean): number {
  const known = estimates[collaborationRoles ? 1 : 0]!;
  const cached = known.get(seg);
  if (cached !== undefined) return cached;
  const height = estimateNewSegment(seg, collaborationRoles);
  known.set(seg, height);
  return height;
}

function estimateNewSegment(seg: Segment, collaborationRoles?: boolean): number {
  const own = exchangeSteps(seg);
  const nodes = workBlocks(own, {
    live: false,
    turnStart: seg.user?.ts ?? seg.start,
    streaming: false,
    identity: segmentIdentity(seg),
    interrupted: seg.cut,
    collaborationRoles,
    isOpen: () => false,
  });
  const divided = Boolean(seg.modelChange?.refusal);
  const engineSwitch = collaborationRoles ? seg.engineSwitch : legacyEngineSwitch(seg.engineSwitch);
  const toolViews = estimateTurnToolViews(own);
  return segmentHeight(seg.user, nodes, divided, Boolean(engineSwitch), toolViews.views, {
    notifyViews: toolViews.notifications,
    collaborationRoles,
  });
}

/** The transcript's flex gap (`gap-3.5` = 0.875rem = 14px). */
export const TRANSCRIPT_ROW_GAP = 14;

/** How long a row that lost its content, or has not drawn any yet, may go on without a height before it counts as empty
 *  and gives its place up. A card swapped for one that is still loading has nothing for a moment. */
const EMPTY_ROW_MS = 300;
const UNDRAWN_ROW_MS = 1_000;

/** The slot of a row of this height. An empty row takes the gap after it back too, so the rows around it stand one gap
 *  apart, as if it were not there. */
const slotOf = (height: number) => (height > 0 ? height : -TRANSCRIPT_ROW_GAP);

/** Whether a row without a height still has something on its way: a picture, an opening fold, a part that says it is busy. */
function stillArriving(row: HTMLElement): boolean {
  if (row.querySelector('[aria-busy="true"]')) return true;
  for (const image of row.querySelectorAll("img")) if (!image.complete) return true;
  return row.getAnimations?.({ subtree: true }).some((animation) => animation.playState === "running") ?? false;
}
export interface VirtualRowSizeChange {
  el: HTMLElement;
  index: number;
  lineId?: string;
  was: number;
  now: number;
}

interface Props {
  rows: readonly VirtualTranscriptRow[];
  scroller: HTMLElement | null;
  /** May already be active when the lazy window first mounts. */
  revealLineId?: string;
  getReading?: () => { line: string; contentTop: number } | null;
  controllerRef?: RefObject<VirtualTranscriptController | null>;
  /** Called when a mounted row's height changes from the height its slot had (mount or resize). ChatView turns this
   *  into scroll compensation (`shiftAbove`). */
  onRowSizeChange?: (change: VirtualRowSizeChange) => void;
  /** Whether the text must stay where it is now, with nobody to correct it: a finger scrolls it. An empty row then keeps
   *  its place a while longer. */
  holdRows?: () => boolean;
  /** Writes scrollTop through ChatView's scroll writer when revealing an unmounted line. */
  scrollToOffset?: (top: number) => void;
  /** Shared with what draws the rows before the window, so the scroll outlives the swap. */
  swap?: RowSwap;
  measurements: { sessionKey: string; widthBucket: number; scope?: string; heights?: ReadonlyMap<string, number> };
  /** ChatView's anchors, which go on from where the window, taking over from rows drawn whole, puts the reading line. */
  anchors?: Anchors;
  /** Called after each commit of the window (layout effect, before paint): ChatView refreshes its reading anchor from
   *  the now-current rows rather than from a scroll event's intermediate DOM. */
  onRowsCommitted?: () => void;
  /** Rows of virtual content kept mounted before/after the visible range. */
  overscan?: number;
  className?: string;
}

interface Anchors {
  reading: RefObject<{ line: string; offset: number; contentTop: number; block?: { offset: number } } | null>;
  semantic: RefObject<SemanticAnchor | null>;
}

/** The window put the reading line back at `offset`: that scroll is nobody's movement. What the reader scrolled just
 *  before, with no event yet to tell, is in the offset, and the anchors take it over. */
function carryAnchors({ reading: { current: reading }, semantic: { current: semantic } }: Anchors, line: string, offset: number, top: number) {
  const moved = reading?.line === line ? offset - reading.offset : 0;
  if (semantic) {
    semantic.offset += moved;
    semantic.scrollTop = top;
  }
  if (reading) {
    reading.offset += moved;
    reading.contentTop = reading.offset + top;
    if (reading.block) reading.block.offset += moved;
  }
}

/** Where a row's height is kept: its own at this width, and that it was found empty, which it is at every width. */
function rowHeightKeys(row: VirtualTranscriptRow, { sessionKey, widthBucket, scope }: Props["measurements"]): { height: string; empty: string } {
  const segment = row.segment;
  const parts = {
    sessionKey,
    segmentIdentity: segment?.identity ?? `row:${row.key}`,
    foldState: segment ? segmentFoldState(scope ?? `${sessionKey}:`, segment.seg, segment.identity) : "",
  };
  return { height: heightCacheKey({ ...parts, widthBucket }), empty: heightCacheKey({ ...parts, widthBucket: -1 }) };
}

function itemKeyFor(row: VirtualTranscriptRow | undefined, heightKey: string | undefined): string {
  return row ? `${row.key}\u001f${heightKey}` : "row";
}

export function VirtualTranscriptRows({
  rows,
  scroller,
  controllerRef,
  revealLineId,
  getReading,
  onRowSizeChange,
  holdRows,
  scrollToOffset,
  swap,
  measurements,
  anchors,
  onRowsCommitted,
  overscan = 2,
  className,
}: Props) {
  // A Suspense preview can replace the reading anchor while this module loads. Read the
  // latest content coordinate at handoff, including scroll events since the parent rendered.
  const [transfer] = useState(() => {
    const reading = getReading?.();
    if (!reading || !scroller) return null;
    const top = scroller.scrollTop;
    return { line: reading.line, offset: reading.contentTop - top, top, active: true };
  });
  useRowSwap(scroller, swap);
  const rowsRef = useRef(rows);
  rowsRef.current = rows;
  const scrollerRef = useRef(scroller);
  scrollerRef.current = scroller;
  const onSizeRef = useRef(onRowSizeChange);
  onSizeRef.current = onRowSizeChange;
  const holdRef = useRef(holdRows);
  holdRef.current = holdRows;
  const scrollToRef = useRef(scrollToOffset);
  scrollToRef.current = scrollToOffset;
  // Resolve keys once per row list. A fold can change locally before the next parent render,
  // so a resize must read its live fold state again before saving the new measurement.
  const { keys, emptyKeys } = useMemo(() => {
    const both = rows.map((row) => rowHeightKeys(row, measurements));
    return { keys: both.map((key) => key.height), emptyKeys: both.map((key) => key.empty) };
  }, [rows, measurements]);
  const keysRef = useRef(keys);
  keysRef.current = keys;
  const emptyKeysRef = useRef(emptyKeys);
  emptyKeysRef.current = emptyKeys;
  const measurementRef = useRef(measurements);
  measurementRef.current = measurements;
  const [preview] = useState(() => new Map(measurements.heights));
  const onCommitRef = useRef(onRowsCommitted);
  onCommitRef.current = onRowsCommitted;

  const containerRef = useRef<HTMLDivElement>(null);
  const elementsRef = useRef(new Map<number, HTMLElement>());
  const explicitPinsRef = useRef(new Set<string>());
  const pinCountsRef = useRef(new Map<string, number>());
  const [pinVersion, setPinVersion] = useState(0);
  const lastHeightRef = useRef(new WeakMap<Element, number>());
  const measuredKeyRef = useRef(new WeakMap<Element, string>());
  const emptyRowsRef = useRef(new WeakSet<Element>());
  const emptyTimersRef = useRef(new Map<Element, ReturnType<typeof setTimeout>>());
  const observerRef = useRef<ResizeObserver | null>(null);
  const [scrollMargin, setScrollMargin] = useState(0);
  const virtualizerRef = useRef<ReturnType<typeof useVirtualizer<HTMLElement, HTMLDivElement>> | null>(null);

  const lineIndex = useMemo(() => {
    const map = new Map<string, number>();
    rows.forEach((row, index) => {
      if (row.lineId) map.set(row.lineId, index);
      if (row.members) for (const member of row.members) map.set(member.id, index);
    });
    return map;
  }, [rows]);
  const committedLines = useRef(lineIndex);
  const lineIndexRef = useRef(lineIndex);
  lineIndexRef.current = lineIndex;
  const mountedLine = (lineId: string): HTMLElement | undefined => {
    const index = lineIndexRef.current.get(lineId);
    if (index === undefined) return undefined;
    const el = elementsRef.current.get(index);
    return el?.isConnected ? el : undefined;
  };

  // Re-evaluate pins on selection/focus/menu/form changes outside React's render.
  useEffect(() => {
    const root = containerRef.current?.closest("[data-chat-scroll]") ?? containerRef.current ?? document;
    return observePinChanges(root, () => setPinVersion((n) => n + 1));
  }, []);

  // Rows that must stay mounted even when their estimated range moves away.
  const rowIndexes = useMemo(() => new Map(rows.map((row, i) => [row.key, i])), [rows]);
  const rowIndexesRef = useRef(rowIndexes);
  rowIndexesRef.current = rowIndexes;
  const pinnedIndexes = useMemo(() => {
    const set = new Set<number>();
    rows.forEach((row, index) => {
      if (row.segment?.live || row.members?.some((member) => member.live)) set.add(index);
    });
    // Independent pins can share one slot. Resolve them against the current grouping after every prepend.
    const include = (id: string) => {
      const index = lineIndex.get(id) ?? rowIndexes.get(id);
      if (index !== undefined) set.add(index);
    };
    if (revealLineId) include(revealLineId);
    explicitPinsRef.current.forEach(include);
    return set;
  }, [rows, pinVersion, lineIndex, rowIndexes, revealLineId]);

  const extractRange = useCallback((range: VirtualRange) => {
    // Empty rows do not count: past them there are as many to scroll to as ever.
    const reach = (from: number, step: 1 | -1) => {
      let at = from;
      for (let left = range.overscan; left > 0 && at + step >= 0 && at + step < range.count; ) {
        at += step;
        if (!((virtualizerRef.current?.measurementsCache[at]?.size ?? 0) < 0)) left--;
      }
      return at;
    };
    const start = reach(range.startIndex, -1);
    const end = reach(range.endIndex, 1);
    const out = new Set(pinnedIndexes);
    for (let i = start; i <= end; i++) out.add(i);
    // Read the mounted nodes at eviction time. A focus or selection change can precede its event,
    // and a prepend can move a pinned node to a different index in this very commit.
    for (const el of elementsRef.current.values()) {
      const index = rowIndexes.get(el.dataset.virtualKey!);
      if (index !== undefined && !out.has(index) && el.isConnected && isPinnedRow(el)) out.add(index);
    }
    return [...out].sort((a, b) => a - b);
  }, [pinnedIndexes, rowIndexes]);

  // The estimate a row was first here with. It stands until the row is measured: were it to change for a row nobody has
  // seen yet (a card that is known to draw nothing only later), the text below would move with nothing to put it back.
  const estimatesRef = useRef(new Map<string, number>());
  const firstEstimate = useCallback(({ key, estimate = 40 }: VirtualTranscriptRow) => {
    const first = estimatesRef.current.get(key);
    if (first === undefined) estimatesRef.current.set(key, estimate);
    return first ?? estimate;
  }, []);

  const estimateSize = useCallback((index: number) => {
    const row = rowsRef.current[index];
    if (!row) return 0;
    // What it has now, while the chat was drawn whole; then that it draws nothing, known or found, which wins over an
    // older height here.
    if (!preview.has(row.key) && !row.segment && firstEstimate(row) === 0) return slotOf(0);
    const cached = preview.get(row.key) ?? getMeasuredHeight(emptyKeysRef.current[index]!) ?? getMeasuredHeight(keysRef.current[index]!);
    if (cached !== undefined) return slotOf(cached);
    if (row.segment) {
      // Short chats and measured rows never need to rebuild a segment's work groups for an estimate.
      return Math.max(1, row.estimate ?? estimateSegmentHeight(row.segment.seg, row.segment.collaborationRoles));
    }
    return Math.max(1, firstEstimate(row));
  }, [preview, firstEstimate]);

  const getItemKey = useCallback((index: number) => itemKeyFor(rows[index], keys[index]), [rows, keys]);

  const refreshOffset = useRef<(() => void) | undefined>(undefined);
  const trackOffset = useCallback((instance: Parameters<typeof observeOffset>[0], cb: Parameters<typeof observeOffset>[1]) =>
    observeOffset(instance, cb, (read) => { refreshOffset.current = read; }), []);
  const virtualizer = useVirtualizer<HTMLElement, HTMLDivElement>({
    count: rows.length,
    getScrollElement: () => scrollerRef.current,
    estimateSize,
    getItemKey,
    overscan,
    gap: TRANSCRIPT_ROW_GAP,
    scrollMargin,
    rangeExtractor: extractRange,
    observeElementRect: observeViewport as never,
    observeElementOffset: trackOffset,
    initialRect: DEFAULT_VIEW,
    initialOffset: () => scrollerRef.current?.scrollTop ?? 0,
    useFlushSync: false,
  });
  // ChatView owns scroll anchoring (readingAnchor / landing / shiftAbove); the virtualizer must not write scrollTop
  // behind its back.
  virtualizer.shouldAdjustScrollPositionOnItemSizeChange = () => false;
  virtualizerRef.current = virtualizer;

  // Measure the list's offset inside the scroll content (for range math) without writing layout in render.
  useLayoutEffect(() => {
    const container = containerRef.current;
    const sc = scrollerRef.current;
    if (!container || !sc) return;
    const measure = () => {
      const cr = container.getBoundingClientRect();
      // jsdom has zero layout: keep the offset at 0 rather than folding scrollTop into it.
      if (cr.width === 0 && cr.height === 0) return;
      const sr = sc.getBoundingClientRect();
      const next = cr.top - sr.top + sc.scrollTop;
      if (!Number.isFinite(next)) return;
      setScrollMargin((prev) => (Math.abs(prev - next) >= 0.5 ? next : prev));
    };
    measure();
    const win = container.ownerDocument?.defaultView;
    if (win && typeof win.ResizeObserver !== "undefined") {
      const ro = new win.ResizeObserver(measure);
      const content = container.parentElement;
      if (content) ro.observe(content);
      ro.observe(sc);
      return () => ro.disconnect();
    }
    return undefined;
  }, [scroller, rows.length]);

  const applyRowHeight = useCallback((index: number, el: HTMLElement, height: number, key: string, report = true) => {
    const row = rowsRef.current[index];
    const slot = slotOf(height);
    const previousSlot = lastHeightRef.current.get(el);
    lastHeightRef.current.set(el, slot);
    measuredKeyRef.current.set(el, key);
    if (row) {
      const keep = rowHeightKeys(row, measurementRef.current);
      setMeasuredHeight(keep.height, height);
      if (height > 0) forgetMeasuredHeight(keep.empty);
      else setMeasuredHeight(keep.empty, 0);
      if (height > 0 && estimatesRef.current.get(row.key) === 0) estimatesRef.current.set(row.key, height); // it draws something after all
    }
    let was: number | undefined;
    if (previousSlot === undefined) {
      // First measurement after a mount: compare with the slot size the virtualizer reserved for this row.
      const current = virtualizerRef.current;
      if (current) current.getTotalSize();
      was = current?.measurementsCache[index]?.size;
      if (was !== undefined && Math.abs(was - slot) < 0.5) was = undefined;
    } else if (Math.abs(previousSlot - slot) >= 0.5) {
      was = previousSlot;
    }
    // Update the virtualizer's slot cache first: ChatView's compensation reads unmounted rows' offsets
    // (`offsetOfLine`) for semantic anchors, and those must already include this row's new height. The virtualizer
    // reserves the new size while ChatView alone compensates for the change.
    virtualizerRef.current?.resizeItem(index, slot);
    if (report && was !== undefined && !transfer?.active) onSizeRef.current?.({ el, index, lineId: row?.lineId, was, now: slot });
  }, [transfer]);

  /** Takes a mounted row's size. One without a height gives up its place only when it stays so: a card that closed, not
   *  one still loading. A row without a width either is not laid out (a hidden chat) and says nothing. */
  const noteRowSize = useCallback((index: number, el: HTMLElement, size: { width: number; height: number }, key: string, report = true) => {
    if (size.height > 0 && Number.isFinite(size.height)) {
      emptyRowsRef.current.delete(el);
      clearTimeout(emptyTimersRef.current.get(el));
      emptyTimersRef.current.delete(el);
      applyRowHeight(index, el, size.height, key, report);
      return;
    }
    if (size.height !== 0 || !(size.width > 0)) return;
    if (emptyRowsRef.current.has(el)) {
      // still empty at another width or fold
      if (measuredKeyRef.current.get(el) !== key) applyRowHeight(index, el, 0, key, report);
      return;
    }
    if (emptyTimersRef.current.has(el)) return;
    const wait = lastHeightRef.current.has(el) ? EMPTY_ROW_MS : UNDRAWN_ROW_MS;
    const settle = () => {
      emptyTimersRef.current.delete(el);
      const now = el.isConnected ? el.getBoundingClientRect() : undefined;
      if (!now || now.height > 0 || now.width === 0) return;
      if (stillArriving(el) || holdRef.current?.()) {
        emptyTimersRef.current.set(el, setTimeout(settle, wait));
        return;
      }
      for (const [at, node] of elementsRef.current) {
        if (node !== el) continue;
        emptyRowsRef.current.add(el);
        applyRowHeight(at, el, 0, itemKeyFor(rowsRef.current[at], keysRef.current[at]));
        return;
      }
    };
    emptyTimersRef.current.set(el, setTimeout(settle, wait));
  }, [applyRowHeight]);

  const observeElement = useCallback((index: number, el: HTMLElement | null) => {
    const win = typeof window !== "undefined" ? window : undefined;
    if (!observerRef.current && win && typeof win.ResizeObserver !== "undefined") {
      observerRef.current = new win.ResizeObserver((entries) => {
        for (const entry of entries) {
          const target = entry.target as HTMLElement;
          for (const [i, node] of elementsRef.current) {
            if (node !== target) continue;
            const key = itemKeyFor(rowsRef.current[i], keysRef.current[i]);
            const box = entry.borderBoxSize?.[0];
            const rect = box ? undefined : entry.contentRect ?? target.getBoundingClientRect();
            noteRowSize(i, target, { width: box?.inlineSize ?? rect!.width, height: box?.blockSize ?? rect!.height }, key);
            break;
          }
        }
      });
    }
    if (el) {
      elementsRef.current.set(index, el);
      const key = itemKeyFor(rowsRef.current[index], keysRef.current[index]);
      observerRef.current?.observe(el);
      // Initial/baseline measurement runs in the layout effect below, after this commit.
      if (lastHeightRef.current.has(el) && measuredKeyRef.current.get(el) !== key) lastHeightRef.current.delete(el);
    } else {
      const old = elementsRef.current.get(index);
      if (old) observerRef.current?.unobserve(old);
      elementsRef.current.delete(index);
    }
  }, [noteRowSize]);

  // Imperative bridge for ChatView navigation/reveal/anchor code.
  const controller = useMemo<VirtualTranscriptController>(() => {
    const pin = (lineId: string) => {
      const next = (pinCountsRef.current.get(lineId) ?? 0) + 1;
      pinCountsRef.current.set(lineId, next);
      if (next !== 1) return;
      explicitPinsRef.current.add(lineId);
      setPinVersion((n) => n + 1);
    };
    const unpin = (lineId: string) => {
      const count = pinCountsRef.current.get(lineId);
      if (!count) return;
      if (count > 1) {
        pinCountsRef.current.set(lineId, count - 1);
        return;
      }
      pinCountsRef.current.delete(lineId);
      explicitPinsRef.current.delete(lineId);
      setPinVersion((n) => n + 1);
    };
    const reveal = (lineId: string, opts?: { center?: boolean }) => {
      pin(lineId);
      const mounted = mountedLine(lineId);
      if (mounted) return true;
      const sc = scrollerRef.current;
      const index = lineIndexRef.current.get(lineId);
      const v = virtualizerRef.current;
      if (!sc || index === undefined || !v) return false;
      v.getTotalSize();
      const item = v.measurementsCache[index];
      if (!item) return false;
      const view = sc.clientHeight || DEFAULT_VIEW.height;
      const top = Math.max(0, item.start - (opts?.center ? Math.max(0, view / 2 - item.size / 2) : 0));
      if (scrollToRef.current) scrollToRef.current(top);
      else sc.scrollTop = top;
      return false;
    };
    return {
      indexOfLine: (lineId) => lineIndexRef.current.get(lineId),
      offsetOfLine: (lineId) => {
        const index = lineIndexRef.current.get(lineId);
        if (index === undefined) return undefined;
        const v = virtualizerRef.current;
        if (!v) return undefined;
        v.getTotalSize();
        return v.measurementsCache[index]?.start;
      },
      rangeOfKey: (rowKey) => {
        const index = rowIndexesRef.current.get(rowKey);
        if (index === undefined) return undefined;
        const v = virtualizerRef.current;
        if (!v) return undefined;
        v.getTotalSize();
        const item = v.measurementsCache[index];
        return item ? { start: item.start, end: item.end } : undefined;
      },
      pinLine: pin,
      unpinLine: unpin,
      revealLine: reveal,
      isMounted: (lineId) => Boolean(mountedLine(lineId)),
      mountedElement: mountedLine,
    };
  }, []);
  useLayoutEffect(() => {
    if (!controllerRef) return;
    controllerRef.current = controller;
    return () => { controllerRef.current = null; };
  }, [controller, controllerRef]);

  // Initial measurement for newly mounted rows and after cache keys change (width bucket / fold state).
  useLayoutEffect(() => {
    // Observe order is retained across renders; elementsRef holds the current DOM nodes.
    const containers = containerRef.current;
    if (!containers) return;
    // Seed once, before mounted measurements supersede the preview. Never carry a preview
    // estimate to another session, width or fold state.
    if (preview.size) {
      rows.forEach((row, index) => {
        const height = preview.get(row.key);
        if (height === undefined) return;
        setMeasuredHeight(keys[index]!, height);
        forgetMeasuredHeight(emptyKeys[index]!);
      });
      preview.clear();
    }
    // Refresh ChatView's reading anchor from this commit's rows before measurements below move the slots: the DOM and
    // the virtualizer cache agree at this point (the rows were rendered from these measurements).
    // A prepend moves the old viewport off the mounted range. Preserve its anchor until
    // ChatView's layout effect places it from the newly measured slots in one write.
    const previous = committedLines.current;
    committedLines.current = lineIndex;
    const reading = getReading?.();
    const shifted = reading && previous.has(reading.line) && previous.get(reading.line) !== lineIndex.get(reading.line);
    if (!shifted && !transfer?.active) onCommitRef.current?.();
    for (const [index, el] of elementsRef.current) {
      if (!el.isConnected) continue;
      const key = itemKeyFor(rowsRef.current[index], keysRef.current[index]);
      if (measuredKeyRef.current.get(el) === key) continue;
      noteRowSize(index, el, el.getBoundingClientRect(), key, !shifted);
    }
    if (transfer?.active && scroller) {
      const slot = controller.offsetOfLine(transfer.line);
      if (slot !== undefined) {
        transfer.offset -= scroller.scrollTop - transfer.top;
        scrollToRef.current?.(slot - transfer.offset);
        transfer.top = scroller.scrollTop;
        if (anchors) carryAnchors(anchors, transfer.line, transfer.offset, transfer.top);
      }
      onCommitRef.current?.();
    }
    // A compensated scroll can precede or coalesce with the browser event.
    refreshOffset.current?.();
  });

  useLayoutEffect(() => {
    if (!transfer || !scroller) return;
    const done = () => { transfer.active = false; };
    const frame = requestAnimationFrame(() => {
      done();
      onCommitRef.current?.();
    });
    scroller.addEventListener("touchstart", done, { passive: true });
    return () => {
      cancelAnimationFrame(frame);
      scroller.removeEventListener("touchstart", done);
    };
  }, [transfer, scroller]);

  useEffect(() => () => {
    observerRef.current?.disconnect();
    observerRef.current = null;
    elementsRef.current.clear();
    for (const timer of emptyTimersRef.current.values()) clearTimeout(timer);
    emptyTimersRef.current.clear();
  }, []);

  if (!rows.length) return null;
  const items = virtualizer.getVirtualItems();
  const totalHeight = virtualizer.getTotalSize();

  return (
    <div
      ref={containerRef}
      data-virtual-transcript=""
      data-virtual-count={rows.length}
      data-virtual-mounted={items.length}
      className={className}
      // No transition, here and on the rows: with reduced motion styles.css gives everything one of 1 ms, and a new height
      // or place would count only from the next frame. A scroll written in this commit would be cut at the old end.
      style={{ position: "relative", height: totalHeight, transition: "none" }}
    >
      {items.map((item: VirtualItem) => {
        const row = rows[item.index];
        if (!row) return null;
        return (
          <div
            key={row.key}
            ref={(el) => observeElement(item.index, el)}
            data-virtual-row=""
            data-virtual-index={item.index}
            data-virtual-key={row.key}
            data-line={row.lineId}
            data-segment-identity={row.segment?.identity}
            // placed by `top`, not a transform: a code block's sticky title bar works from where the row is laid out, and a
            // translated row is laid out at the list's top, so the bar would count as scrolled past and cover the code (#35341)
            style={{ position: "absolute", top: item.start - scrollMargin, left: 0, right: 0, transition: "none" }}
          >
            {row.node}
          </div>
        );
      })}
    </div>
  );
}
