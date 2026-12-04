// @vitest-environment jsdom
// SettingsOverview scroll-jump settlement: yields to search/#hash anchors and external scrolls after settlement
// while still holding a section's top when asynchronous sections above it grow.
import { act, createRef, useRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { SettingsOverview, type OverviewApi, type OverviewGroup } from "./SettingsOverview";
import type { Tab } from "./nav";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface ResizeRecord {
  target: Element;
  callback: ResizeObserverCallback;
}

let resizeObservers: ResizeRecord[] = [];
let host: HTMLDivElement;
let root: Root;

function installResizeObserver() {
  resizeObservers = [];
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      resizeObservers.push({ target, callback: this.cb });
    }
    unobserve() {}
    disconnect() {
      resizeObservers = resizeObservers.filter((entry) => entry.callback !== this.cb);
    }
  }
  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
}

function fireContentResize() {
  for (const entry of [...resizeObservers]) {
    entry.callback([] as ResizeObserverEntry[], {} as ResizeObserver);
  }
}

const GROUPS: OverviewGroup[] = [
  { key: "assistant", title: "Assistant", tabs: ["models"] },
  { key: "device", title: "This device", tabs: ["general", "appearance"] },
];

function createGeometry(scroller: HTMLElement, sectionOffsets: Record<string, number>, initialScrollHeight = 12000) {
  const state = {
    scrollTop: 0,
    scrollHeight: initialScrollHeight,
    clientHeight: 600,
    scrollerTop: 60,
    offsets: { ...sectionOffsets },
  };
  Object.defineProperty(scroller, "clientHeight", { configurable: true, get: () => state.clientHeight });
  Object.defineProperty(scroller, "clientWidth", { configurable: true, get: () => 800 });
  Object.defineProperty(scroller, "scrollHeight", { configurable: true, get: () => state.scrollHeight });
  Object.defineProperty(scroller, "scrollTop", {
    configurable: true,
    get: () => state.scrollTop,
    set: (v: number) => {
      state.scrollTop = Math.max(0, Math.min(state.scrollHeight - state.clientHeight, v));
    },
  });
  vi.spyOn(scroller, "getBoundingClientRect").mockImplementation(() => ({
    top: state.scrollerTop,
    bottom: state.scrollerTop + state.clientHeight,
    left: 0,
    right: 800,
    width: 800,
    height: state.clientHeight,
    x: 0,
    y: state.scrollerTop,
    toJSON: () => ({}),
  }));

  const attachSection = (key: Tab) => {
    const el = scroller.querySelector<HTMLElement>(`[data-settings-section="${key}"]`)!;
    vi.spyOn(el, "getBoundingClientRect").mockImplementation(() => {
      const top = state.scrollerTop + (state.offsets[key] ?? 0) - state.scrollTop;
      return {
        top,
        bottom: top + 1200,
        left: 0,
        right: 760,
        width: 760,
        height: 1200,
        x: 0,
        y: top,
        toJSON: () => ({}),
      };
    });
    const spy = vi.fn((opts?: boolean | ScrollIntoViewOptions) => {
      const behavior = typeof opts === "object" && opts ? opts.behavior : undefined;
      if (behavior !== "smooth") {
        state.scrollTop = state.offsets[key] ?? 0;
      }
    });
    el.scrollIntoView = spy;
    return { el, spy };
  };

  return { state, attachSection };
}

function Harness({
  target,
  activeAnchor,
  apiRef,
  onSpy,
}: {
  target: Tab;
  activeAnchor?: string | null;
  apiRef: React.RefObject<OverviewApi | null>;
  onSpy: (k: Tab) => void;
}) {
  const scrollerRef = useRef<HTMLDivElement>(null);
  return (
    <div ref={scrollerRef} role="region">
      <SettingsOverview
        api={apiRef}
        scrollerRef={scrollerRef}
        groups={GROUPS}
        target={target}
        activeAnchor={activeAnchor}
        render={(k) => <div data-section-body={k} />}
        onSpy={onSpy}
      />
    </div>
  );
}

beforeEach(() => {
  vi.useFakeTimers();
  installResizeObserver();
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("SettingsOverview jump settlement", () => {
  it("yields section-top jump settling when an active #hash or search anchor takes over", () => {
    const apiRef = createRef<OverviewApi | null>();
    const onSpy = vi.fn();

    act(() => {
      root.render(<Harness target="general" activeAnchor={null} apiRef={apiRef} onSpy={onSpy} />);
    });
    const scroller = host.querySelector<HTMLElement>('[role="region"]')!;
    const { state, attachSection } = createGeometry(scroller, { models: 0, general: 3000, appearance: 6000 });
    const general = attachSection("general");

    // Simulate a section jump to general, then an anchor jump lower inside general.
    act(() => {
      apiRef.current?.go("general");
    });
    general.spy.mockClear();
    state.scrollTop = 4200; // scrolled down to a group inside general (e.g. desktop-options or about-persona)

    act(() => {
      root.render(<Harness target="general" activeAnchor="about-persona" apiRef={apiRef} onSpy={onSpy} />);
    });
    act(() => {
      scroller.dispatchEvent(new Event("scroll"));
      vi.advanceTimersByTime(500);
      fireContentResize();
    });

    expect(general.spy).not.toHaveBeenCalled();
    expect(state.scrollTop).toBe(4200);
  });

  it("hands off go(tab, then) search jumps immediately without arming a competing settleJump", () => {
    const apiRef = createRef<OverviewApi | null>();
    const onSpy = vi.fn();

    act(() => {
      root.render(<Harness target="appearance" activeAnchor={null} apiRef={apiRef} onSpy={onSpy} />);
    });
    const scroller = host.querySelector<HTMLElement>('[role="region"]')!;
    const { state, attachSection } = createGeometry(scroller, { models: 0, general: 3000, appearance: 6000 });
    state.scrollTop = 6000;
    const general = attachSection("general");

    // Search result jumps to an unmounted section and hands scrolling to then().
    const then = vi.fn(() => {
      state.scrollTop = 4150;
    });
    act(() => {
      apiRef.current?.go("general", then);
    });
    expect(then).toHaveBeenCalledTimes(1);
    expect(general.spy).toHaveBeenCalledWith({ block: "start", behavior: "auto" });
    general.spy.mockClear();

    // Neither scroll settling nor content growth pulls back to general's top.
    act(() => {
      scroller.dispatchEvent(new Event("scroll"));
      vi.advanceTimersByTime(500);
      fireContentResize();
    });
    expect(general.spy).not.toHaveBeenCalled();
    expect(state.scrollTop).toBe(4150);
  });

  it("releases a settled section jump when an external scroll moves away at unchanged scrollHeight", () => {
    const apiRef = createRef<OverviewApi | null>();
    const onSpy = vi.fn();

    act(() => {
      root.render(<Harness target="appearance" activeAnchor={null} apiRef={apiRef} onSpy={onSpy} />);
    });
    const scroller = host.querySelector<HTMLElement>('[role="region"]')!;
    const { state, attachSection } = createGeometry(scroller, { models: 0, general: 3000, appearance: 6000 });
    state.scrollTop = 6000;
    const general = attachSection("general");

    // Normal navigation jump to general settles at general's top.
    act(() => {
      apiRef.current?.go("general");
    });
    state.scrollTop = 3000;
    act(() => {
      scroller.dispatchEvent(new Event("scroll"));
      vi.advanceTimersByTime(200);
    });
    general.spy.mockClear();

    // Now an external scroll (e.g. desktop-options scrollIntoView, find-in-page, or scrollbar drag) scrolls down
    // at unchanged scrollHeight: SettingsOverview releases the jump instead of snapping back to top.
    state.scrollTop = 4150;
    act(() => {
      scroller.dispatchEvent(new Event("scroll"));
      vi.advanceTimersByTime(300);
      fireContentResize();
    });
    expect(general.spy).not.toHaveBeenCalled();
    expect(state.scrollTop).toBe(4150);
  });

  it("keeps a settled section pinned to its top when asynchronous content above it grows", () => {
    const apiRef = createRef<OverviewApi | null>();
    const onSpy = vi.fn();

    act(() => {
      root.render(<Harness target="appearance" activeAnchor={null} apiRef={apiRef} onSpy={onSpy} />);
    });
    const scroller = host.querySelector<HTMLElement>('[role="region"]')!;
    const { state, attachSection } = createGeometry(scroller, { models: 0, general: 3000, appearance: 6000 });
    state.scrollTop = 6000;
    const general = attachSection("general");

    // Jump to general and settle at its top.
    act(() => {
      apiRef.current?.go("general");
    });
    state.scrollTop = 3000;
    act(() => {
      scroller.dispatchEvent(new Event("scroll"));
      vi.advanceTimersByTime(200);
    });
    general.spy.mockClear();

    // Sections above general mount and grow by 2000px while scrollTop stays at 3000.
    state.scrollHeight = 14000;
    state.offsets.general = 5000;
    state.offsets.appearance = 8000;
    act(() => {
      vi.advanceTimersByTime(200);
      fireContentResize();
    });

    expect(general.spy).toHaveBeenCalledWith({ block: "start" });
    expect(state.scrollTop).toBe(5000);
  });
});
