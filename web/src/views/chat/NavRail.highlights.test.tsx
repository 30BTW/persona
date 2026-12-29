// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NavRailTick } from "../../lib/nav-rail";
import type { UserInputIndex, UserInputPosition } from "../../lib/user-input-index";
import { NAV_RAIL_METRICS as M } from "../../ui/nav-rail-metrics";
import { t } from "../../i18n";

const previewRequests = vi.hoisted(() => ({
  passthrough: false,
  calls: [] as {
    mid: string;
    sid: string;
    ids: string[];
    history: string;
    signal: AbortSignal;
    resolve: (value: UserInputPosition[] | "stale" | "unsupported") => void;
    reject: (error: unknown) => void;
  }[],
  autoHandler: null as null | ((req: {
    mid: string;
    sid: string;
    ids: string[];
    history: string;
    signal: AbortSignal;
  }) => Promise<UserInputPosition[] | "stale" | "unsupported">),
}));

vi.mock("./input-navigation", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./input-navigation")>();
  return {
    ...actual,
    readInputPreviews: (
      mid: string,
      sid: string,
      positions: UserInputPosition[],
      history: string,
      signal: AbortSignal,
      highlights = false,
    ) => {
      if (previewRequests.passthrough) {
        return actual.readInputPreviews(mid, sid, positions, history, signal, highlights);
      }
      const ids = positions.map((p) => p.id);
      if (previewRequests.autoHandler) {
        previewRequests.calls.push({
          mid,
          sid,
          ids,
          history,
          signal,
          resolve: () => {},
          reject: () => {},
        });
        return previewRequests.autoHandler({ mid, sid, ids, history, signal });
      }
      return new Promise<UserInputPosition[] | "stale" | "unsupported">((resolve, reject) => {
        previewRequests.calls.push({ mid, sid, ids, history, signal, resolve, reject });
      });
    },
  };
});

const finePointer = vi.hoisted(() => {
  const state = { matches: true };
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    get matches() { return query === "(pointer: coarse)" ? false : query === "(any-pointer: fine)" ? state.matches : true; },
    addEventListener() {},
    removeEventListener() {},
  });
  g.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  };
  return state;
});

const { MAX_INPUT_PREVIEWS } = await import("./input-navigation");
const { NavRail } = await import("./NavRail");
const { TimelineHighlightsDrawer } = await import("./TimelineHighlightsDrawer");
const { useInputPreviews } = await import("./useInputPreviews");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const scrollerWith = (width: number, height: number, contentWidth = Math.min(width, 500)) => {
  const el = document.createElement("div");
  Object.defineProperty(el, "clientWidth", { value: width, configurable: true });
  Object.defineProperty(el, "clientHeight", { value: height, configurable: true });
  const content = el.appendChild(document.createElement("div"));
  content.dataset.chatContent = "";
  Object.defineProperty(content, "clientWidth", { value: contentWidth, configurable: true });
  return el;
};

const settle = async () => {
  for (let i = 0; i < 3; i++) await act(async () => { await new Promise((r) => setTimeout(r, 20)); });
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  finePointer.matches = true;
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

const mixedTicks: NavRailTick[] = [
  { id: "seg:1", seq: 1, ordinal: 1, preview: "Ordinary question", answerExcerpt: "Ordinary reply." },
  { id: "seg:2", seq: 3, ordinal: 2, preview: "Deploy check", answerExcerpt: "Waiting for approval.", marks: ["needs_you", "starred"], origin: "supervision" },
  { id: "seg:3", seq: 5, ordinal: 3, preview: "Switch itinerary to Arashiyama", answerExcerpt: "Updated Day 3 plan.", marks: ["decision"], origin: "scheduled_task" },
  { id: "seg:4", seq: 7, ordinal: 4, preview: "Split rollout plan", answerExcerpt: "Split into three PRs.", marks: ["starred", "decision", "conclusion"] },
  { id: "seg:5", seq: 9, ordinal: 5, preview: "Final wrap-up", answerExcerpt: "Root cause fixed and verified.", marks: ["conclusion"] },
];

describe("NavRail timeline highlights", () => {
  it("renders zero highlight chrome when highlights is off (pixel-identical baseline)", async () => {
    act(() => root.render(<NavRail ticks={mixedTicks} total={5} scroller={scrollerWith(1000, 600)} onJump={() => {}} reset="off" highlights={false} />));
    await settle();
    expect(host.querySelector("[data-nav-rail]")).not.toBeNull();
    expect(host.querySelector("[data-nav-highlights]")).toBeNull();
    expect(host.querySelector("[data-nav-controls]")).toBeNull();
    expect(host.querySelector("[data-nav-shape]")).toBeNull();
    expect(host.querySelector("[data-nav-active-bar]")).toBeNull();
  });

  it("draws 4-way visual encoding, dashed non-user ticks, star overlay, and semantic preview tags when enabled", async () => {
    const sc = scrollerWith(1000, 600);
    act(() => root.render(<NavRail ticks={mixedTicks} total={5} scroller={sc} onJump={() => {}} reset="on" highlights />));
    await settle();

    expect(host.querySelector('[data-nav-highlights="true"]')).not.toBeNull();
    expect(host.querySelector('[data-nav-shape="diamond"]')).not.toBeNull();
    expect(host.querySelector('[data-nav-shape="diamond-open"]')).not.toBeNull();
    expect(host.querySelector('[data-nav-shape="star"]')).not.toBeNull();
    expect(host.querySelector('[data-nav-shape="square"]')).not.toBeNull();
    expect(host.querySelectorAll('[data-nav-dashed="true"]')).toHaveLength(2);
    expect(host.querySelector("[data-nav-star-overlay]")).not.toBeNull();

    // Hover supervision + needs_you + starred tick: preview card shows origin + pills.
    const supBtn = host.querySelector<HTMLButtonElement>('[data-highlight-origin="supervision"]')!;
    act(() => supBtn.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    expect(host.querySelector("[data-nav-preview-origin]")?.textContent).toBe(t("chat-navrail.origin_supervision"));
    expect([...host.querySelectorAll("[data-nav-mark-pill]")].map((el) => el.getAttribute("data-nav-mark-pill")))
      .toEqual(["needs_you", "starred"]);

    // Hover multi-mark tick: shows up to 3 importance pills (starred, decision, conclusion).
    const starBtn = host.querySelector<HTMLButtonElement>('[data-highlight-primary="starred"]')!;
    act(() => starBtn.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    const pills = [...host.querySelectorAll("[data-nav-mark-pill]")];
    expect(pills.map((el) => el.getAttribute("data-nav-mark-pill"))).toEqual(["starred", "decision", "conclusion"]);
    expect(pills[2].textContent).toContain(t("chat-navrail.mark_conclusion"));
  });

  it("supports prev/next important jump buttons, Shift+Arrow shortcuts, and category filter popover without hiding chat body", async () => {
    const jumped: string[] = [];
    act(() => root.render(<NavRail ticks={mixedTicks} total={5} scroller={scrollerWith(1000, 600)} onJump={(id) => { jumped.push(id); }} reset="ctl" highlights />));
    await settle();

    // Next important button jumps to first important tick (seg:2), then next (seg:3).
    const nextBtn = host.querySelector<HTMLButtonElement>("[data-nav-jump-next]")!;
    act(() => nextBtn.click());
    expect(jumped.at(-1)).toBe("seg:2");
    act(() => nextBtn.click());
    expect(jumped.at(-1)).toBe("seg:3");

    // Shift+ArrowUp jumps back to seg:2.
    const rail = host.querySelector<HTMLElement>("[data-nav-rail]")!;
    act(() => rail.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp", shiftKey: true, bubbles: true })));
    expect(jumped.at(-1)).toBe("seg:2");

    // Open filter popover and filter by "starred" (2 matching ticks: seg:2 and seg:4).
    const filterBtn = host.querySelector<HTMLButtonElement>("[data-nav-filter-btn]")!;
    act(() => filterBtn.click());
    const popover = host.querySelector<HTMLElement>("[data-nav-filter-popover]")!;
    expect(popover).not.toBeNull();
    const starredOpt = popover.querySelector<HTMLButtonElement>('[data-nav-filter-option="starred"]')!;
    expect(starredOpt.textContent).toContain("2");
    act(() => starredOpt.click());

    expect(host.querySelectorAll("button[data-tick]")).toHaveLength(2);
    const chip = host.querySelector<HTMLButtonElement>("[data-nav-filter-chip]")!;
    expect(chip).not.toBeNull();
    // Clearing chip restores all 5 ticks.
    act(() => chip.click());
    expect(host.querySelectorAll("button[data-tick]")).toHaveLength(5);
  });

  it("compresses >120 turns into buckets while keeping all important turns and supports LOD toggle", async () => {
    const longTicks: NavRailTick[] = Array.from({ length: 180 }, (_, i) => ({
      id: `seg:${i + 1}`,
      seq: i * 2 + 1,
      ordinal: i + 1,
      preview: `Turn ${i + 1}`,
      ...(i === 20 ? { marks: ["starred"] } : i === 95 ? { marks: ["decision"] } : i === 140 ? { marks: ["conclusion"] } : {}),
    }));
    act(() => root.render(<NavRail ticks={longTicks} total={180} scroller={scrollerWith(1000, 480)} onJump={() => {}} reset="long" highlights />));
    await settle();

    expect(host.querySelectorAll("[data-bucket]").length).toBeGreaterThan(0);
    expect(host.querySelector('[data-highlight-primary="starred"]')).not.toBeNull();
    expect(host.querySelector('[data-highlight-primary="decision"]')).not.toBeNull();
    expect(host.querySelector('[data-highlight-primary="conclusion"]')).not.toBeNull();

    // LOD toggle switches to All turns (no buckets).
    const lod = host.querySelector<HTMLButtonElement>("[data-nav-lod-toggle]")!;
    expect(lod).not.toBeNull();
    act(() => lod.click());
    expect(host.querySelectorAll("[data-bucket]")).toHaveLength(0);
  });

  it("renders the mobile Important turns bottom drawer with pending hint, category filtering, and jump-to-turn", async () => {
    const jumped: string[] = [];
    const closed = vi.fn();
    act(() => root.render(
      <TimelineHighlightsDrawer
        open
        onClose={closed}
        ticks={mixedTicks}
        onJump={(id) => { jumped.push(id); }}
        pending
      />,
    ));
    expect(host.querySelector("[data-timeline-highlights-drawer]")).not.toBeNull();
    expect(host.querySelector("[data-drawer-pending]")?.textContent).toBe(t("chat-navrail.important_turns_pending"));
    // 4 important turns (seg:2, seg:3, seg:4, seg:5).
    expect(host.querySelectorAll("[data-drawer-turn]")).toHaveLength(4);

    // Filter to conclusion only -> 2 turns (seg:4, seg:5).
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="conclusion"]')!.click());
    expect(host.querySelectorAll("[data-drawer-turn]")).toHaveLength(2);

    // Tap row -> closes drawer and jumps.
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-turn="seg:5"]')!.click());
    expect(closed).toHaveBeenCalledOnce();
    expect(jumped).toEqual(["seg:5"]);
  });

  it("shows one-click Star / Unstar in the preview card and drawer only when timeline_highlights is enabled", async () => {
    const toggled: string[] = [];
    const jumped: string[] = [];
    const turnStar = (tick: NavRailTick) => ({
      starred: Boolean(tick.marks?.includes("starred")),
      pending: false,
      disabled: false,
      toggle: () => { toggled.push(tick.id); },
    });

    // When highlights is off, even if turnStar is passed, zero star button appears in the preview card.
    act(() => root.render(
      <NavRail ticks={mixedTicks} total={5} scroller={scrollerWith(1000, 600)} onJump={(id) => { jumped.push(id); }} reset="off-star" highlights={false} turnStar={turnStar} />,
    ));
    await settle();
    act(() => host.querySelector<HTMLButtonElement>('button[data-tick="0"]')!.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    expect(host.querySelector("[data-nav-preview]")).not.toBeNull();
    expect(host.querySelector("[data-nav-preview-star]")).toBeNull();

    // When highlights is on, hovering a turn exposes Star / Unstar without jumping on click or Enter.
    act(() => root.render(
      <NavRail ticks={mixedTicks} total={5} scroller={scrollerWith(1000, 600)} onJump={(id) => { jumped.push(id); }} reset="on-star" highlights turnStar={turnStar} />,
    ));
    await settle();
    act(() => host.querySelector<HTMLButtonElement>('button[data-tick="2"]')!.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    const starBtn = host.querySelector<HTMLButtonElement>("[data-nav-preview-star]")!;
    expect(starBtn).not.toBeNull();
    expect(starBtn.getAttribute("aria-pressed")).toBe("false");
    expect(starBtn.getAttribute("aria-label")).toBe(t("chat-navrail.star_turn"));
    act(() => starBtn.click());
    expect(toggled).toEqual(["seg:3"]);
    expect(jumped).toEqual([]);
    // Enter on the focused star button must not trigger rail jump; Escape dismisses the preview.
    act(() => starBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    expect(jumped).toEqual([]);
    act(() => starBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    expect(host.querySelector("[data-nav-preview]")).toBeNull();

    // Hovering an already-starred tick shows aria-pressed="true" and Remove star label.
    act(() => host.querySelector<HTMLButtonElement>('[data-highlight-primary="starred"]')!.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    const unstarBtn = host.querySelector<HTMLButtonElement>("[data-nav-preview-star]")!;
    expect(unstarBtn.getAttribute("aria-pressed")).toBe("true");
    expect(unstarBtn.getAttribute("aria-label")).toBe(t("chat-navrail.unstar_turn"));

    // Drawer renders sibling star buttons (not nested inside jump button) that toggle without closing or jumping.
    const closed = vi.fn();
    act(() => root.render(
      <TimelineHighlightsDrawer open onClose={closed} ticks={mixedTicks} onJump={(id) => { jumped.push(id); }} turnStar={turnStar} />,
    ));
    const drawerStar = host.querySelector<HTMLButtonElement>('[data-drawer-star="seg:4"]')!;
    expect(drawerStar).not.toBeNull();
    expect(drawerStar.closest("[data-drawer-turn]")).toBeNull();
    expect(drawerStar.getAttribute("aria-pressed")).toBe("true");
    act(() => drawerStar.click());
    expect(toggled).toEqual(["seg:3", "seg:4"]);
    expect(closed).not.toHaveBeenCalled();
    expect(jumped).toEqual([]);
  });

  it("renders needs_you ticks without infinite pulse animation and preserves mounted rail DOM across in-place highlight updates", async () => {
    const sc = scrollerWith(1000, 600);
    act(() => root.render(<NavRail ticks={mixedTicks} total={5} scroller={sc} onJump={() => {}} reset="stable-scope" highlights />));
    await settle();

    // needs_you bar must NOT carry any infinite pulse class, and nav-rail.css must not define nav-hl-needs-pulse.
    const needsBtn = host.querySelector<HTMLButtonElement>('[data-highlight-primary="needs_you"]')!;
    expect(needsBtn).not.toBeNull();
    expect(needsBtn.querySelector(".nav-hl-pulse")).toBeNull();
    const css = readFileSync(resolve(import.meta.dirname, "./nav-rail.css"), "utf8");
    expect(css).not.toContain("nav-hl-needs-pulse");
    expect(css).not.toContain("nav-hl-pulse");

    // Pick a filter and capture the exact <nav> DOM element reference.
    const navEl = host.querySelector<HTMLElement>("[data-nav-rail]")!;
    expect(navEl).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>("[data-nav-filter-btn]")!.click());
    act(() => host.querySelector<HTMLButtonElement>('[data-nav-filter-option="decision"]')!.click());
    expect(host.querySelectorAll("button[data-tick]")).toHaveLength(2);

    // Simulate an in-place highlight refresh with the SAME reset scope (as fixed in useUserInputs):
    // the exact <nav> DOM node stays mounted with zero unmount flash and preserves the active filter.
    const refreshedTicks: NavRailTick[] = mixedTicks.map((tk) =>
      tk.id === "seg:1" ? { ...tk, marks: ["decision"] } : tk,
    );
    act(() => root.render(<NavRail ticks={refreshedTicks} total={5} scroller={sc} onJump={() => {}} reset="stable-scope" highlights />));
    expect(host.querySelector("[data-nav-rail]")).toBe(navEl);
    expect(host.querySelector("[data-nav-filter-chip]")).not.toBeNull();
    expect(host.querySelectorAll("button[data-tick]")).toHaveLength(3);
  });

  it("mirrors highlights ticks, bucket previews, and CSS selectors when side is left", async () => {
    const sc = scrollerWith(1000, 600);
    const many: NavRailTick[] = Array.from({ length: 130 }, (_, i) => ({
      id: `seg:${i + 1}`,
      ordinal: i + 1,
      preview: `Turn ${i + 1}`,
      answerExcerpt: `Reply ${i + 1}`,
      marks: i === 0 ? ["needs_you"] : i === 129 ? ["decision"] : undefined,
    }));
    act(() => root.render(<NavRail ticks={many} total={130} scroller={sc} onJump={() => {}} reset="hl-left" highlights side="left" />));
    await settle();

    const rail = host.querySelector<HTMLElement>("[data-nav-rail]")!;
    expect(rail.dataset.navSide).toBe("left");
    expect(rail.style.left).toBe("16px");
    expect(rail.style.right).toBe("");

    const tickBtn = host.querySelector<HTMLButtonElement>('button[data-highlight-primary="needs_you"]')!;
    expect(tickBtn.className).not.toContain("flex-row-reverse");
    expect(tickBtn.style.paddingLeft).toBe("11px");
    expect(tickBtn.style.paddingRight).toBe("");

    const buckets = [...host.querySelectorAll<HTMLButtonElement>("button[data-bucket]")];
    const bucketBtn = buckets.at(-1)!;
    expect(bucketBtn.className).not.toContain("flex-row-reverse");
    expect(bucketBtn.style.paddingLeft).toBe("11px");
    act(() => bucketBtn.dispatchEvent(new MouseEvent("mouseover", { bubbles: true, relatedTarget: document.body })));
    const bucketPreview = host.querySelector<HTMLElement>("[data-nav-bucket-preview]")!;
    expect(bucketPreview.style.left).toBe("44px");
    expect(bucketPreview.style.paddingLeft).toBe("12px");
    expect(bucketPreview.style.right).toBe("");

    const css = readFileSync(resolve(import.meta.dirname, "./nav-rail.css"), "utf8");
    for (const selector of [
      '[data-nav-side="left"] .nav-hl-active-bar',
      '[data-nav-side="left"] .nav-hl-shape',
      '[data-nav-side="left"] .nav-hl-star-dot',
      '[data-nav-side="left"] .nav-hl-controls',
      '[data-nav-side="left"] .nav-hl-popover',
      '[data-nav-side="left"] .nav-hl-filter-chip',
      '[data-nav-side="left"] .nav-hl-lod',
    ]) {
      expect(css, selector).toContain(selector);
    }
  });
});

describe("NavRail merged stretch card", () => {
  type Read = { excerpt?: UserInputPosition; loading: boolean; failed?: boolean; settled?: boolean };
  const compact: NavRailTick[] = Array.from({ length: 180 }, (_, i) => ({ id: `seg:${i + 1}`, seq: i * 2 + 1, ordinal: i + 1, preview: "", loadPreview: true }));
  const reads = new Map<number, Read>();
  const previewAt = (at: number): Read => reads.get(at) ?? { loading: true, failed: false, settled: false };
  let sc: HTMLDivElement;
  const show = (props: Partial<Parameters<typeof NavRail>[0]> = {}) => {
    act(() => root.render(<NavRail ticks={compact} total={180} scroller={sc} onJump={() => {}} previewAt={previewAt} reset="stretch" highlights {...props} />));
    act(() => vi.advanceTimersByTime(50));
  };
  const buckets = () => [...host.querySelectorAll<HTMLButtonElement>("button[data-bucket]")];
  const hover = (el: Element) => act(() => el.dispatchEvent(new MouseEvent("mouseover", { bubbles: true, relatedTarget: document.body })));
  const rows = () => [...host.querySelectorAll<HTMLButtonElement>("[data-nav-bucket-row]")];

  beforeEach(() => {
    reads.clear();
    sc = scrollerWith(1000, 480);
    vi.useFakeTimers();
  });
  afterEach(() => vi.useRealTimers());

  it("lists the first turn, the dot's own and the last, and reads them once the pointer rests", () => {
    const onPreviews = vi.fn();
    const onJump = vi.fn();
    show({ onPreviews, onJump });
    expect(buckets().length).toBeGreaterThan(2);
    hover(buckets()[10]);
    act(() => vi.advanceTimersByTime(100));
    hover(buckets()[12]);
    act(() => vi.advanceTimersByTime(M.bucketRestMs - 1));
    expect(onPreviews).not.toHaveBeenCalled();
    act(() => vi.advanceTimersByTime(1));
    expect(onPreviews).toHaveBeenCalledTimes(1);
    const [start, mid, end] = onPreviews.mock.calls[0][0] as number[];
    expect(start).toBeLessThan(mid);
    expect(mid).toBeLessThan(end);

    const card = host.querySelector<HTMLElement>("[data-nav-bucket-preview]")!;
    expect(card.querySelector("[data-nav-preview-title]")!.textContent).toBe(t("chat-navrail.bucket_range", { start: start + 1, end: end + 1, count: end - start + 1 }));
    expect(rows().map((row) => row.textContent)).toEqual([String(start + 1), String(mid + 1), String(end + 1)]);
    expect(card.querySelectorAll("[data-nav-bucket-skeleton]")).toHaveLength(3);
    expect(card.querySelector('[role="status"]')!.textContent).toBe(t("chat-navrail.loading_preview"));
    expect(rows().some((row) => row.textContent?.includes("…"))).toBe(false);

    // The row the dot itself opens starts selected, like a menu's default item; the pointer moves the selection.
    expect(rows()[1].dataset.selected).toBe("true");
    expect(rows()[1].getAttribute("aria-description")).toBe(t("chat-navrail.bucket_dot_opens"));
    expect(rows()[0].getAttribute("aria-description")).toBeNull();
    hover(rows()[0]);
    expect(rows()[0].dataset.selected).toBe("true");
    expect(rows()[1].dataset.selected).toBeUndefined();
    act(() => rows()[2].click());
    expect(onJump).toHaveBeenCalledWith(`seg:${end + 1}`);
  });

  it("waits while the transcript or its history loads", () => {
    const onPreviews = vi.fn();
    show({ onPreviews, previewsWait: true });
    hover(buckets()[12]);
    act(() => vi.advanceTimersByTime(M.bucketRestMs * 3));
    expect(onPreviews).not.toHaveBeenCalled();
    show({ onPreviews, previewsWait: false });
    act(() => vi.advanceTimersByTime(M.bucketRestMs));
    expect(onPreviews).toHaveBeenCalledTimes(1);
  });

  it("shows words, attachments, no text and a failed read with a retry", () => {
    const onPreviews = vi.fn();
    show({ onPreviews });
    hover(buckets()[12]);
    act(() => vi.advanceTimersByTime(M.bucketRestMs));
    const [start, mid, end] = onPreviews.mock.calls[0][0] as number[];
    reads.set(start, { excerpt: { id: `${start}`, seq: compact[start].seq!, preview: "Pack for the trip" }, loading: false, failed: false, settled: true });
    reads.set(mid, { excerpt: { id: `${mid}`, seq: compact[mid].seq!, attachments: 2 }, loading: false, failed: false, settled: true });
    reads.set(end, { loading: false, failed: true, settled: false });
    show({ onPreviews });
    expect(rows()[0].textContent).toBe(`${start + 1}Pack for the trip`);
    expect(rows()[1].textContent).toBe(`${mid + 1}${t("chat-navrail.attachments", { count: 2 })}`);
    expect(rows()[2].textContent).toBe(`${end + 1}…`);
    const card = host.querySelector<HTMLElement>("[data-nav-bucket-preview]")!;
    expect(card.querySelector("[data-nav-bucket-skeleton]")).toBeNull();
    expect(card.textContent).toContain(t("chat-navrail.bucket_failed"));
    act(() => card.querySelector<HTMLButtonElement>("[data-nav-bucket-retry]")!.click());
    expect(onPreviews).toHaveBeenLastCalledWith([start, mid, end]);

    reads.set(end, { loading: false, failed: false, settled: true });
    show({ onPreviews });
    expect(rows()[2].textContent).toBe(`${end + 1}${t("chat-navrail.bucket_no_words")}`);
    expect(rows()[2].getAttribute("aria-label")).toBe(`${t("chat-navrail.bucket_turn", { index: end + 1 })}: ${t("chat-navrail.bucket_no_words")}`);
    expect(card.querySelector("[data-nav-bucket-retry]")).toBeNull();
  });

  it("keeps the card while the pointer crosses other dots on its way to it", () => {
    show();
    const title = () => host.querySelector("[data-nav-bucket-preview] [data-nav-preview-title]")?.textContent;
    const track = host.querySelector<HTMLElement>("[data-nav-track]")!;
    const move = (x: number, y: number) => act(() => track.dispatchEvent(new MouseEvent("mousemove", { bubbles: true, clientX: x, clientY: y })));
    hover(buckets()[12]);
    const first = title();
    host.querySelector<HTMLElement>("[data-nav-bucket-preview]")!.getBoundingClientRect = () => ({ left: 528, right: 900, top: 150, bottom: 450 } as DOMRect);
    move(930, 300);
    move(922, 302);
    move(915, 305);
    hover(buckets()[13]);
    expect(title()).toBe(first);
    hover(host.querySelector("[data-nav-bucket-preview]")!);
    act(() => vi.advanceTimersByTime(M.cardAimMs * 2));
    expect(title()).toBe(first);

    // Moving along the rail, not toward the card, previews each dot at once; a held-back switch lands if the pointer stops.
    move(930, 300);
    move(930, 310);
    hover(buckets()[14]);
    expect(title()).not.toBe(first);
    const third = title();
    host.querySelector<HTMLElement>("[data-nav-bucket-preview]")!.getBoundingClientRect = () => ({ left: 528, right: 900, top: 150, bottom: 450 } as DOMRect);
    move(930, 300);
    move(915, 305);
    hover(buckets()[15]);
    expect(title()).toBe(third);
    act(() => vi.advanceTimersByTime(M.cardAimMs));
    expect(title()).not.toBe(third);
  });

  it("takes Tab into the rows at the selected one, and arrow keys and Enter stay with the rows", () => {
    const onJump = vi.fn();
    show({ onJump });
    const rail = host.querySelector<HTMLElement>("[data-nav-rail]")!;
    act(() => rail.focus());
    const key = (target: Element, k: string) => act(() => target.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })));
    for (let i = 0; i < 12; i++) key(rail, "ArrowUp");
    expect(host.querySelector("[data-nav-bucket-preview]")).not.toBeNull();
    key(rail, "Tab");
    expect(document.activeElement).toBe(rows()[1]);
    key(rows()[1], "ArrowDown");
    expect(document.activeElement).toBe(rows()[2]);
    expect(rows()[2].dataset.selected).toBe("true");
    key(rows()[2], "Enter");
    expect(onJump).not.toHaveBeenCalled();
    expect(host.querySelector("[data-nav-bucket-preview]")).not.toBeNull();
  });

  it("keeps a touch-held card open after the finger lifts, and a quick tap still jumps", () => {
    finePointer.matches = false;
    const onJump = vi.fn();
    show({ onJump });
    const track = host.querySelector<HTMLElement>("[data-nav-track]")!;
    track.setPointerCapture = vi.fn();
    track.releasePointerCapture = vi.fn();
    track.getBoundingClientRect = () => ({ top: 0, left: 900, right: 944 } as DOMRect);
    const pointer = (type: string, target: Element = track) => {
      const e = new MouseEvent(type, { bubbles: true, cancelable: true, button: 0, clientX: 930, clientY: 1 });
      Object.defineProperty(e, "pointerId", { value: 3 });
      Object.defineProperty(e, "pointerType", { value: "touch" });
      act(() => target.dispatchEvent(e));
    };
    pointer("pointerdown");
    act(() => vi.advanceTimersByTime(M.bucketHoldMs));
    pointer("pointerup");
    expect(onJump).not.toHaveBeenCalled();
    expect(host.querySelector("[data-nav-bucket-preview]")).not.toBeNull();
    act(() => document.body.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true })));
    expect(host.querySelector("[data-nav-bucket-preview]")).toBeNull();

    pointer("pointerdown");
    act(() => vi.advanceTimersByTime(M.bucketHoldMs / 4));
    pointer("pointerup");
    expect(onJump).toHaveBeenCalledTimes(1);
    expect(host.querySelector("[data-nav-bucket-preview]")).toBeNull();
  });
});

describe("TimelineHighlightsDrawer preview failure, retry, and session isolation", () => {
  const makeFixture = (prefix: string, history: string): { index: UserInputIndex; ticks: NavRailTick[] } => {
    const inputs: UserInputPosition[] = [
      { id: `${prefix}-u1#0`, seq: 1, marks: ["decision"] },
      { id: `${prefix}-u2#0`, seq: 3, marks: ["starred"] },
      { id: `${prefix}-u3#0`, seq: 5, marks: ["conclusion"] },
      { id: `${prefix}-u4#0`, seq: 7 },
    ];
    const index: UserInputIndex = { total: inputs.length, history, inputs };
    const ticks: NavRailTick[] = [
      { id: `seg:${prefix}-u1#0`, seq: 1, ordinal: 1, preview: "Already loaded turn", marks: ["decision"], loadPreview: false },
      { id: `seg:${prefix}-u2#0`, seq: 3, ordinal: 2, preview: "", marks: ["starred"], loadPreview: true },
      { id: `seg:${prefix}-u3#0`, seq: 5, ordinal: 3, preview: "", marks: ["conclusion"], loadPreview: true },
      { id: `seg:${prefix}-u4#0`, seq: 7, ordinal: 4, preview: "Ordinary turn", loadPreview: false },
    ];
    return { index, ticks };
  };

  function DrawerPreviewHost({
    mid = "m1",
    sid = "chat-a",
    scope = "scope-a",
    index,
    ticks,
    open = true,
    onClose = () => {},
    onJump = () => {},
    renderTick = 0,
    onHook,
  }: {
    mid?: string;
    sid?: string;
    scope?: string;
    index: UserInputIndex | null;
    ticks: NavRailTick[];
    open?: boolean;
    onClose?: () => void;
    onJump?: (id: string) => void;
    renderTick?: number;
    onHook?: (hook: ReturnType<typeof useInputPreviews>) => void;
  }) {
    const hook = useInputPreviews(
      mid,
      sid,
      scope,
      index,
      ticks,
      () => {},
      true,
    );
    onHook?.(hook);
    void renderTick;
    return (
      <TimelineHighlightsDrawer
        open={open}
        onClose={onClose}
        ticks={ticks}
        onJump={onJump}
        onPreview={hook.loadPreview}
        onPreviews={hook.loadDrawerPreviews}
        previewAt={hook.previewAt}
        onResetPreviews={hook.resetDrawerPreviews}
        reset={scope}
      />
    );
  }

  beforeEach(() => {
    previewRequests.passthrough = false;
    previewRequests.calls.length = 0;
    previewRequests.autoHandler = null;
  });

  afterEach(() => {
    previewRequests.passthrough = false;
    previewRequests.calls.length = 0;
    previewRequests.autoHandler = null;
    vi.unstubAllGlobals();
  });

  it("stops automatic re-reads after failure, renders failed state with retry, and preserves jump-to-turn", async () => {
    const { index, ticks } = makeFixture("a", "hist-a");
    let attempts = 0;
    previewRequests.autoHandler = () => {
      attempts += 1;
      // Cap unbounded retry storms so red runs terminate quickly while still exposing the loop.
      if (attempts <= 6) return Promise.reject(new Error("preview read failed"));
      return new Promise(() => {});
    };

    const closed = vi.fn();
    const jumped: string[] = [];
    act(() => root.render(<DrawerPreviewHost index={index} ticks={ticks} onClose={closed} onJump={(id) => { jumped.push(id); }} />));
    await settle();

    // Must stop after the initial read with zero automatic re-read loop.
    expect(previewRequests.calls).toHaveLength(1);
    expect(previewRequests.calls[0].ids).toEqual(["a-u2#0", "a-u3#0"]);

    // Re-rendering or toggling filter chips must not restart failed auto-reads.
    act(() => root.render(<DrawerPreviewHost index={index} ticks={ticks} onClose={closed} onJump={(id) => { jumped.push(id); }} renderTick={1} />));
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="starred"]')!.click());
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="important"]')!.click());
    await settle();
    expect(previewRequests.calls).toHaveLength(1);

    // Failed state and sibling Retry buttons are rendered cleanly without nesting inside jump buttons.
    expect(host.querySelector('[data-drawer-turn-failed="seg:a-u2#0"]')?.textContent).toBe(t("chat-navrail.bucket_failed"));
    expect(host.querySelector('[data-drawer-turn-failed="seg:a-u3#0"]')?.textContent).toBe(t("chat-navrail.bucket_failed"));
    const retryBtn = host.querySelector<HTMLButtonElement>('[data-drawer-preview-retry="seg:a-u2#0"]')!;
    expect(retryBtn).not.toBeNull();
    expect(retryBtn.closest("[data-drawer-turn]")).toBeNull();
    expect(host.querySelector("[data-drawer-retry-failed]")).not.toBeNull();

    // Clicking the failed row still jumps to the original message and closes the drawer.
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-turn="seg:a-u2#0"]')!.click());
    expect(closed).toHaveBeenCalledOnce();
    expect(jumped).toEqual(["seg:a-u2#0"]);
  });

  it("retries only failed previews in place without disrupting already-succeeded previews", async () => {
    const { index, ticks } = makeFixture("b", "hist-b");
    const closed = vi.fn();
    const jumped: string[] = [];

    act(() => root.render(<DrawerPreviewHost index={index} ticks={ticks} onClose={closed} onJump={(id) => { jumped.push(id); }} />));
    expect(previewRequests.calls).toHaveLength(1);
    expect(previewRequests.calls[0].ids).toEqual(["b-u2#0", "b-u3#0"]);

    // Initial batch fails.
    await act(async () => {
      previewRequests.calls[0].reject(new Error("temporary 503"));
    });
    expect(previewRequests.calls).toHaveLength(1);

    // Retry ONLY turn b-u2#0 in place: rapid double-click while pending must not issue duplicate reads.
    const retryRowTwo = host.querySelector<HTMLButtonElement>('[data-drawer-preview-retry="seg:b-u2#0"]')!;
    act(() => {
      retryRowTwo.click();
      retryRowTwo.click();
    });
    expect(closed).not.toHaveBeenCalled();
    expect(jumped).toEqual([]);
    expect(previewRequests.calls).toHaveLength(2);
    expect(previewRequests.calls[1].ids).toEqual(["b-u2#0"]);

    await act(async () => {
      previewRequests.calls[1].resolve([{ id: "b-u2#0", seq: 3, preview: "Recovered star question", answer: "Recovered star reply" }]);
    });

    // b-u2#0 shows its recovered preview and no longer shows failed/retry UI; b-u3#0 stays failed.
    expect(host.querySelector('[data-drawer-turn="seg:b-u2#0"]')?.textContent).toContain("Recovered star question");
    expect(host.querySelector('[data-drawer-preview-retry="seg:b-u2#0"]')).toBeNull();
    expect(host.querySelector('[data-drawer-turn-failed="seg:b-u2#0"]')).toBeNull();
    expect(host.querySelector('[data-drawer-preview-retry="seg:b-u3#0"]')).not.toBeNull();
    // Only 1 row remains failed, so the multi-row failed banner is hidden.
    expect(host.querySelector("[data-drawer-retry-failed]")).toBeNull();

    // Now retry b-u3#0: b-u2#0 is NOT re-requested and stays intact while b-u3#0 recovers.
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-preview-retry="seg:b-u3#0"]')!.click());
    expect(previewRequests.calls).toHaveLength(3);
    expect(previewRequests.calls[2].ids).toEqual(["b-u3#0"]);
    expect(host.querySelector('[data-drawer-turn="seg:b-u2#0"]')?.textContent).toContain("Recovered star question");

    await act(async () => {
      previewRequests.calls[2].resolve([{ id: "b-u3#0", seq: 5, preview: "Recovered conclusion question" }]);
    });
    expect(host.querySelector('[data-drawer-turn="seg:b-u3#0"]')?.textContent).toContain("Recovered conclusion question");
    expect(host.querySelector('[data-drawer-preview-retry="seg:b-u3#0"]')).toBeNull();
  });

  it("retries all failed rows in one batch from the failed banner while skipping succeeded items", async () => {
    const { index, ticks } = makeFixture("c", "hist-c");
    act(() => root.render(<DrawerPreviewHost index={index} ticks={ticks} />));
    expect(previewRequests.calls).toHaveLength(1);
    await act(async () => {
      previewRequests.calls[0].reject(new Error("offline"));
    });

    const batchRetry = host.querySelector<HTMLButtonElement>("[data-drawer-retry-failed]")!;
    expect(batchRetry).not.toBeNull();
    // Rapid double-click on batch retry while pending must issue only one retry read.
    act(() => {
      batchRetry.click();
      batchRetry.click();
    });
    expect(previewRequests.calls).toHaveLength(2);
    expect(previewRequests.calls[1].ids).toEqual(["c-u2#0", "c-u3#0"]);

    await act(async () => {
      previewRequests.calls[1].resolve([
        { id: "c-u2#0", seq: 3, preview: "Batch recovered two" },
        { id: "c-u3#0", seq: 5, preview: "Batch recovered three" },
      ]);
    });
    expect(host.querySelector("[data-drawer-retry-failed]")).toBeNull();
    expect(host.querySelector('[data-drawer-turn="seg:c-u2#0"]')?.textContent).toContain("Batch recovered two");
    expect(host.querySelector('[data-drawer-turn="seg:c-u3#0"]')?.textContent).toContain("Batch recovered three");
  });

  it("clears failed cache and performs a fresh read when the drawer closes and reopens", async () => {
    const { index, ticks } = makeFixture("d", "hist-d");
    act(() => root.render(<DrawerPreviewHost index={index} ticks={ticks} open />));
    expect(previewRequests.calls).toHaveLength(1);
    await act(async () => {
      previewRequests.calls[0].reject(new Error("network down"));
    });
    expect(host.querySelector('[data-drawer-turn-failed="seg:d-u2#0"]')).not.toBeNull();

    // Close drawer, then reopen: failed cache is cleared and a fresh request runs once.
    act(() => root.render(<DrawerPreviewHost index={index} ticks={ticks} open={false} />));
    act(() => root.render(<DrawerPreviewHost index={index} ticks={ticks} open />));
    expect(previewRequests.calls).toHaveLength(2);
    expect(host.querySelector('[data-drawer-turn-failed="seg:d-u2#0"]')).toBeNull();

    await act(async () => {
      previewRequests.calls[1].resolve([
        { id: "d-u2#0", seq: 3, preview: "Fresh reopen preview two" },
        { id: "d-u3#0", seq: 5, preview: "Fresh reopen preview three" },
      ]);
    });
    expect(host.querySelector('[data-drawer-turn="seg:d-u2#0"]')?.textContent).toContain("Fresh reopen preview two");
  });

  it("isolates in-flight responses and failures across conversation switches and unmount", async () => {
    const convA = makeFixture("convA", "hist-convA");
    const convB = makeFixture("convB", "hist-convB");

    act(() => root.render(<DrawerPreviewHost sid="conv-a" scope="scope-conv-a" index={convA.index} ticks={convA.ticks} open />));
    expect(previewRequests.calls).toHaveLength(1);
    const reqA = previewRequests.calls[0];
    expect(reqA.sid).toBe("conv-a");

    // Switch conversation while conv-a request is still in flight.
    act(() => root.render(<DrawerPreviewHost sid="conv-b" scope="scope-conv-b" index={convB.index} ticks={convB.ticks} open />));
    expect(reqA.signal.aborted).toBe(true);
    expect(previewRequests.calls).toHaveLength(2);
    const reqB = previewRequests.calls[1];
    expect(reqB.sid).toBe("conv-b");

    // Late rejection or resolution from conv-a must never taint conv-b.
    await act(async () => {
      reqA.reject(new Error("stale conv-a failure"));
    });
    expect(host.querySelector('[data-drawer-turn-failed="seg:convB-u2#0"]')).toBeNull();
    expect(previewRequests.calls).toHaveLength(2);

    await act(async () => {
      reqB.resolve([
        { id: "convB-u2#0", seq: 3, preview: "Conv B preview two" },
        { id: "convB-u3#0", seq: 5, preview: "Conv B preview three" },
      ]);
    });
    expect(host.querySelector('[data-drawer-turn="seg:convB-u2#0"]')?.textContent).toContain("Conv B preview two");

    // Unmount with a pending request aborts and ignores late settlement.
    const convC = makeFixture("convC", "hist-convC");
    act(() => root.render(<DrawerPreviewHost sid="conv-c" scope="scope-conv-c" index={convC.index} ticks={convC.ticks} open />));
    const reqC = previewRequests.calls[2];
    expect(reqC.signal.aborted).toBe(false);
    act(() => root.unmount());
    expect(reqC.signal.aborted).toBe(true);
    await act(async () => {
      reqC.reject(new Error("late unmount error"));
    });
    expect(previewRequests.calls).toHaveLength(3);
    // Re-create root so afterEach unmount stays clean.
    root = createRoot(host);
  });

  it("discards stale standalone onPreview rejections when reset switches sessions even with colliding turn ids", async () => {
    const convA = makeFixture("shared", "hist-sa");
    const convB = makeFixture("shared", "hist-sb");
    const deferred: { reject: (err: unknown) => void }[] = [];
    const onPreview = vi.fn(() => new Promise<void>((_resolve, reject) => {
      deferred.push({ reject });
    }));

    act(() => root.render(
      <TimelineHighlightsDrawer open onClose={() => {}} ticks={convA.ticks} onJump={() => {}} onPreview={onPreview} reset="sa" />,
    ));
    expect(onPreview).toHaveBeenCalledTimes(2);

    // Re-rendering with a fresh ticks array or toggling filters while still in session A must not re-request attempted rows.
    act(() => root.render(
      <TimelineHighlightsDrawer open onClose={() => {}} ticks={[...convA.ticks]} onJump={() => {}} onPreview={onPreview} reset="sa" />,
    ));
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="starred"]')!.click());
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="important"]')!.click());
    expect(onPreview).toHaveBeenCalledTimes(2);

    // Switch session (with identical turn ids) before convA promises settle.
    act(() => root.render(
      <TimelineHighlightsDrawer open onClose={() => {}} ticks={convB.ticks} onJump={() => {}} onPreview={onPreview} reset="sb" />,
    ));
    await act(async () => {
      deferred[0].reject(new Error("stale session A failure"));
      deferred[1].reject(new Error("stale session A failure"));
    });
    // Session B rows with the same turn ids must not be marked failed by session A's stale rejection.
    expect(host.querySelector('[data-drawer-turn-failed="seg:shared-u2#0"]')).toBeNull();
    expect(host.querySelector('[data-drawer-turn-failed="seg:shared-u3#0"]')).toBeNull();

    // Current session B rejection marks only session B rows failed without auto-retrying,
    // even if ticks re-render or filters toggle after the request settles.
    await act(async () => {
      deferred[2].reject(new Error("session B failure"));
    });
    expect(host.querySelector('[data-drawer-turn-failed="seg:shared-u2#0"]')).not.toBeNull();
    act(() => root.render(
      <TimelineHighlightsDrawer open onClose={() => {}} ticks={[...convB.ticks]} onJump={() => {}} onPreview={onPreview} reset="sb" />,
    ));
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="starred"]')!.click());
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="important"]')!.click());
    expect(onPreview).toHaveBeenCalledTimes(4);

    // Explicit per-row retry invokes onPreview with retry=true for only that row, and rapid clicks while pending do not duplicate requests.
    const retryBtn = host.querySelector<HTMLButtonElement>('[data-drawer-preview-retry="seg:shared-u2#0"]')!;
    act(() => {
      retryBtn.click();
      retryBtn.click();
    });
    expect(onPreview).toHaveBeenCalledTimes(5);
    expect(onPreview).toHaveBeenLastCalledWith(1, true);
  });

  it("separates drawer fail-stop auto-reads from explicit rail single-preview recovery and pending dedup", async () => {
    const inputs: UserInputPosition[] = Array.from({ length: 12 }, (_, i) => ({
      id: `e-u${i + 1}#0`,
      seq: i * 2 + 1,
      ...(i === 1 || i === 3 ? { marks: ["starred"] } : {}),
    }));
    const index: UserInputIndex = { total: inputs.length, history: "hist-e", inputs };
    const ticks: NavRailTick[] = inputs.map((input, i) => ({
      id: `seg:${input.id}`,
      seq: input.seq,
      ordinal: i + 1,
      preview: "",
      loadPreview: true,
      ...(input.marks ? { marks: input.marks } : {}),
    }));
    let hook!: ReturnType<typeof useInputPreviews>;
    function Probe() {
      hook = useInputPreviews("m1", "chat-e", "scope-e", index, ticks, () => {}, true);
      return null;
    }
    act(() => root.render(<Probe />));
    // Fail ONLY index 1 via loadDrawerPreviews([1], false) so neighboring index 2 remains unattempted.
    act(() => { void hook.loadDrawerPreviews([1], false); });
    expect(previewRequests.calls).toHaveLength(1);
    await act(async () => {
      previewRequests.calls[0].reject(new Error("offline"));
    });
    expect(hook.previewAt(1)?.failed).toBe(true);

    // Automatic drawer reads (retry=false) and explicit retry=false loadPreview must skip failed targets.
    expect(hook.loadDrawerPreviews([1], false)).toBe(false);
    act(() => { void hook.loadPreview(1, false); });
    expect(previewRequests.calls).toHaveLength(1);

    // Explicit rail hover/focus loadPreview(1) (default retry=true) re-fetches ONLY the failed target and deduplicates while pending.
    act(() => {
      void hook.loadPreview(1);
      void hook.loadPreview(1);
    });
    expect(previewRequests.calls).toHaveLength(2);
    expect(previewRequests.calls[1].ids).toEqual(["e-u2#0"]);
    await act(async () => {
      previewRequests.calls[1].resolve([{ id: "e-u2#0", seq: 3, preview: "Retried single preview" }]);
    });
    expect(hook.previewAt(1)?.failed).toBe(false);
    expect(hook.previewAt(1)?.excerpt?.preview).toBe("Retried single preview");
  });

  it("does not burn attempted markers during a same-session history refresh index gap when turn ids stay identical", async () => {
    const initial = makeFixture("gap", "hist-gap-1");
    act(() => root.render(<DrawerPreviewHost scope="scope-gap-1" index={initial.index} ticks={initial.ticks} open />));
    expect(previewRequests.calls).toHaveLength(1);
    await act(async () => {
      previewRequests.calls[0].resolve([
        { id: "gap-u2#0", seq: 3, preview: "Old hist preview two" },
        { id: "gap-u3#0", seq: 5, preview: "Old hist preview three" },
      ]);
    });

    // Same-session history rotation enters an index gap: scope advances and previewIndex becomes null while ticks keep the same ids.
    act(() => root.render(<DrawerPreviewHost scope="scope-gap-2" index={null} ticks={initial.ticks} open />));
    await settle();
    expect(previewRequests.calls).toHaveLength(1);
    expect(host.querySelector('[data-drawer-turn-failed="seg:gap-u2#0"]')).toBeNull();

    // New history index arrives later with the exact same turn ids (and even stable ticks array) and same scope: drawer must immediately issue the preview read.
    const refreshed = makeFixture("gap", "hist-gap-2");
    act(() => root.render(<DrawerPreviewHost scope="scope-gap-2" index={refreshed.index} ticks={initial.ticks} open />));
    expect(previewRequests.calls).toHaveLength(2);
    expect(previewRequests.calls[1].history).toBe("hist-gap-2");
    expect(previewRequests.calls[1].ids).toEqual(["gap-u2#0", "gap-u3#0"]);

    await act(async () => {
      previewRequests.calls[1].resolve([
        { id: "gap-u2#0", seq: 3, preview: "Refreshed hist preview two" },
        { id: "gap-u3#0", seq: 5, preview: "Refreshed hist preview three" },
      ]);
    });
    expect(host.querySelector('[data-drawer-turn="seg:gap-u2#0"]')?.textContent).toContain("Refreshed hist preview two");
    expect(host.querySelector('[data-drawer-turn="seg:gap-u3#0"]')?.textContent).toContain("Refreshed hist preview three");

    // Even without previewAt, an onPreviews callback returning false (no readable index yet) must not burn attemptedRef.
    let indexReady = false;
    const deferredBatch = vi.fn(() => {
      if (!indexReady) return false as const;
      return Promise.resolve();
    });
    act(() => root.render(
      <TimelineHighlightsDrawer open onClose={() => {}} ticks={initial.ticks} onJump={() => {}} onPreviews={deferredBatch} reset="gap-standalone" />,
    ));
    expect(deferredBatch).toHaveBeenCalledTimes(1);
    indexReady = true;
    act(() => root.render(
      <TimelineHighlightsDrawer open onClose={() => {}} ticks={[...initial.ticks]} onJump={() => {}} onPreviews={deferredBatch} reset="gap-standalone" />,
    ));
    expect(deferredBatch).toHaveBeenCalledTimes(2);
  });

  it("aborts in-flight drawer reads on close without disturbing rail reads, so immediate reopen fetches cleanly and ignores late failures", async () => {
    const inputs: UserInputPosition[] = [
      { id: "pen-u1#0", seq: 1, marks: ["decision"] },
      { id: "pen-u2#0", seq: 3, marks: ["starred"] },
      { id: "pen-u3#0", seq: 5, marks: ["conclusion"] },
      { id: "pen-u4#0", seq: 7 },
    ];
    const index: UserInputIndex = { total: inputs.length, history: "hist-pen", inputs };
    const ticks: NavRailTick[] = [
      { id: "seg:pen-u1#0", seq: 1, ordinal: 1, preview: "Loaded", marks: ["decision"], loadPreview: false },
      { id: "seg:pen-u2#0", seq: 3, ordinal: 2, preview: "", marks: ["starred"], loadPreview: true },
      { id: "seg:pen-u3#0", seq: 5, ordinal: 3, preview: "", marks: ["conclusion"], loadPreview: true },
      { id: "seg:pen-u4#0", seq: 7, ordinal: 4, preview: "", loadPreview: true },
    ];
    let hook!: ReturnType<typeof useInputPreviews>;
    act(() => root.render(<DrawerPreviewHost index={index} ticks={ticks} open={false} onHook={(h) => { hook = h; }} />));

    // Start an ordinary rail preview read on pen-u4#0 before opening the drawer.
    act(() => { void hook.loadPreviews([3]); });
    expect(previewRequests.calls).toHaveLength(1);
    const railReq = previewRequests.calls[0];
    expect(railReq.ids).toEqual(["pen-u4#0"]);

    // Open drawer: starts a drawer-owned read for pen-u2#0 and pen-u3#0.
    act(() => root.render(<DrawerPreviewHost index={index} ticks={ticks} open onHook={(h) => { hook = h; }} />));
    expect(previewRequests.calls).toHaveLength(2);
    const firstDrawerReq = previewRequests.calls[1];
    expect(firstDrawerReq.ids).toEqual(["pen-u2#0", "pen-u3#0"]);

    // Close drawer while both requests are still pending: only the drawer read is aborted; rail read stays alive.
    act(() => root.render(<DrawerPreviewHost index={index} ticks={ticks} open={false} onHook={(h) => { hook = h; }} />));
    expect(firstDrawerReq.signal.aborted).toBe(true);
    expect(railReq.signal.aborted).toBe(false);

    // Immediately reopen drawer: must not be blocked by stale pending state and starts a fresh drawer read.
    act(() => root.render(<DrawerPreviewHost index={index} ticks={ticks} open onHook={(h) => { hook = h; }} />));
    expect(previewRequests.calls).toHaveLength(3);
    const secondDrawerReq = previewRequests.calls[2];
    expect(secondDrawerReq.ids).toEqual(["pen-u2#0", "pen-u3#0"]);

    // Late rejection from the aborted first drawer read must never taint the reopened drawer.
    await act(async () => {
      firstDrawerReq.reject(new Error("late failure from closed drawer"));
    });
    expect(host.querySelector('[data-drawer-turn-failed="seg:pen-u2#0"]')).toBeNull();
    expect(host.querySelector('[data-drawer-turn-failed="seg:pen-u3#0"]')).toBeNull();

    // Second drawer read and rail read both complete cleanly.
    await act(async () => {
      secondDrawerReq.resolve([
        { id: "pen-u2#0", seq: 3, preview: "Reopened drawer preview two" },
        { id: "pen-u3#0", seq: 5, preview: "Reopened drawer preview three" },
      ]);
      railReq.resolve([{ id: "pen-u4#0", seq: 7, preview: "Intact rail preview four" }]);
    });
    expect(host.querySelector('[data-drawer-turn="seg:pen-u2#0"]')?.textContent).toContain("Reopened drawer preview two");
    expect(hook.previewAt(3)?.excerpt?.preview).toBe("Intact rail preview four");
  });

  it.each([
    { label: "204 No Content", makeResponse: () => new Response(null, { status: 204 }) },
    { label: "empty 200 body", makeResponse: () => new Response("   ", { status: 200, headers: { "Content-Type": "application/json" } }) },
    { label: "malformed JSON", makeResponse: () => new Response("{broken-json", { status: 200, headers: { "Content-Type": "application/json" } }) },
  ])("treats $label preview responses as retryable failures and recovers on in-place retry", async ({ makeResponse }) => {
    previewRequests.passthrough = true;
    const { index, ticks } = makeFixture("bad", "hist-bad");
    let count = 0;
    vi.stubGlobal("fetch", vi.fn(async () => {
      count += 1;
      if (count === 1) return makeResponse();
      return new Response(JSON.stringify({
        history: "hist-bad",
        inputs: [
          { id: "bad-u2#0", seq: 3, preview: "Recovered after invalid payload two" },
          { id: "bad-u3#0", seq: 5, preview: "Recovered after invalid payload three" },
        ],
      }), { status: 200, headers: { "Content-Type": "application/json" } });
    }));

    act(() => root.render(<DrawerPreviewHost index={index} ticks={ticks} open />));
    await settle();
    expect(count).toBe(1);
    expect(host.querySelector('[data-drawer-turn-failed="seg:bad-u2#0"]')?.textContent).toBe(t("chat-navrail.bucket_failed"));
    expect(host.querySelector('[data-drawer-preview-retry="seg:bad-u2#0"]')).not.toBeNull();
    expect(host.querySelector("[data-drawer-retry-failed]")).not.toBeNull();

    // Retry recovers cleanly instead of being permanently stuck as unsupported.
    act(() => host.querySelector<HTMLButtonElement>("[data-drawer-retry-failed]")!.click());
    await settle();
    expect(count).toBe(2);
    expect(host.querySelector('[data-drawer-turn-failed="seg:bad-u2#0"]')).toBeNull();
    expect(host.querySelector('[data-drawer-turn="seg:bad-u2#0"]')?.textContent).toContain("Recovered after invalid payload two");
    expect(host.querySelector('[data-drawer-turn="seg:bad-u3#0"]')?.textContent).toContain("Recovered after invalid payload three");
  });

  it("keeps valid empty inputs settled while marking legacy ordinary pages as unsupported", async () => {
    previewRequests.passthrough = true;
    const emptyFix = makeFixture("empty", "hist-empty");
    let emptyCalls = 0;
    vi.stubGlobal("fetch", vi.fn(async () => {
      emptyCalls += 1;
      return new Response(JSON.stringify({ history: "hist-empty", inputs: [] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }));

    let emptyHook!: ReturnType<typeof useInputPreviews>;
    act(() => root.render(<DrawerPreviewHost scope="scope-empty" index={emptyFix.index} ticks={emptyFix.ticks} open onHook={(h) => { emptyHook = h; }} />));
    await settle();
    expect(emptyCalls).toBe(1);
    expect(emptyHook.previewAt(1)).toEqual({ excerpt: undefined, loading: false, failed: false, settled: true });
    expect(host.querySelector('[data-drawer-turn-failed="seg:empty-u2#0"]')).toBeNull();
    expect(host.querySelector('[data-drawer-preview-retry="seg:empty-u2#0"]')).toBeNull();

    // Legacy ordinary page response still marks preview unsupported (not failed).
    const legacyFix = makeFixture("legacy", "hist-legacy");
    let legacyCalls = 0;
    vi.stubGlobal("fetch", vi.fn(async () => {
      legacyCalls += 1;
      return new Response(JSON.stringify({ items: [], has_more: true }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }));
    let legacyHook!: ReturnType<typeof useInputPreviews>;
    act(() => root.render(<DrawerPreviewHost scope="scope-legacy" index={legacyFix.index} ticks={legacyFix.ticks} open onHook={(h) => { legacyHook = h; }} />));
    await settle();
    expect(legacyCalls).toBe(1);
    expect(legacyHook.previewAt(1)).toEqual({ excerpt: undefined, loading: false, failed: false, settled: false });
    expect(host.querySelector('[data-drawer-turn-failed="seg:legacy-u2#0"]')).toBeNull();
  });

  it("recovers ordinary NavRail single-turn preview on re-hover when highlights is off", async () => {
    const inputs: UserInputPosition[] = [
      { id: "rail-u1#0", seq: 1 },
      { id: "rail-u2#0", seq: 3 },
      { id: "rail-u3#0", seq: 5 },
      { id: "rail-u4#0", seq: 7 },
    ];
    const index: UserInputIndex = { total: inputs.length, history: "hist-rail", inputs };
    const ticks: NavRailTick[] = [
      { id: "seg:rail-u1#0", seq: 1, ordinal: 1, preview: "Loaded one", loadPreview: false },
      { id: "seg:rail-u2#0", seq: 3, ordinal: 2, preview: "", loadPreview: true },
      { id: "seg:rail-u3#0", seq: 5, ordinal: 3, preview: "Loaded three", loadPreview: false },
      { id: "seg:rail-u4#0", seq: 7, ordinal: 4, preview: "Loaded four", loadPreview: false },
    ];
    const sc = scrollerWith(1000, 600);
    function RailOnlyHost() {
      const { loadPreview, loadPreviews, previewAt } = useInputPreviews("m1", "rail-chat", "scope-rail", index, ticks, () => {}, false);
      return (
        <NavRail
          ticks={ticks}
          total={ticks.length}
          scroller={sc}
          onJump={() => {}}
          onPreview={loadPreview}
          onPreviews={loadPreviews}
          previewAt={previewAt}
          reset="rail-only"
          highlights={false}
        />
      );
    }

    const mouse = new MouseEvent("pointermove", { bubbles: true });
    Object.defineProperty(mouse, "pointerType", { value: "mouse" });
    window.dispatchEvent(mouse);
    act(() => root.render(<RailOnlyHost />));
    for (let i = 0; i < 40 && !host.querySelector('button[data-tick="1"]'); i++) {
      await act(async () => { await new Promise((r) => setTimeout(r, 15)); });
    }
    const tick0 = host.querySelector<HTMLButtonElement>('button[data-tick="0"]')!;
    const tick1 = host.querySelector<HTMLButtonElement>('button[data-tick="1"]')!;
    expect(tick0).not.toBeNull();
    expect(tick1).not.toBeNull();

    // First hover triggers a single read and fails transiently.
    act(() => tick1.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    expect(previewRequests.calls).toHaveLength(1);
    expect(previewRequests.calls[0].ids).toEqual(["rail-u2#0"]);

    await act(async () => {
      previewRequests.calls[0].reject(new Error("transient 503"));
    });
    expect(previewRequests.calls).toHaveLength(1);

    // Move away to another tick and hover back: must issue a new read for rail-u2#0 and recover.
    act(() => tick0.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    act(() => tick1.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    expect(previewRequests.calls).toHaveLength(2);
    expect(previewRequests.calls[1].ids).toEqual(["rail-u2#0"]);

    // Moving away and back while the retry is still pending must not duplicate the in-flight request.
    act(() => tick0.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    act(() => tick1.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    expect(previewRequests.calls).toHaveLength(2);

    await act(async () => {
      previewRequests.calls[1].resolve([{ id: "rail-u2#0", seq: 3, preview: "Recovered rail turn two" }]);
    });
    expect(host.querySelector("[data-nav-preview-title]")?.textContent).toBe("Recovered rail turn two");
  });

  const makeBulkFixture = (prefix: string, history: string) => {
    const inputs: UserInputPosition[] = Array.from({ length: 24 }, (_, i) => ({
      id: `${prefix}-u${i + 1}#0`,
      seq: i * 2 + 1,
      marks: i < 12 ? ["decision"] : ["starred"],
    }));
    const index: UserInputIndex = { total: inputs.length, history, inputs };
    const ticks: NavRailTick[] = inputs.map((input, i) => ({
      id: `seg:${input.id}`,
      seq: input.seq,
      ordinal: i + 1,
      preview: "",
      marks: input.marks,
      loadPreview: true,
    }));
    return { index, ticks };
  };

  it("chunks bulk retry above 16 previews across filters, recovers all 24 rows, and deduplicates rapid clicks", async () => {
    const { index, ticks } = makeBulkFixture("bulk", "hist-bulk");
    act(() => root.render(<DrawerPreviewHost scope="scope-bulk" index={index} ticks={ticks} open />));

    // Important tab requests first 12 (decision) and fails.
    expect(previewRequests.calls).toHaveLength(1);
    expect(previewRequests.calls[0].ids).toHaveLength(12);
    await act(async () => {
      previewRequests.calls[0].reject(new Error("transient 503"));
    });

    // Switch to Starred tab: requests next 12 (starred) and fails -> 24 failed rows accumulated.
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="starred"]')!.click());
    expect(previewRequests.calls).toHaveLength(2);
    expect(previewRequests.calls[1].ids).toHaveLength(12);
    await act(async () => {
      previewRequests.calls[1].reject(new Error("transient 503"));
    });

    // Back to Important tab: all 24 failed rows are visible.
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="important"]')!.click());
    expect(host.querySelectorAll("[data-drawer-turn-failed]")).toHaveLength(24);
    const retryAll = host.querySelector<HTMLButtonElement>("[data-drawer-retry-failed]")!;
    expect(retryAll).not.toBeNull();

    // Click Retry all twice rapidly: must stay deduplicated and chunk each request to <= MAX_INPUT_PREVIEWS.
    act(() => {
      retryAll.click();
      retryAll.click();
    });
    expect(previewRequests.calls).toHaveLength(3);
    const batch1 = previewRequests.calls[2];
    expect(batch1.ids.length).toBeLessThanOrEqual(MAX_INPUT_PREVIEWS);
    expect(batch1.ids).toEqual(index.inputs.slice(0, MAX_INPUT_PREVIEWS).map((inp) => inp.id));

    await act(async () => {
      batch1.resolve(index.inputs.slice(0, MAX_INPUT_PREVIEWS).map((inp, idx) => ({ ...inp, preview: `Recovered bulk ${idx + 1}` })));
    });

    // Second batch requests remaining 8 items (<= MAX_INPUT_PREVIEWS).
    expect(previewRequests.calls).toHaveLength(4);
    const batch2 = previewRequests.calls[3];
    expect(batch2.ids.length).toBeLessThanOrEqual(MAX_INPUT_PREVIEWS);
    expect(batch2.ids).toEqual(index.inputs.slice(MAX_INPUT_PREVIEWS, 24).map((inp) => inp.id));

    await act(async () => {
      batch2.resolve(index.inputs.slice(MAX_INPUT_PREVIEWS, 24).map((inp, idx) => ({ ...inp, preview: `Recovered bulk ${idx + MAX_INPUT_PREVIEWS + 1}` })));
    });

    expect(host.querySelectorAll("[data-drawer-turn-failed]")).toHaveLength(0);
    expect(host.querySelector("[data-drawer-retry-failed]")).toBeNull();
    expect(host.querySelector('[data-drawer-turn="seg:bulk-u1#0"]')?.textContent).toContain("Recovered bulk 1");
    expect(host.querySelector('[data-drawer-turn="seg:bulk-u24#0"]')?.textContent).toContain("Recovered bulk 24");
  });

  it("keeps succeeded bulk-retry chunks intact when a later chunk fails", async () => {
    const { index, ticks } = makeBulkFixture("part", "hist-part");
    let hook!: ReturnType<typeof useInputPreviews>;
    act(() => root.render(<DrawerPreviewHost scope="scope-part" index={index} ticks={ticks} open onHook={(h) => { hook = h; }} />));
    await act(async () => { previewRequests.calls[0].reject(new Error("offline")); });
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="starred"]')!.click());
    await act(async () => { previewRequests.calls[1].reject(new Error("offline")); });
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="important"]')!.click());
    expect(host.querySelectorAll("[data-drawer-turn-failed]")).toHaveLength(24);

    act(() => host.querySelector<HTMLButtonElement>("[data-drawer-retry-failed]")!.click());
    expect(previewRequests.calls).toHaveLength(3);
    expect(previewRequests.calls[2].ids).toHaveLength(MAX_INPUT_PREVIEWS);

    // First chunk succeeds, second chunk fails.
    await act(async () => {
      previewRequests.calls[2].resolve(index.inputs.slice(0, MAX_INPUT_PREVIEWS).map((inp, idx) => ({ ...inp, preview: `Partial ok ${idx + 1}` })));
    });
    expect(previewRequests.calls).toHaveLength(4);
    expect(previewRequests.calls[3].ids).toHaveLength(24 - MAX_INPUT_PREVIEWS);
    await act(async () => {
      previewRequests.calls[3].reject(new Error("second batch 503"));
    });

    // Succeeded first chunk remains recovered and NOT marked failed; only the failed remainder shows failed state and retry.
    expect(hook.previewAt(0)?.failed).toBe(false);
    expect(hook.previewAt(0)?.settled).toBe(true);
    expect(hook.previewAt(MAX_INPUT_PREVIEWS)?.failed).toBe(true);
    expect(host.querySelectorAll("[data-drawer-turn-failed]")).toHaveLength(24 - MAX_INPUT_PREVIEWS);
    expect(host.querySelector('[data-drawer-turn="seg:part-u1#0"]')?.textContent).toContain("Partial ok 1");
    expect(host.querySelector('[data-drawer-turn-failed="seg:part-u1#0"]')).toBeNull();
    expect(host.querySelector('[data-drawer-turn-failed="seg:part-u17#0"]')).not.toBeNull();

    // Retrying again requests ONLY the remaining failed rows.
    act(() => host.querySelector<HTMLButtonElement>("[data-drawer-retry-failed]")!.click());
    expect(previewRequests.calls).toHaveLength(5);
    expect(previewRequests.calls[4].ids).toEqual(index.inputs.slice(MAX_INPUT_PREVIEWS, 24).map((inp) => inp.id));
    await act(async () => {
      previewRequests.calls[4].resolve(index.inputs.slice(MAX_INPUT_PREVIEWS, 24).map((inp, idx) => ({ ...inp, preview: `Partial ok ${idx + MAX_INPUT_PREVIEWS + 1}` })));
    });
    expect(host.querySelectorAll("[data-drawer-turn-failed]")).toHaveLength(0);
    expect(host.querySelector('[data-drawer-turn="seg:part-u24#0"]')?.textContent).toContain("Partial ok 24");
  });

  it("cancels in-flight and queued bulk-retry chunks when the drawer closes", async () => {
    const { index, ticks } = makeBulkFixture("cancel", "hist-cancel");
    act(() => root.render(<DrawerPreviewHost scope="scope-cancel" index={index} ticks={ticks} open />));
    await act(async () => { previewRequests.calls[0].reject(new Error("offline")); });
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="starred"]')!.click());
    await act(async () => { previewRequests.calls[1].reject(new Error("offline")); });
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="important"]')!.click());

    act(() => host.querySelector<HTMLButtonElement>("[data-drawer-retry-failed]")!.click());
    expect(previewRequests.calls).toHaveLength(3);
    const firstBatch = previewRequests.calls[2];
    expect(firstBatch.ids).toHaveLength(MAX_INPUT_PREVIEWS);
    expect(firstBatch.signal.aborted).toBe(false);

    // Close drawer while first batch is still in flight: aborts first batch and prevents queued second batch from firing.
    act(() => root.render(<DrawerPreviewHost scope="scope-cancel" index={index} ticks={ticks} open={false} />));
    expect(firstBatch.signal.aborted).toBe(true);
    await act(async () => {
      firstBatch.resolve(index.inputs.slice(0, MAX_INPUT_PREVIEWS).map((inp, idx) => ({ ...inp, preview: `Late ${idx + 1}` })));
    });
    await settle();
    expect(previewRequests.calls).toHaveLength(3);

    // Reopening immediately starts a clean fresh read without being blocked by cancelled batches.
    act(() => root.render(<DrawerPreviewHost scope="scope-cancel" index={index} ticks={ticks} open />));
    expect(previewRequests.calls).toHaveLength(4);
    expect(previewRequests.calls[3].ids).toHaveLength(12);
  });

  it("preserves rail-owned merged-stretch failure state across drawer open and close", async () => {
    const inputs: UserInputPosition[] = Array.from({ length: 180 }, (_, i) => ({
      id: `railkeep-u${i + 1}#0`,
      seq: i * 2 + 1,
      ...(i === 1 ? { marks: ["starred"] } : i === 2 ? { marks: ["decision"] } : {}),
    }));
    const index: UserInputIndex = { total: inputs.length, history: "hist-railkeep", inputs };
    const ticks: NavRailTick[] = inputs.map((input, i) => ({
      id: `seg:${input.id}`,
      seq: input.seq,
      ordinal: i + 1,
      preview: "",
      loadPreview: true,
      ...(input.marks ? { marks: input.marks } : {}),
    }));
    const sc = scrollerWith(1000, 480);
    let hook!: ReturnType<typeof useInputPreviews>;

    function CombinedRailAndDrawerHost({ drawerOpen }: { drawerOpen: boolean }) {
      hook = useInputPreviews("m1", "chat-railkeep", "scope-railkeep", index, ticks, () => {}, true);
      return (
        <>
          <NavRail
            ticks={ticks}
            total={ticks.length}
            scroller={sc}
            onJump={() => {}}
            onPreview={hook.loadPreview}
            onPreviews={hook.loadPreviews}
            previewAt={hook.previewAt}
            reset="railkeep-rail"
            highlights
          />
          <TimelineHighlightsDrawer
            open={drawerOpen}
            onClose={() => {}}
            ticks={ticks}
            onJump={() => {}}
            onPreview={hook.loadPreview}
            onPreviews={hook.loadDrawerPreviews}
            previewAt={hook.previewAt}
            onResetPreviews={hook.resetDrawerPreviews}
            reset="scope-railkeep"
          />
        </>
      );
    }

    vi.useFakeTimers();
    try {
      act(() => root.render(<CombinedRailAndDrawerHost drawerOpen={false} />));
      act(() => vi.advanceTimersByTime(50));

      const buckets = [...host.querySelectorAll<HTMLButtonElement>("button[data-bucket]")];
      expect(buckets.length).toBeGreaterThan(12);
      act(() => buckets[12].dispatchEvent(new MouseEvent("mouseover", { bubbles: true, relatedTarget: document.body })));
      act(() => vi.advanceTimersByTime(M.bucketRestMs));

      // Rail merged-stretch card requests 3 ordinary turns and fails.
      expect(previewRequests.calls).toHaveLength(1);
      const railReq = previewRequests.calls[0];
      expect(railReq.ids).toHaveLength(3);
      const railPositions = railReq.ids.map((id) => inputs.findIndex((inp) => inp.id === id));

      await act(async () => {
        railReq.reject(new Error("rail transient 503"));
      });
      for (const pos of railPositions) {
        expect(hook.previewAt(pos)?.failed).toBe(true);
        expect(hook.previewAt(pos)?.loading).toBe(false);
      }
      expect(host.querySelector("[data-nav-bucket-retry]")).not.toBeNull();
      expect(host.querySelector("[data-nav-bucket-skeleton]")).toBeNull();

      // Open drawer while the merged-stretch rail card stays open: rail failures must remain intact.
      act(() => root.render(<CombinedRailAndDrawerHost drawerOpen />));
      for (const pos of railPositions) {
        expect(hook.previewAt(pos)?.failed).toBe(true);
        expect(hook.previewAt(pos)?.loading).toBe(false);
      }
      expect(host.querySelector("[data-nav-bucket-retry]")).not.toBeNull();
      expect(host.querySelector("[data-nav-bucket-skeleton]")).toBeNull();

      // Drawer starts its own read for important turns (indices 1 and 2) and fails.
      expect(previewRequests.calls).toHaveLength(2);
      expect(previewRequests.calls[1].ids).toEqual(["railkeep-u2#0", "railkeep-u3#0"]);
      await act(async () => {
        previewRequests.calls[1].reject(new Error("drawer transient 503"));
      });
      expect(hook.previewAt(1)?.failed).toBe(true);
      expect(hook.previewAt(2)?.failed).toBe(true);

      // Close drawer: drawer-owned failures clear, while rail-owned failures stay failed (never stuck in permanent skeleton).
      act(() => root.render(<CombinedRailAndDrawerHost drawerOpen={false} />));
      expect(hook.previewAt(1)?.failed).toBe(false);
      expect(hook.previewAt(2)?.failed).toBe(false);
      for (const pos of railPositions) {
        expect(hook.previewAt(pos)?.failed).toBe(true);
        expect(hook.previewAt(pos)?.loading).toBe(false);
      }
      expect(host.querySelector("[data-nav-bucket-retry]")).not.toBeNull();
      expect(host.querySelector("[data-nav-bucket-skeleton]")).toBeNull();

      // Clicking the rail card Retry button still recovers the merged stretch cleanly.
      act(() => host.querySelector<HTMLButtonElement>("[data-nav-bucket-retry]")!.click());
      expect(previewRequests.calls).toHaveLength(3);
      expect(previewRequests.calls[2].ids).toEqual(railReq.ids);
      await act(async () => {
        previewRequests.calls[2].resolve(
          railPositions.map((pos, idx) => ({ ...inputs[pos], preview: `Recovered rail ${idx + 1}` })),
        );
      });
      expect(host.querySelector("[data-nav-bucket-retry]")).toBeNull();
      expect(host.querySelector("[data-nav-bucket-preview]")?.textContent).toContain("Recovered rail 1");

      // Reopening the drawer still performs a fresh read for previously failed drawer turns.
      act(() => root.render(<CombinedRailAndDrawerHost drawerOpen />));
      expect(previewRequests.calls).toHaveLength(4);
      expect(previewRequests.calls[3].ids).toEqual(["railkeep-u2#0", "railkeep-u3#0"]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("allows immediate per-row retry of a failed early bulk chunk while later chunks are still in flight", async () => {
    const { index, ticks } = makeBulkFixture("midchunk", "hist-midchunk");
    act(() => root.render(<DrawerPreviewHost scope="scope-midchunk" index={index} ticks={ticks} open />));
    await act(async () => { previewRequests.calls[0].reject(new Error("offline")); });
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="starred"]')!.click());
    await act(async () => { previewRequests.calls[1].reject(new Error("offline")); });
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="important"]')!.click());
    expect(host.querySelectorAll("[data-drawer-turn-failed]")).toHaveLength(24);

    // Start 24-item bulk retry -> chunk 1 (16 items) fires first.
    act(() => host.querySelector<HTMLButtonElement>("[data-drawer-retry-failed]")!.click());
    expect(previewRequests.calls).toHaveLength(3);
    const chunk1 = previewRequests.calls[2];
    expect(chunk1.ids).toHaveLength(MAX_INPUT_PREVIEWS);

    // Chunk 1 fails while chunk 2 (remaining 8 items) immediately starts and stays in flight.
    await act(async () => {
      chunk1.reject(new Error("chunk 1 failed"));
    });
    expect(previewRequests.calls).toHaveLength(4);
    const chunk2 = previewRequests.calls[3];
    expect(chunk2.ids).toHaveLength(24 - MAX_INPUT_PREVIEWS);

    // Clicking an exposed chunk-1 row Retry button while chunk 2 is still in flight must NOT be a no-op.
    const row1Retry = host.querySelector<HTMLButtonElement>('[data-drawer-preview-retry="seg:midchunk-u1#0"]')!;
    expect(row1Retry).not.toBeNull();
    expect(row1Retry.disabled).toBe(false);
    act(() => {
      row1Retry.click();
      // Rapid double-click on the same row must still be deduplicated.
      row1Retry.click();
    });
    expect(previewRequests.calls).toHaveLength(5);
    const row1Req = previewRequests.calls[4];
    expect(row1Req.ids).toEqual(["midchunk-u1#0"]);

    // When chunk 2 finishes while row 1 retry is still in flight, row 1 stays tracked until its own request settles.
    await act(async () => {
      chunk2.resolve(index.inputs.slice(MAX_INPUT_PREVIEWS, 24).map((inp, idx) => ({ ...inp, preview: `Chunk2 ok ${idx + 1}` })));
    });
    expect(host.querySelector('[data-drawer-turn="seg:midchunk-u17#0"]')?.textContent).toContain("Chunk2 ok 1");
    expect(host.querySelector('[data-drawer-turn-loading="seg:midchunk-u1#0"]')).not.toBeNull();

    // Resolving row 1's own retry request recovers row 1 cleanly.
    await act(async () => {
      row1Req.resolve([{ ...index.inputs[0], preview: "Recovered row 1 during chunk 2" }]);
    });
    expect(host.querySelector('[data-drawer-turn="seg:midchunk-u1#0"]')?.textContent).toContain("Recovered row 1 during chunk 2");
    expect(host.querySelector('[data-drawer-preview-retry="seg:midchunk-u1#0"]')).toBeNull();

    // Token isolation: when an older bulk run settles after a row already started a newer retry,
    // the older run's finally block must not clear the newer retry's in-flight lock.
    const iso = makeFixture("iso", "hist-iso");
    const deferredReads: { resolve: () => void }[] = [];
    const failedState = new Set<number>([1, 2]);
    let clearFailedOnStart = true;
    const customPreviews = vi.fn((indexes: readonly number[]) => {
      if (clearFailedOnStart) {
        for (const idx of indexes) failedState.delete(idx);
      }
      return new Promise<void>((resolve) => {
        deferredReads.push({ resolve });
      });
    });
    const customPreviewAt = (at: number) => ({
      excerpt: undefined,
      loading: !failedState.has(at),
      failed: failedState.has(at),
      settled: false,
    });
    const renderIso = () => {
      act(() => root.render(
        <TimelineHighlightsDrawer
          open
          onClose={() => {}}
          ticks={iso.ticks}
          onJump={() => {}}
          onPreviews={customPreviews}
          previewAt={customPreviewAt}
          reset="iso-token"
        />,
      ));
    };
    renderIso();
    // Start a bulk retry for both failed rows (run 1): transitions both rows to loading.
    act(() => host.querySelector<HTMLButtonElement>("[data-drawer-retry-failed]")!.click());
    expect(customPreviews).toHaveBeenCalledTimes(1);
    // Chunk 1 settles index 1 as failed while run 1's second chunk is still pending.
    failedState.add(1);
    renderIso();
    // User starts run 2 for index 1 while run 1 is still pending (keep button visible while async state catches up).
    clearFailedOnStart = false;
    const isoRowRetry = host.querySelector<HTMLButtonElement>('[data-drawer-preview-retry="seg:iso-u2#0"]')!;
    act(() => isoRowRetry.click());
    expect(customPreviews).toHaveBeenCalledTimes(2);
    // Now run 1 finishes while run 2 is still in flight: run 1's finally must NOT clear run 2's in-flight lock.
    await act(async () => {
      deferredReads[0].resolve();
    });
    act(() => isoRowRetry.click());
    expect(customPreviews).toHaveBeenCalledTimes(2);
    // Once run 2 finishes, index 1 is released and can be retried again.
    await act(async () => {
      deferredReads[1].resolve();
    });
    act(() => isoRowRetry.click());
    expect(customPreviews).toHaveBeenCalledTimes(3);
  });

  it("applies the invisible touch-hit 44x44 target expansion to both banner and per-row retry buttons", async () => {
    const { index, ticks } = makeFixture("touch", "hist-touch");
    act(() => root.render(<DrawerPreviewHost scope="scope-touch" index={index} ticks={ticks} open />));
    await act(async () => {
      previewRequests.calls[0].reject(new Error("offline"));
    });

    const bannerRetry = host.querySelector<HTMLButtonElement>("[data-drawer-retry-failed]")!;
    expect(bannerRetry).not.toBeNull();
    expect(bannerRetry.classList.contains("nav-hl-bucket-expand")).toBe(true);
    expect(bannerRetry.classList.contains("touch-hit")).toBe(true);

    const rowRetries = [...host.querySelectorAll<HTMLButtonElement>("[data-drawer-preview-retry]")];
    expect(rowRetries).toHaveLength(2);
    for (const btn of rowRetries) {
      expect(btn.classList.contains("nav-hl-bucket-expand")).toBe(true);
      expect(btn.classList.contains("touch-hit")).toBe(true);
    }

    const stylesCss = readFileSync(resolve(import.meta.dirname, "../../styles.css"), "utf8");
    expect(stylesCss).toContain("@utility touch-hit");
    expect(stylesCss).toContain("calc(50% - 22px)");
    const navRailCss = readFileSync(resolve(import.meta.dirname, "./nav-rail.css"), "utf8");
    const expandRule = navRailCss.match(/\.nav-hl-bucket-expand\s*\{[^}]*\}/)?.[0] ?? "";
    expect(expandRule).not.toContain("position:");
  });
});
