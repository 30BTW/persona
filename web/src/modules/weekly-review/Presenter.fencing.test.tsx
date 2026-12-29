// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { WeeklyReview } from "../../lib/weekly-review-wire";
import { createPrng } from "../../test/mbt-engine";
import { Presenter } from "./Presenter";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeReview(id: string, pageCount: number): WeeklyReview {
  return {
    id,
    state: "ready",
    title: `Review ${id}`,
    from: "2026-11-28T00:00:00Z",
    to: "2026-12-05T00:00:00Z",
    pages: Array.from({ length: pageCount }, (_, i) => ({
      kind: i === 0 ? "summary" : "highlights",
      title: `Slide ${id}-${i + 1}`,
      lead: `Lead ${id}-${i + 1}`,
      items: [{ text: `Item ${id}-${i + 1}` }],
      measures: [{ label: "Done", value: i + 1, unit: "todos" }],
    })),
  } as unknown as WeeklyReview;
}

function pointerEvent(type: string, opts: { pointerId: number; clientX: number; clientY: number }): Event {
  const ev = new Event(type, { bubbles: true, cancelable: true }) as Event & {
    pointerId: number;
    clientX: number;
    clientY: number;
  };
  Object.defineProperties(ev, {
    pointerId: { value: opts.pointerId },
    clientX: { value: opts.clientX },
    clientY: { value: opts.clientY },
  });
  return ev;
}

describe("Presenter bounds, fullscreen resilience, and swipe fencing", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.restoreAllMocks();
  });

  it("clamps index across deck shrinks and out-of-range shownPage so counter, dots, and Prev/Next stay valid", () => {
    const rev8 = makeReview("r-shrink", 8);
    act(() => root.render(<Presenter review={rev8} />));

    // Jump to page 7 (index 6).
    const dots8 = host.querySelectorAll<HTMLButtonElement>("[role=tab]");
    act(() => dots8[6]!.click());
    expect(host.textContent).toContain(t("weekly-review.page_of", { n: 7, total: 8 }));

    // Same review reloads with only 3 pages (indices 0..2).
    const rev3 = makeReview("r-shrink", 3);
    act(() => root.render(<Presenter review={rev3} />));

    // Counter must say "3 / 3" (never "7 / 3"), last dot selected, Next disabled, Prev moves to page 2!
    expect(host.textContent).toContain(t("weekly-review.page_of", { n: 3, total: 3 }));
    const dots3 = host.querySelectorAll<HTMLButtonElement>("[role=tab]");
    expect(dots3).toHaveLength(3);
    expect(dots3[2]!.getAttribute("aria-selected")).toBe("true");
    const nextBtn = host.querySelector<HTMLButtonElement>(`[aria-label="${t("weekly-review.next")}"]`)!;
    const prevBtn = host.querySelector<HTMLButtonElement>(`[aria-label="${t("weekly-review.previous")}"]`)!;
    expect(nextBtn.disabled).toBe(true);
    expect(prevBtn.disabled).toBe(false);

    // One click on Previous must immediately move from page 3 to page 2 (not stay stuck on page 3!).
    act(() => prevBtn.click());
    expect(host.textContent).toContain(t("weekly-review.page_of", { n: 2, total: 3 }));
    expect(dots3[1]!.getAttribute("aria-selected")).toBe("true");

    // Controlled `page` prop exceeding last page (e.g. 99) or negative (-3) must also clamp cleanly.
    const onTurn = vi.fn();
    act(() => root.render(<Presenter review={rev3} page={99} onTurn={onTurn} />));
    expect(host.textContent).toContain(t("weekly-review.page_of", { n: 3, total: 3 }));
    expect(host.querySelector<HTMLButtonElement>(`[aria-label="${t("weekly-review.next")}"]`)!.disabled).toBe(true);
    act(() => host.querySelector<HTMLButtonElement>(`[aria-label="${t("weekly-review.previous")}"]`)!.click());
    expect(onTurn).toHaveBeenCalledWith(1);
  });

  it("resets to page 1 when switching to a different review", () => {
    act(() => root.render(<Presenter review={makeReview("week-1", 5)} />));
    act(() => host.querySelectorAll<HTMLButtonElement>("[role=tab]")[3]!.click());
    expect(host.textContent).toContain(t("weekly-review.page_of", { n: 4, total: 5 }));

    act(() => root.render(<Presenter review={makeReview("week-2", 5)} />));
    expect(host.textContent).toContain(t("weekly-review.page_of", { n: 1, total: 5 }));
    expect(host.querySelector("h2")?.textContent).toBe("Slide week-2-1");
  });

  it("swallows requestFullscreen and exitFullscreen rejections without unhandled promise rejections", async () => {
    const unhandled: unknown[] = [];
    const onUnhandled = (reason: unknown) => unhandled.push(reason);
    process.on("unhandledRejection", onUnhandled);

    const origFullEnabled = Object.getOwnPropertyDescriptor(document, "fullscreenEnabled");
    const origFullEl = Object.getOwnPropertyDescriptor(document, "fullscreenElement");
    const origExit = Object.getOwnPropertyDescriptor(document, "exitFullscreen");

    let fullscreenEl: Element | null = null;
    Object.defineProperty(document, "fullscreenEnabled", { configurable: true, get: () => true });
    Object.defineProperty(document, "fullscreenElement", { configurable: true, get: () => fullscreenEl });
    Object.defineProperty(document, "exitFullscreen", {
      configurable: true,
      value: vi.fn(() => Promise.reject(new Error("exit denied"))),
    });

    try {
      act(() => root.render(<Presenter review={makeReview("r-full", 2)} />));
      const stage = host.querySelector<HTMLDivElement>('[data-testid="weekly-review-presenter"]')!;
      stage.requestFullscreen = vi.fn(() => Promise.reject(new Error("permissions policy")));

      const fullBtn = host.querySelector<HTMLButtonElement>(`[aria-label="${t("weekly-review.full_screen")}"]`)!;
      act(() => fullBtn.click());
      for (let i = 0; i < 6; i += 1) await Promise.resolve();

      fullscreenEl = stage;
      act(() => fullBtn.click());
      for (let i = 0; i < 6; i += 1) await Promise.resolve();

      expect(unhandled).toEqual([]);
    } finally {
      process.off("unhandledRejection", onUnhandled);
      if (origFullEnabled) Object.defineProperty(document, "fullscreenEnabled", origFullEnabled);
      else delete (document as { fullscreenEnabled?: unknown }).fullscreenEnabled;
      if (origFullEl) Object.defineProperty(document, "fullscreenElement", origFullEl);
      else delete (document as { fullscreenElement?: unknown }).fullscreenElement;
      if (origExit) Object.defineProperty(document, "exitFullscreen", origExit);
      else delete (document as { exitFullscreen?: unknown }).exitFullscreen;
    }
  });

  it("clears swipe gesture on pointercancel, tracks pointerId, and ignores predominantly vertical scrolls", () => {
    act(() => root.render(<Presenter review={makeReview("r-swipe", 4)} />));
    const main = host.querySelector("main")!;

    // 1) Pointer 1 starts, then cancels (e.g. OS scroll gesture); a later pointerup from pointer 2 must NOT flip page.
    act(() => {
      main.dispatchEvent(pointerEvent("pointerdown", { pointerId: 1, clientX: 200, clientY: 100 }));
      main.dispatchEvent(pointerEvent("pointercancel", { pointerId: 1, clientX: 120, clientY: 100 }));
      main.dispatchEvent(pointerEvent("pointerup", { pointerId: 2, clientX: 80, clientY: 100 }));
    });
    expect(host.textContent).toContain(t("weekly-review.page_of", { n: 1, total: 4 }));

    // 2) Vertical scroll with slight horizontal drift (|dx|=60, |dy|=180) must NOT flip page.
    act(() => {
      main.dispatchEvent(pointerEvent("pointerdown", { pointerId: 3, clientX: 200, clientY: 100 }));
      main.dispatchEvent(pointerEvent("pointerup", { pointerId: 3, clientX: 140, clientY: 280 }));
    });
    expect(host.textContent).toContain(t("weekly-review.page_of", { n: 1, total: 4 }));

    // 3) Clean horizontal swipe from pointer 4 turns page forward to page 2.
    act(() => {
      main.dispatchEvent(pointerEvent("pointerdown", { pointerId: 4, clientX: 200, clientY: 100 }));
      main.dispatchEvent(pointerEvent("pointerup", { pointerId: 4, clientX: 100, clientY: 110 }));
    });
    expect(host.textContent).toContain(t("weekly-review.page_of", { n: 2, total: 4 }));
  });

  it("bounded seeded MBT: keeps page counter, active tab, Prev/Next disabled flags, and gestures strictly invariant across deck mutations", () => {
    const stats = {
      deckShrinks: 0,
      reviewSwitches: 0,
      cancelledSwipes: 0,
      validSwipes: 0,
      keyTurns: 0,
    };

    for (const seed of [11, 47, 91]) {
      const prng = createPrng(seed);
      let reviewId = `rev-${seed}-0`;
      let pageCount = 6;
      let reviewCounter = 0;

      const render = () => {
        act(() => root.render(<Presenter review={makeReview(reviewId, pageCount)} />));
      };

      const assertInvariants = () => {
        if (pageCount === 0) {
          expect(host.querySelectorAll("[role=tab]")).toHaveLength(0);
          return;
        }
        const counterText = host.querySelector("header [aria-live='polite']")?.textContent ?? "";
        const dots = [...host.querySelectorAll<HTMLButtonElement>("[role=tab]")];
        if (pageCount > 1) {
          expect(dots).toHaveLength(pageCount);
          const selectedIndices = dots
            .map((d, i) => (d.getAttribute("aria-selected") === "true" ? i : -1))
            .filter((i) => i >= 0);
          expect(selectedIndices).toHaveLength(1);
          const curIdx = selectedIndices[0]!;
          expect(curIdx).toBeGreaterThanOrEqual(0);
          expect(curIdx).toBeLessThan(pageCount);
          expect(counterText).toBe(t("weekly-review.page_of", { n: curIdx + 1, total: pageCount }));
          const prevBtn = host.querySelector<HTMLButtonElement>(`[aria-label="${t("weekly-review.previous")}"]`)!;
          const nextBtn = host.querySelector<HTMLButtonElement>(`[aria-label="${t("weekly-review.next")}"]`)!;
          expect(prevBtn.disabled).toBe(curIdx === 0);
          expect(nextBtn.disabled).toBe(curIdx === pageCount - 1);
        } else {
          expect(counterText).toBe(t("weekly-review.page_of", { n: 1, total: 1 }));
          expect(dots).toHaveLength(0);
        }
      };

      render();
      assertInvariants();

      for (let step = 0; step < 80; step += 1) {
        const roll = prng.int(100);
        const main = host.querySelector("main")!;
        if (roll < 30) {
          const keys = ["ArrowRight", "ArrowLeft", "Home", "End"];
          const key = keys[prng.int(keys.length)]!;
          act(() => {
            window.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true }));
          });
          stats.keyTurns += 1;
        } else if (roll < 50) {
          const prevCount = pageCount;
          pageCount = prng.int(8); // includes 0, 1, and shrinks
          if (pageCount < prevCount) stats.deckShrinks += 1;
          render();
        } else if (roll < 65) {
          reviewId = `rev-${seed}-${++reviewCounter}`;
          pageCount = 1 + prng.int(7);
          stats.reviewSwitches += 1;
          render();
        } else if (roll < 82) {
          const pid = 10 + step;
          act(() => {
            main.dispatchEvent(pointerEvent("pointerdown", { pointerId: pid, clientX: 200, clientY: 100 }));
            main.dispatchEvent(pointerEvent("pointercancel", { pointerId: pid, clientX: 100, clientY: 100 }));
          });
          stats.cancelledSwipes += 1;
        } else {
          const pid = 1000 + step;
          const dir = prng.int(2) === 0 ? -90 : 90;
          act(() => {
            main.dispatchEvent(pointerEvent("pointerdown", { pointerId: pid, clientX: 200, clientY: 100 }));
            main.dispatchEvent(pointerEvent("pointerup", { pointerId: pid, clientX: 200 + dir, clientY: 105 }));
          });
          stats.validSwipes += 1;
        }
        assertInvariants();
      }
    }

    // Anti-vacuity assertions
    expect(stats.deckShrinks).toBeGreaterThan(5);
    expect(stats.reviewSwitches).toBeGreaterThan(5);
    expect(stats.cancelledSwipes).toBeGreaterThan(5);
    expect(stats.validSwipes).toBeGreaterThan(5);
    expect(stats.keyTurns).toBeGreaterThan(10);
  });
});
