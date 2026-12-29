// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { runMbt, type MbtModel } from "../../test/mbt-engine";
import {
  DRAG_THRESHOLD_PX,
  outlineDropAt,
  useOutlineDrag,
  type OutlineDragOptions,
  type OutlineDragState,
  type OutlineDragSubject,
} from "./outline-drag";
import type { OutlineDrop } from "./outline-move";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

function pointerEvent(type: string, init: Partial<PointerEventInit> & { pointerId?: number; pointerType?: string; buttons?: number; button?: number; clientX?: number; clientY?: number } = {}) {
  const ev = new MouseEvent(type, {
    bubbles: true,
    cancelable: true,
    button: init.button ?? 0,
    buttons: init.buttons ?? (type === "pointerup" || type === "pointercancel" ? 0 : 1),
    clientX: init.clientX ?? 0,
    clientY: init.clientY ?? 0,
  });
  Object.defineProperty(ev, "pointerId", { value: init.pointerId ?? 1 });
  Object.defineProperty(ev, "pointerType", { value: init.pointerType ?? "mouse" });
  return ev as unknown as PointerEvent;
}

function mountHarness(opts: OutlineDragOptions) {
  let latestDrag: OutlineDragState | null = null;
  let currentOpts = opts;
  function Harness({ options }: { options: OutlineDragOptions }) {
    const { drag, handleDown, handleKey } = useOutlineDrag(options);
    latestDrag = drag;
    return (
      <div>
        <button
          type="button"
          data-testid="handle-a"
          onPointerDown={handleDown({ id: "a", title: "Item A", group: false })}
          onKeyDown={handleKey({ id: "a", title: "Item A", group: false })}
        >
          drag
        </button>
        <div data-outline-drop="row" data-outline-drop-id="b" data-testid="row-b">Row B</div>
      </div>
    );
  }
  act(() => root.render(<Harness options={currentOpts} />));
  return {
    get drag() {
      return latestDrag;
    },
    update(next: OutlineDragOptions) {
      currentOpts = next;
      act(() => root.render(<Harness options={currentOpts} />));
    },
    handle: () => host.querySelector<HTMLButtonElement>('[data-testid="handle-a"]')!,
    rowB: () => host.querySelector<HTMLDivElement>('[data-testid="row-b"]')!,
  };
}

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

describe("outlineDropAt", () => {
  it("rejects unrecognized data-outline-drop kinds instead of treating them as rows", () => {
    const el = document.createElement("div");
    el.dataset.outlineDrop = "invalid-kind";
    el.dataset.outlineDropId = "b";
    host.append(el);
    const fakeDoc = { elementFromPoint: () => el } as unknown as Document;
    expect(outlineDropAt(10, 10, { id: "a", title: "A", group: false }, fakeDoc)).toBeNull();
  });
});

describe("useOutlineDrag", () => {
  it("cancels an active drag on window blur and allows a subsequent drag to start", () => {
    const onDrop = vi.fn();
    const h = mountHarness({ canDrop: () => true, onDrop, onStep: vi.fn() });
    const rowB = h.rowB();
    vi.spyOn(rowB, "getBoundingClientRect").mockReturnValue({
      top: 0, bottom: 40, left: 0, right: 200, width: 200, height: 40, x: 0, y: 0, toJSON: () => ({}),
    });
    document.elementFromPoint = vi.fn(() => rowB);

    act(() => {
      h.handle().dispatchEvent(pointerEvent("pointerdown", { pointerId: 1, clientX: 10, clientY: 10 }));
      window.dispatchEvent(pointerEvent("pointermove", { pointerId: 1, clientX: 10, clientY: 10 + DRAG_THRESHOLD_PX + 2, buttons: 1 }));
    });
    expect(h.drag).not.toBeNull();

    // Window loses focus mid-drag: drag must cancel cleanly rather than staying stuck.
    act(() => {
      window.dispatchEvent(new Event("blur"));
    });
    expect(h.drag).toBeNull();
    expect(onDrop).not.toHaveBeenCalled();

    // A fresh drag must work immediately afterward.
    act(() => {
      h.handle().dispatchEvent(pointerEvent("pointerdown", { pointerId: 2, clientX: 10, clientY: 10 }));
      window.dispatchEvent(pointerEvent("pointermove", { pointerId: 2, clientX: 10, clientY: 30, buttons: 1 }));
    });
    expect(h.drag).not.toBeNull();
    act(() => {
      window.dispatchEvent(pointerEvent("pointerup", { pointerId: 2, clientX: 10, clientY: 30 }));
    });
    expect(onDrop).toHaveBeenCalledTimes(1);
  });

  it("cancels a mouse drag when pointermove reports buttons === 0 after a missed pointerup", () => {
    const onDrop = vi.fn();
    const h = mountHarness({ canDrop: () => true, onDrop, onStep: vi.fn() });
    const rowB = h.rowB();
    vi.spyOn(rowB, "getBoundingClientRect").mockReturnValue({
      top: 0, bottom: 40, left: 0, right: 200, width: 200, height: 40, x: 0, y: 0, toJSON: () => ({}),
    });
    document.elementFromPoint = vi.fn(() => rowB);

    act(() => {
      h.handle().dispatchEvent(pointerEvent("pointerdown", { pointerId: 1, pointerType: "mouse", clientX: 10, clientY: 10, buttons: 1 }));
      window.dispatchEvent(pointerEvent("pointermove", { pointerId: 1, pointerType: "mouse", clientX: 10, clientY: 25, buttons: 1 }));
    });
    expect(h.drag).not.toBeNull();

    act(() => {
      window.dispatchEvent(pointerEvent("pointermove", { pointerId: 1, pointerType: "mouse", clientX: 10, clientY: 35, buttons: 0 }));
    });
    expect(h.drag).toBeNull();
    expect(onDrop).not.toHaveBeenCalled();
  });

  it("re-checks canDrop on pointerup so stale drops invalidated mid-drag do not fire onDrop", () => {
    let allow = true;
    const onDrop = vi.fn();
    const h = mountHarness({ canDrop: () => allow, onDrop, onStep: vi.fn() });
    const rowB = h.rowB();
    vi.spyOn(rowB, "getBoundingClientRect").mockReturnValue({
      top: 0, bottom: 40, left: 0, right: 200, width: 200, height: 40, x: 0, y: 0, toJSON: () => ({}),
    });
    document.elementFromPoint = vi.fn(() => rowB);

    act(() => {
      h.handle().dispatchEvent(pointerEvent("pointerdown", { pointerId: 1, clientX: 10, clientY: 10, buttons: 1 }));
      window.dispatchEvent(pointerEvent("pointermove", { pointerId: 1, clientX: 10, clientY: 30, buttons: 1 }));
    });
    expect(h.drag?.drop).toEqual({ kind: "after", target: "b" });

    // Outline state changes mid-drag (e.g. target deleted or view switched to Cleared).
    allow = false;
    act(() => {
      window.dispatchEvent(pointerEvent("pointerup", { pointerId: 1, clientX: 10, clientY: 30 }));
    });
    expect(h.drag).toBeNull();
    expect(onDrop).not.toHaveBeenCalled();
  });

  it("preserves drag lifecycle invariants across bounded seeded MBT pointer/focus/permission interleavings", () => {
    type Action =
      | { kind: "down"; pointerId: number }
      | { kind: "move"; pointerId: number; y: number; buttons: number; pointerType: "mouse" | "touch" }
      | { kind: "up"; pointerId: number }
      | { kind: "cancel"; pointerId: number }
      | { kind: "blur" }
      | { kind: "escape" }
      | { kind: "toggle_allow"; allow: boolean };

    interface State {
      livePointer: number | null;
      active: boolean;
      drop: OutlineDrop | null;
      allow: boolean;
      dropsFired: number;
    }

    let allow = true;
    const drops: { subject: OutlineDragSubject; drop: OutlineDrop }[] = [];
    const h = mountHarness({
      canDrop: () => allow,
      onDrop: (subject, drop) => drops.push({ subject, drop }),
      onStep: vi.fn(),
    });
    const rowB = h.rowB();
    vi.spyOn(rowB, "getBoundingClientRect").mockReturnValue({
      top: 0, bottom: 40, left: 0, right: 200, width: 200, height: 40, x: 0, y: 0, toJSON: () => ({}),
    });
    document.elementFromPoint = vi.fn(() => rowB);

    const model: MbtModel<State, Action, { drag: OutlineDragState | null; dropsCount: number }> = {
      name: "outline-drag-lifecycle",
      initial: () => {
        allow = true;
        drops.length = 0;
        act(() => window.dispatchEvent(new Event("blur")));
        return { livePointer: null, active: false, drop: null, allow: true, dropsFired: 0 };
      },
      actions: (state, rng) => {
        const pid = state.livePointer ?? rng.pick([1, 2]);
        return [
          { kind: "down", pointerId: rng.pick([1, 2]) },
          { kind: "move", pointerId: pid, y: rng.pick([11, 28, 35]), buttons: rng.pick([0, 1]), pointerType: rng.pick(["mouse", "touch"]) },
          { kind: "up", pointerId: pid },
          { kind: "cancel", pointerId: pid },
          { kind: "blur" },
          { kind: "escape" },
          { kind: "toggle_allow", allow: !state.allow },
        ];
      },
      step: (state, action) => {
        let next = { ...state };
        if (action.kind === "toggle_allow") {
          allow = action.allow;
          next.allow = action.allow;
        } else if (action.kind === "down") {
          act(() => {
            h.handle().dispatchEvent(pointerEvent("pointerdown", { pointerId: action.pointerId, clientX: 10, clientY: 10, buttons: 1 }));
          });
          if (state.livePointer === null) {
            next = { ...next, livePointer: action.pointerId, active: false, drop: null };
          }
        } else if (action.kind === "move") {
          act(() => {
            window.dispatchEvent(pointerEvent("pointermove", {
              pointerId: action.pointerId,
              pointerType: action.pointerType,
              clientX: 10,
              clientY: action.y,
              buttons: action.buttons,
            }));
          });
          if (state.livePointer === action.pointerId) {
            if (action.pointerType === "mouse" && action.buttons === 0) {
              next = { ...next, livePointer: null, active: false, drop: null };
            } else if (state.active || Math.abs(action.y - 10) >= DRAG_THRESHOLD_PX) {
              const drop: OutlineDrop | null = allow ? { kind: action.y < 20 ? "before" : "after", target: "b" } : null;
              next = { ...next, active: true, drop };
            }
          }
        } else if (action.kind === "up") {
          act(() => {
            window.dispatchEvent(pointerEvent("pointerup", { pointerId: action.pointerId, clientX: 10, clientY: 30, buttons: 0 }));
          });
          if (state.livePointer === action.pointerId) {
            const shouldDrop = state.active && state.drop !== null && state.allow;
            next = { ...next, livePointer: null, active: false, drop: null, dropsFired: state.dropsFired + (shouldDrop ? 1 : 0) };
          }
        } else if (action.kind === "cancel") {
          act(() => {
            window.dispatchEvent(pointerEvent("pointercancel", { pointerId: action.pointerId }));
          });
          if (state.livePointer === action.pointerId) {
            next = { ...next, livePointer: null, active: false, drop: null };
          }
        } else if (action.kind === "blur") {
          act(() => {
            window.dispatchEvent(new Event("blur"));
          });
          next = { ...next, livePointer: null, active: false, drop: null };
        } else if (action.kind === "escape") {
          act(() => {
            window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
          });
          next = { ...next, livePointer: null, active: false, drop: null };
        }
        return { state: next, observed: { drag: h.drag, dropsCount: drops.length } };
      },
      invariants: ({ stateAfter, observed }) => {
        const errors: string[] = [];
        const expectedActive = stateAfter.livePointer !== null && stateAfter.active;
        if (Boolean(observed.drag) !== expectedActive) {
          errors.push(`drag active mismatch: observed=${Boolean(observed.drag)} expected=${expectedActive}`);
        }
        if (observed.dropsCount !== stateAfter.dropsFired) {
          errors.push(`dropsCount mismatch: observed=${observed.dropsCount} expected=${stateAfter.dropsFired}`);
        }
        return errors;
      },
    };

    for (const seed of [17, 29, 43, 61, 79, 97]) {
      const result = runMbt(model, seed, { steps: 30 });
      expect(result.ok, result.violation?.invariant).toBe(true);
    }
  });
});
