// Block-level virtualization for one oversized Markdown reply. The top-level blocks come from stream/chunks.ts
// (longMarkdownBlocks); only blocks near the viewport are mounted, pinned blocks (selection, focus, open menu/form,
// search hit) never unmount, and measured heights keep the reply's total height stable as blocks recycle.
import { useVirtualizer, type Range as VirtualRange } from "@tanstack/react-virtual";
import { useCallback, useEffect, useLayoutEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { getBlockHeight, setBlockHeight } from "./block-cache";
import { blockCacheKey } from "./block-cache";
import { isPinnedRow, observePinChanges } from "./pins";
import { DEFAULT_VIRTUAL_VIEW, observeOffset, observeViewport } from "./scroll-observer";
import { useWidthBucket } from "./useWidthBucket";

export interface VirtualBlock {
  key: string;
  start: number;
  estimate: number;
}

interface Props {
  sessionKey: string;
  segmentIdentity: string;
  foldState?: string;
  blocks: readonly VirtualBlock[];
  renderBlock: (index: number) => ReactNode;
  className?: string;
  style?: CSSProperties;
  /** Vertical space between top-level blocks (replaces the collapsed margins of a monolithic prose container). */
  gap?: number;
  overscan?: number;
}

const BLOCK_GAP = 12;

export function VirtualBlockList({
  sessionKey,
  segmentIdentity,
  foldState = "",
  blocks,
  renderBlock,
  className,
  style,
  gap = BLOCK_GAP,
  overscan = 1,
}: Props) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const [env, setEnv] = useState<{ scroller: HTMLElement | null; ready: boolean }>({ scroller: null, ready: false });
  const [pinVersion, setPinVersion] = useState(0);
  const [scrollMargin, setScrollMargin] = useState(0);
  const elementsRef = useRef(new Map<number, HTMLDivElement>());
  const elIndexRef = useRef(new WeakMap<Element, number>());
  const blockRefCallbacksRef = useRef(new Map<number, (el: HTMLDivElement | null) => void>());
  const lastHeightRef = useRef(new WeakMap<Element, { key: string; height: number }>());
  const observerRef = useRef<ResizeObserver | null>(null);
  const virtualizerRef = useRef<ReturnType<typeof useVirtualizer<HTMLElement, HTMLDivElement>> | null>(null);
  const scrollerRef = useRef<HTMLElement | null>(null);
  scrollerRef.current = env.scroller;
  const blocksRef = useRef(blocks);
  blocksRef.current = blocks;

  const attach = useCallback((el: HTMLDivElement | null) => {
    containerRef.current = el;
    if (!el) return;
    const sc = el.closest?.<HTMLElement>("[data-chat-scroll]") ?? null;
    setEnv((prev) => (prev.ready && prev.scroller === sc ? prev : { scroller: sc, ready: true }));
  }, []);
  const scroller = env.scroller;
  const widthBucketNow = useWidthBucket(scroller);
  const bucket = widthBucketNow || 16;

  // Re-evaluate pin state on selection/focus/menu changes.
  useEffect(() => {
    if (!env.ready) return;
    const root = scroller ?? containerRef.current ?? document;
    return observePinChanges(root, () => setPinVersion((n) => n + 1));
  }, [scroller, env.ready]);

  const cacheKeyFor = useCallback((index: number) => {
    const block = blocksRef.current[index];
    if (!block) return "";
    return blockCacheKey({ sessionKey, segmentIdentity, blockStart: block.start, widthBucket: bucket, foldState });
  }, [sessionKey, segmentIdentity, bucket, foldState]);

  const extractRange = useCallback((range: VirtualRange) => {
    const start = Math.max(range.startIndex - range.overscan, 0);
    const end = Math.min(range.endIndex + range.overscan, range.count - 1);
    const out = new Set<number>();
    for (let i = start; i <= end; i++) out.add(i);
    for (const [i, el] of elementsRef.current) {
      if ((i < start || i > end) && i < range.count && el.isConnected && isPinnedRow(el)) out.add(i);
    }
    return [...out].sort((a, b) => a - b);
    // Recompute even at the same offset when a selection or overlay closes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pinVersion]);

  const keyAt = useCallback((index: number) => cacheKeyFor(index), [cacheKeyFor]);

  const virtualizer = useVirtualizer<HTMLElement, HTMLDivElement>({
    count: blocks.length,
    getScrollElement: () => scrollerRef.current,
    estimateSize: (index) => {
      const key = keyAt(index);
      const cached = key ? getBlockHeight(key) : undefined;
      return cached ?? Math.max(1, blocksRef.current[index]?.estimate ?? 48);
    },
    getItemKey: (index) => `${blocksRef.current[index]?.key ?? index}\u001f${keyAt(index)}`,
    overscan,
    gap,
    scrollMargin,
    rangeExtractor: extractRange,
    observeElementRect: observeViewport as never,
    observeElementOffset: observeOffset as never,
    initialRect: DEFAULT_VIRTUAL_VIEW,
    initialOffset: () => scrollerRef.current?.scrollTop ?? 0,
    useFlushSync: false,
    enabled: env.ready && scroller !== null,
  });
  virtualizer.shouldAdjustScrollPositionOnItemSizeChange = () => false;
  virtualizerRef.current = virtualizer;

  const applyHeight = useCallback((index: number, el: HTMLElement, height: number) => {
    if (!(height > 0) || !Number.isFinite(height)) return;
    const rounded = Math.round(height * 2) / 2;
    const previous = lastHeightRef.current.get(el);
    const key = keyAt(index);
    if (previous?.key === key && Math.abs(previous.height - rounded) < 0.5) return;
    lastHeightRef.current.set(el, { key, height: rounded });
    if (key) setBlockHeight(key, rounded);
    virtualizerRef.current?.resizeItem(index, rounded);
  }, [keyAt]);

  const applyRef = useRef(applyHeight);
  applyRef.current = applyHeight;
  const observeBlock = useCallback((index: number, el: HTMLDivElement | null) => {
    const win = typeof window !== "undefined" ? window : undefined;
    if (!observerRef.current && win && typeof win.ResizeObserver !== "undefined") {
      observerRef.current = new win.ResizeObserver((entries) => {
        for (const entry of entries) {
          const target = entry.target as HTMLElement;
          const i = elIndexRef.current.get(target);
          if (i === undefined || elementsRef.current.get(i) !== target) continue;
          const height = entry.borderBoxSize?.[0]?.blockSize ?? entry.contentRect?.height ?? target.getBoundingClientRect().height;
          applyRef.current(i, target, height);
        }
      });
    }
    const old = elementsRef.current.get(index);
    if (el) {
      if (old && old !== el) {
        observerRef.current?.unobserve(old);
        elIndexRef.current.delete(old);
      }
      elementsRef.current.set(index, el);
      elIndexRef.current.set(el, index);
      if (old !== el) observerRef.current?.observe(el);
    } else {
      if (old) {
        observerRef.current?.unobserve(old);
        elIndexRef.current.delete(old);
      }
      elementsRef.current.delete(index);
      if (index >= blocksRef.current.length) blockRefCallbacksRef.current.delete(index);
    }
  }, []);

  const blockRefFor = useCallback((index: number) => {
    let cb = blockRefCallbacksRef.current.get(index);
    if (!cb) {
      cb = (el: HTMLDivElement | null) => observeBlock(index, el);
      blockRefCallbacksRef.current.set(index, cb);
    }
    return cb;
  }, [observeBlock]);

  const measureScrollMargin = useCallback(() => {
    if (!env.ready || !scroller) return;
    const c = containerRef.current;
    if (!c) return;
    const cr = c.getBoundingClientRect();
    if (cr.width === 0 && cr.height === 0) return;
    const sr = scroller.getBoundingClientRect();
    const next = cr.top - sr.top + scroller.scrollTop;
    if (Number.isFinite(next)) setScrollMargin((prev) => (Math.abs(prev - next) >= 0.5 ? next : prev));
  }, [env.ready, scroller]);

  // Observe layout changes around the list before first paint so header/sibling growth updates scrollMargin synchronously.
  useLayoutEffect(() => {
    if (!env.ready || !scroller) return;
    const container = containerRef.current;
    const content = container?.parentElement;
    const win = container?.ownerDocument?.defaultView;
    if (!content || !win || typeof win.ResizeObserver === "undefined") return;
    const ro = new win.ResizeObserver(measureScrollMargin);
    const targets = new Set<Element>([content, scroller]);
    const chatContent = container.closest?.<HTMLElement>("[data-chat-content]");
    if (chatContent) targets.add(chatContent);
    if (scroller.firstElementChild) targets.add(scroller.firstElementChild);
    for (const target of targets) ro.observe(target);
    measureScrollMargin();
    return () => ro.disconnect();
  }, [env.ready, scroller, measureScrollMargin]);

  // Synchronously calibrate scrollMargin and re-measure the few currently mounted viewport blocks on commit so
  // synchronous content height changes (e.g. Markdown finishing, a fold opening or closing, sibling banners) update before paint
  // without 1-frame clipping; measureScrollMargin and applyHeight skip state/virtualizer updates when unchanged.
  useLayoutEffect(() => {
    if (!env.ready || !scroller) return;
    measureScrollMargin();
    for (const [index, el] of elementsRef.current) {
      if (!el.isConnected) continue;
      const height = el.getBoundingClientRect().height;
      if (height > 0) applyHeight(index, el, height);
    }
  });

  useEffect(() => () => {
    observerRef.current?.disconnect();
    observerRef.current = null;
    elementsRef.current.clear();
    blockRefCallbacksRef.current.clear();
  }, []);

  if (!env.ready && typeof document === "undefined") {
    // Server/static rendering has no layout: draw every block once, in flow.
    return (
      <div ref={attach} data-virtual-blocks="" className={className} style={style}>
        {blocks.map((block, index) => (
          <div key={block.key} data-vblock="" data-vblock-start={block.start} data-vblock-index={index}>
            {renderBlock(index)}
          </div>
        ))}
      </div>
    );
  }
  if (!env.ready) {
    return (
      <div ref={attach} data-virtual-blocks="" className={className} style={{ ...style, height: Math.max(0, blocks.reduce((n, b) => n + b.estimate, 0) + gap * Math.max(0, blocks.length - 1)) }} />
    );
  }

  if (!scroller) {
    // No chat scroll container (a standalone render/test): draw the blocks in normal flow.
    return (
      <div ref={attach} data-virtual-blocks="" className={className} style={style}>
        {blocks.map((block, index) => (
          <div key={block.key} data-vblock="" data-vblock-start={block.start} data-vblock-index={index}>
            {renderBlock(index)}
          </div>
        ))}
      </div>
    );
  }

  const items = virtualizer.getVirtualItems();
  const totalHeight = virtualizer.getTotalSize();
  return (
    <div
      ref={attach}
      data-virtual-blocks=""
      className={className}
      // no transition, as in VirtualTranscriptRows: a new height or place counts in the commit that sets it
      style={{ ...style, position: "relative", height: totalHeight, transition: "none" }}
    >
      {items.map((item) => {
        const block = blocks[item.index];
        if (!block) return null;
        return (
          <div
            key={block.key}
            ref={blockRefFor(item.index)}
            data-vblock=""
            data-vblock-index={item.index}
            data-vblock-start={block.start}
            // placed by `top`, not a transform: a code block's sticky title bar works from where the row is laid out, and a
            // translated row is laid out at the list's top, so the bar would count as scrolled past and cover the code (#35341)
            style={{ position: "absolute", top: item.start - scrollMargin, left: 0, right: 0, transition: "none" }}
          >
            {renderBlock(item.index)}
          </div>
        );
      })}
    </div>
  );
}
