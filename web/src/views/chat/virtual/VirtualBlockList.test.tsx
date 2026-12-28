// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { forgetBlockHeights } from "./block-cache";
import { VirtualBlockList, type VirtualBlock } from "./VirtualBlockList";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let scroller: HTMLDivElement;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  forgetBlockHeights();
  scroller = document.createElement("div");
  scroller.setAttribute("data-chat-scroll", "");
  Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 500 });
  Object.defineProperty(scroller, "clientWidth", { configurable: true, value: 800 });
  Object.defineProperty(scroller, "scrollTop", { configurable: true, writable: true, value: 0 });
  host = document.createElement("div");
  scroller.append(host);
  document.body.append(scroller);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  scroller.remove();
  document.body.innerHTML = "";
  window.getSelection()?.removeAllRanges();
});

const settle = () => act(async () => {
  await new Promise((resolve) => requestAnimationFrame(() => resolve(undefined)));
  await new Promise((resolve) => setTimeout(resolve, 0));
});

function blocks(count = 24): VirtualBlock[] {
  return Array.from({ length: count }, (_, index) => ({ key: `b${index}`, start: index * 100, estimate: 80 }));
}

async function draw(list = blocks(), renderBlock: (index: number) => ReactNode = (index) => <p data-block-text>block {index}</p>) {
  await act(async () => root.render(
    <VirtualBlockList sessionKey="mac/s1" segmentIdentity="seg1" blocks={list} renderBlock={renderBlock} />,
  ));
  await settle();
}

const mountedBlocks = () => [...host.querySelectorAll<HTMLElement>("[data-vblock]")].map((el) => Number(el.dataset.vblockIndex));

describe("oversized reply block virtualization", () => {
  it("mounts only blocks near the viewport and recycles them in both scroll directions", async () => {
    await draw();
    const first = mountedBlocks();
    expect(first.length).toBeGreaterThan(0);
    expect(first.length).toBeLessThan(24);
    expect(first).toContain(0);

    scroller.scrollTop = 1_600;
    await act(async () => scroller.dispatchEvent(new Event("scroll")));
    await settle();
    const later = mountedBlocks();
    expect(later.some((index) => index > 10)).toBe(true);
    expect(later).not.toContain(0);

    scroller.scrollTop = 0;
    await act(async () => scroller.dispatchEvent(new Event("scroll")));
    await settle();
    expect(mountedBlocks()).toContain(0);
  });

  it("pins a block with an active selection or focused control", async () => {
    await draw();
    const text = host.querySelector<HTMLElement>('[data-vblock-index="0"] [data-block-text]')!;
    const range = document.createRange();
    range.selectNodeContents(text);
    const selection = window.getSelection()!;
    selection.removeAllRanges();
    selection.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
    await settle();

    scroller.scrollTop = 1_600;
    await act(async () => scroller.dispatchEvent(new Event("scroll")));
    await settle();
    expect(mountedBlocks()).toContain(0);

    selection.removeAllRanges();
    document.dispatchEvent(new Event("selectionchange"));
    await settle();
    await act(async () => scroller.dispatchEvent(new Event("scroll")));
    await settle();
    expect(mountedBlocks()).not.toContain(0);
  });

  it("keeps ResizeObserver subscriptions stable across re-renders and ignores unchanged heights", async () => {
    const observed = new Map<Element, number>();
    const unobserved = new Map<Element, number>();
    let cb: ResizeObserverCallback | null = null;
    const OrigRO = globalThis.ResizeObserver;
    class SpyResizeObserver {
      constructor(callback: ResizeObserverCallback) { cb = callback; }
      observe(el: Element) { observed.set(el, (observed.get(el) ?? 0) + 1); }
      unobserve(el: Element) { unobserved.set(el, (unobserved.get(el) ?? 0) + 1); }
      disconnect() {}
    }
    (globalThis as { ResizeObserver: unknown }).ResizeObserver = SpyResizeObserver;
    try {
      const list = blocks(10);
      await draw(list);
      const b0 = host.querySelector<HTMLElement>('[data-vblock-index="0"]')!;
      expect(b0).toBeTruthy();
      const obsBefore = observed.get(b0) ?? 0;
      const unobsBefore = unobserved.get(b0) ?? 0;
      expect(obsBefore).toBe(1);

      // Re-render with a new renderBlock closure and same blocks: ref must stay stable (no unobserve/re-observe churn)
      let renderCount = 0;
      await draw(list, (index) => { renderCount++; return <p data-block-text>block {index} v2</p>; });
      expect(observed.get(b0)).toBe(obsBefore);
      expect(unobserved.get(b0) ?? 0).toBe(unobsBefore);

      // Simulate ResizeObserver reporting the exact same height twice: unchanged height must not cause extra renders
      Object.defineProperty(b0, "getBoundingClientRect", { configurable: true, value: () => ({ height: 120, top: 0, bottom: 120, left: 0, right: 800, width: 800 }) });
      const entry = { target: b0, contentRect: { height: 120 } } as unknown as ResizeObserverEntry;
      await act(async () => { cb?.([entry], {} as ResizeObserver); });
      await settle();
      const rendersAfterFirstResize = renderCount;
      await act(async () => { cb?.([entry], {} as ResizeObserver); });
      await settle();
      expect(renderCount).toBe(rendersAfterFirstResize);
    } finally {
      (globalThis as { ResizeObserver: unknown }).ResizeObserver = OrigRO;
    }
  });

  it("re-measures mounted blocks synchronously on content updates with unchanged key and observes [data-chat-content]", async () => {
    const observed = new Set<Element>();
    const OrigRO = globalThis.ResizeObserver;
    class TrackRO {
      observe(el: Element) { observed.add(el); }
      unobserve() {}
      disconnect() {}
    }
    (globalThis as { ResizeObserver: unknown }).ResizeObserver = TrackRO;
    const chatContent = document.createElement("div");
    chatContent.setAttribute("data-chat-content", "");
    scroller.innerHTML = "";
    chatContent.append(host);
    scroller.append(chatContent);
    try {
      const list = blocks(6);
      await draw(list, (index) => <p data-block-text>short {index}</p>);
      expect(observed.has(chatContent)).toBe(true);

      const b0 = host.querySelector<HTMLElement>('[data-vblock-index="0"]')!;
      let h = 80;
      Object.defineProperty(b0, "getBoundingClientRect", {
        configurable: true,
        value: () => ({ height: h, top: 0, bottom: h, left: 0, right: 800, width: 800 }),
      });
      // Initial commit measures 80
      await draw(list, (index) => <p data-block-text>v1 {index}</p>);
      const beforeTotal = parseFloat(host.querySelector<HTMLElement>("[data-virtual-blocks]")?.style.height || "0");

      // Synchronous content growth (same block key) must re-measure in useLayoutEffect before paint
      h = 260;
      await draw(list, (index) => <p data-block-text>expanded {index}</p>);
      const afterTotal = parseFloat(host.querySelector<HTMLElement>("[data-virtual-blocks]")?.style.height || "0");
      expect(afterTotal).toBeGreaterThan(beforeTotal + 100);
    } finally {
      (globalThis as { ResizeObserver: unknown }).ResizeObserver = OrigRO;
    }
  });
});
