// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { runMbt, type MbtModel } from "../../test/mbt-engine";
import { useEscapeClose } from "../../ui/overlay";
import { AnchoredPopover } from "./AnchoredPopover";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

function mockRect(el: HTMLElement, rect: { left: number; top: number; width: number; height: number }) {
  vi.spyOn(el, "getBoundingClientRect").mockReturnValue({
    left: rect.left,
    top: rect.top,
    right: rect.left + rect.width,
    bottom: rect.top + rect.height,
    width: rect.width,
    height: rect.height,
    x: rect.left,
    y: rect.top,
    toJSON: () => ({}),
  });
}

beforeEach(() => {
  vi.stubGlobal("matchMedia", () => ({
    matches: false,
    media: "",
    addEventListener() {},
    removeEventListener() {},
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("AnchoredPopover", () => {
  it("does not steal Escape or register outside pointerdown while open with a null anchor", () => {
    const outerClose = vi.fn();
    const popClose = vi.fn();

    function Wrapper() {
      useEscapeClose(true, outerClose);
      return (
        <AnchoredPopover open anchor={null} onClose={popClose} label="Options" testId="pop">
          <div>Body</div>
        </AnchoredPopover>
      );
    }

    act(() => root.render(<Wrapper />));
    expect(document.body.querySelector('[data-testid="pop"]')).toBeNull();

    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(popClose).not.toHaveBeenCalled();
    expect(outerClose).toHaveBeenCalledTimes(1);

    act(() => {
      window.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
    });
    expect(popClose).not.toHaveBeenCalled();
  });

  it("repositions on external container scroll while ignoring scroll inside the popover, and closes when anchor disconnects", () => {
    const scroller = document.createElement("div");
    const anchor = document.createElement("button");
    scroller.append(anchor);
    document.body.append(scroller);

    let anchorTop = 300;
    vi.spyOn(anchor, "getBoundingClientRect").mockImplementation(() => ({
      left: 40,
      top: anchorTop,
      right: 140,
      bottom: anchorTop + 32,
      width: 100,
      height: 32,
      x: 40,
      y: anchorTop,
      toJSON: () => ({}),
    }));

    const onClose = vi.fn();
    act(() => {
      root.render(
        <AnchoredPopover open anchor={anchor} onClose={onClose} label="Folder" side="bottom" testId="pop">
          <div>Content</div>
        </AnchoredPopover>,
      );
    });

    const pop = document.body.querySelector<HTMLDivElement>('[data-testid="pop"]')!;
    expect(pop.style.top).toBe("340px");

    // Scroll external container: fixed popover must track the anchor's new viewport coordinates.
    anchorTop = 220;
    act(() => {
      scroller.dispatchEvent(new Event("scroll", { bubbles: false }));
    });
    expect(pop.style.top).toBe("260px");

    // Preserve internal scrollTop when repositioning on resize.
    pop.scrollTop = 72;
    act(() => {
      window.dispatchEvent(new Event("resize"));
    });
    expect(pop.scrollTop).toBe(72);

    // If anchor disconnects from the DOM while open, close rather than jumping to (8, 8).
    anchor.remove();
    act(() => {
      window.dispatchEvent(new Event("resize"));
    });
    expect(onClose).toHaveBeenCalledTimes(1);

    scroller.remove();
  });

  it("ignores pointerdown inside nested portaled modal dialogs and alertdialogs", () => {
    const anchor = document.createElement("button");
    document.body.append(anchor);
    mockRect(anchor, { left: 20, top: 200, width: 80, height: 30 });
    const modal = document.createElement("div");
    modal.setAttribute("role", "dialog");
    modal.setAttribute("aria-modal", "true");
    const modalBtn = document.createElement("button");
    modal.append(modalBtn);
    document.body.append(modal);

    const onClose = vi.fn();
    act(() => {
      root.render(
        <AnchoredPopover open anchor={anchor} onClose={onClose} label="Options" testId="pop">
          <div>Content</div>
        </AnchoredPopover>,
      );
    });

    act(() => {
      modalBtn.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
    });
    expect(onClose).not.toHaveBeenCalled();

    // Outside click outside any modal still closes the popover.
    const outside = document.createElement("div");
    document.body.append(outside);
    act(() => {
      outside.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
    });
    expect(onClose).toHaveBeenCalledTimes(1);

    anchor.remove();
    modal.remove();
    outside.remove();
  });

  it("maintains Escape, outside-click, scroll-tracking, and disconnect invariants across bounded seeded MBT interleavings", () => {
    type Action =
      | { kind: "set_open"; open: boolean }
      | { kind: "set_anchor"; mode: "null" | "connected" | "disconnected" }
      | { kind: "scroll_external"; top: number }
      | { kind: "escape" }
      | { kind: "click"; target: "inside" | "modal" | "outside" };

    interface State {
      open: boolean;
      anchorMode: "null" | "connected" | "disconnected";
      anchorTop: number;
      outerEscapes: number;
      popCloses: number;
    }

    const scroller = document.createElement("div");
    const anchor = document.createElement("button");
    const detachedAnchor = document.createElement("button");
    scroller.append(anchor);
    const modal = document.createElement("div");
    modal.setAttribute("role", "alertdialog");
    const modalBtn = document.createElement("button");
    modal.append(modalBtn);
    const outside = document.createElement("div");
    document.body.append(scroller, modal, outside);

    let anchorTop = 260;
    vi.spyOn(anchor, "getBoundingClientRect").mockImplementation(() => ({
      left: 30,
      top: anchorTop,
      right: 130,
      bottom: anchorTop + 30,
      width: 100,
      height: 30,
      x: 30,
      y: anchorTop,
      toJSON: () => ({}),
    }));

    let outerEscapes = 0;
    let popCloses = 0;

    function Scene({ open, anchorProp }: { open: boolean; anchorProp: HTMLElement | null }) {
      useEscapeClose(true, () => { outerEscapes++; });
      return (
        <AnchoredPopover open={open} anchor={anchorProp} onClose={() => { popCloses++; }} label="MBT" side="bottom" testId="mbt-pop">
          <button type="button" data-testid="mbt-inside">Inside</button>
        </AnchoredPopover>
      );
    }

    function renderState(open: boolean, anchorMode: "null" | "connected" | "disconnected") {
      const anchorProp = anchorMode === "null" ? null : anchorMode === "connected" ? anchor : detachedAnchor;
      act(() => root.render(<Scene open={open} anchorProp={anchorProp} />));
    }

    const model: MbtModel<State, Action, { rendered: boolean; top: string; outerEscapes: number; popCloses: number }> = {
      name: "anchored-popover-lifecycle",
      initial: () => {
        outerEscapes = 0;
        popCloses = 0;
        anchorTop = 260;
        renderState(false, "connected");
        return { open: false, anchorMode: "connected", anchorTop: 260, outerEscapes: 0, popCloses: 0 };
      },
      actions: (state, rng) => [
        { kind: "set_open", open: !state.open },
        { kind: "set_anchor", mode: rng.pick(["null", "connected", "disconnected"] as const) },
        { kind: "scroll_external", top: rng.pick([180, 260, 340]) },
        { kind: "escape" },
        { kind: "click", target: rng.pick(["inside", "modal", "outside"] as const) },
      ],
      step: (state, action) => {
        const next = { ...state };
        const visibleBefore = state.open && state.anchorMode !== "null";
        if (action.kind === "set_open") {
          next.open = action.open;
          renderState(next.open, next.anchorMode);
          if (!state.open && next.open && next.anchorMode === "disconnected") next.popCloses++;
        } else if (action.kind === "set_anchor") {
          const changed = action.mode !== state.anchorMode;
          next.anchorMode = action.mode;
          renderState(next.open, next.anchorMode);
          if (changed && next.open && next.anchorMode === "disconnected") next.popCloses++;
        } else if (action.kind === "scroll_external") {
          anchorTop = action.top;
          next.anchorTop = action.top;
          act(() => { scroller.dispatchEvent(new Event("scroll", { bubbles: false })); });
          if (visibleBefore && state.anchorMode === "disconnected") next.popCloses++;
        } else if (action.kind === "escape") {
          act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })); });
          if (visibleBefore) next.popCloses++;
          else next.outerEscapes++;
        } else if (action.kind === "click") {
          const targetEl = action.target === "inside"
            ? document.body.querySelector<HTMLElement>('[data-testid="mbt-inside"]') ?? outside
            : action.target === "modal"
              ? modalBtn
              : outside;
          act(() => { targetEl.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true })); });
          if (visibleBefore && action.target === "outside") next.popCloses++;
        }
        const pop = document.body.querySelector<HTMLDivElement>('[data-testid="mbt-pop"]');
        return {
          state: next,
          observed: { rendered: Boolean(pop), top: pop?.style.top ?? "", outerEscapes, popCloses },
        };
      },
      invariants: ({ stateAfter, observed }) => {
        const errors: string[] = [];
        const expectedVisible = stateAfter.open && stateAfter.anchorMode !== "null";
        if (observed.rendered !== expectedVisible) {
          errors.push(`rendered mismatch: observed=${observed.rendered} expected=${expectedVisible}`);
        }
        if (observed.outerEscapes !== stateAfter.outerEscapes) {
          errors.push(`outerEscapes mismatch: observed=${observed.outerEscapes} expected=${stateAfter.outerEscapes}`);
        }
        if (observed.popCloses !== stateAfter.popCloses) {
          errors.push(`popCloses mismatch: observed=${observed.popCloses} expected=${stateAfter.popCloses}`);
        }
        if (expectedVisible && stateAfter.anchorMode === "connected") {
          const expectedTop = `${stateAfter.anchorTop + 30 + 8}px`;
          if (observed.top !== expectedTop) {
            errors.push(`popover top mismatch: observed=${observed.top} expected=${expectedTop}`);
          }
        }
        return errors;
      },
    };

    try {
      for (const seed of [19, 31, 47, 67, 83, 103]) {
        const result = runMbt(model, seed, { steps: 24 });
        expect(result.ok, result.violation?.invariant).toBe(true);
      }
    } finally {
      scroller.remove();
      modal.remove();
      outside.remove();
    }
  });
});
