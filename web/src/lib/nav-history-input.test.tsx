// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { navHistoryShortcutHint } from "../views/NavHistoryMenu";
import { navigate } from "./router";
import { resetNavHistory } from "./nav-stack";
import {
  currentPlatform,
  dispatchNavKey,
  navHistoryAriaKeyshortcuts,
  navHistoryShortcutOfEvent,
  registerShortcut,
  type Dispatchable,
  type KeyEventLike,
} from "./shortcuts";
import { useShortcuts } from "./use-shortcuts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const key = (k: string, mods: Partial<Pick<KeyEventLike, "ctrlKey" | "metaKey" | "altKey" | "shiftKey">> = {}, extra: Partial<KeyEventLike> = {}): KeyEventLike => ({
  key: k,
  ctrlKey: false,
  metaKey: false,
  altKey: false,
  shiftKey: false,
  ...mods,
  ...extra,
});

function dispatchable(k: string, mods: Partial<Pick<KeyEventLike, "ctrlKey" | "metaKey" | "altKey" | "shiftKey">> = {}, extra: Partial<KeyEventLike> & { target?: unknown } = {}): Dispatchable & { prevented: boolean; stopped: boolean } {
  const event = {
    ...key(k, mods, extra),
    target: extra.target,
    prevented: false,
    stopped: false,
    preventDefault() { this.prevented = true; },
    stopPropagation() { this.stopped = true; },
  };
  return event;
}

describe("platform history chords", () => {
  it("uses Cmd+[ / Cmd+] on macOS and Alt+Left / Alt+Right elsewhere", () => {
    expect(navHistoryShortcutOfEvent(key("[", { metaKey: true }, { code: "BracketLeft" }), "mac")).toBe("back");
    expect(navHistoryShortcutOfEvent(key("]", { metaKey: true }, { code: "BracketRight" }), "mac")).toBe("forward");
    expect(navHistoryShortcutOfEvent(key("[", { ctrlKey: true }, { code: "BracketLeft" }), "mac")).toBeNull();
    expect(navHistoryShortcutOfEvent(key("[", { metaKey: true, altKey: true }, { code: "BracketLeft" }), "mac")).toBeNull();
    expect(navHistoryShortcutOfEvent(key("ArrowLeft", { altKey: true }, { code: "ArrowLeft" }), "other")).toBe("back");
    expect(navHistoryShortcutOfEvent(key("ArrowRight", { altKey: true }, { code: "ArrowRight" }), "other")).toBe("forward");
    expect(navHistoryShortcutOfEvent(key("ArrowLeft", { altKey: true, ctrlKey: true }, { code: "ArrowLeft" }), "other")).toBeNull();
    expect(navHistoryShortcutOfEvent(key("ArrowLeft", { altKey: true, metaKey: true }, { code: "ArrowLeft" }), "other")).toBeNull();
    expect(navHistoryShortcutOfEvent(key("ArrowLeft", { altKey: true, shiftKey: true }, { code: "ArrowLeft" }), "other")).toBeNull();
    expect(navHistoryShortcutOfEvent(key("[", { metaKey: true }, { code: "BracketLeft" }), "other")).toBeNull();
    expect(navHistoryShortcutOfEvent(key("ArrowLeft", { altKey: true }, { code: "ArrowLeft" }), "mac")).toBeNull();
  });

  it("formats the tooltip hint and aria-keyshortcuts for each platform", () => {
    expect(navHistoryShortcutHint("back", "mac")).toBe("⌘[");
    expect(navHistoryShortcutHint("forward", "mac")).toBe("⌘]");
    expect(navHistoryShortcutHint("back", "other")).toBe("Alt+←");
    expect(navHistoryShortcutHint("forward", "other")).toBe("Alt+→");
    expect(navHistoryAriaKeyshortcuts("back", "mac")).toBe("Meta+[");
    expect(navHistoryAriaKeyshortcuts("forward", "other")).toBe("Alt+ArrowRight");
  });

  it("runs the registered command on a page and consumes the chord even at a boundary", () => {
    const back = vi.fn();
    const forward = vi.fn();
    const offs = [registerShortcut("nav-back", back), registerShortcut("nav-forward", forward)];
    try {
      const macBack = dispatchable("[", { metaKey: true }, { code: "BracketLeft" });
      expect(dispatchNavKey(macBack, { platform: "mac" })).toBe(true);
      expect(back).toHaveBeenCalledOnce();
      expect(macBack.prevented).toBe(true);
      expect(macBack.stopped).toBe(true);

      const otherForward = dispatchable("ArrowRight", { altKey: true }, { code: "ArrowRight" });
      expect(dispatchNavKey(otherForward, { platform: "other" })).toBe(true);
      expect(forward).toHaveBeenCalledOnce();
      expect(otherForward.prevented).toBe(true);

      const repeated = dispatchable("[", { metaKey: true }, { code: "BracketLeft", repeat: true });
      expect(dispatchNavKey(repeated, { platform: "mac" })).toBe(true);
      expect(repeated.prevented).toBe(true);
      expect(back).toHaveBeenCalledOnce();
    } finally {
      offs.forEach((off) => off());
    }
  });

  it("stands aside for terminal, editor and input focus, composing keys, held shortcuts and open overlays", () => {
    const back = vi.fn();
    const off = registerShortcut("nav-back", back);
    try {
      const terminal = { closest: (selector: string) => (selector === ".xterm" ? {} : null) };
      const input = { closest: (selector: string) => (selector === "input, textarea, select, [contenteditable=''], [contenteditable='true']" ? {} : null) };
      const editor = { isContentEditable: true, closest: () => null };
      for (const target of [terminal, input, editor]) {
        const event = dispatchable("[", { metaKey: true }, { code: "BracketLeft", target });
        expect(dispatchNavKey(event, { platform: "mac" })).toBe(false);
        expect(event.prevented).toBe(false);
      }
      const composing = dispatchable("[", { metaKey: true }, { code: "BracketLeft", isComposing: true });
      expect(dispatchNavKey(composing, { platform: "mac" })).toBe(false);
      const overlay = dispatchable("[", { metaKey: true }, { code: "BracketLeft" });
      expect(dispatchNavKey(overlay, { platform: "mac", overlay: true })).toBe(false);
      expect(overlay.prevented).toBe(false);
      expect(back).not.toHaveBeenCalled();
    } finally {
      off();
    }
  });
});

describe("the shell's keyboard and mouse history controls", () => {
  let host: HTMLDivElement;
  let root: Root;

  function Shell({ children }: { children?: React.ReactNode }) {
    useShortcuts({ route: { name: "home" }, narrow: false, toggleDrawer: vi.fn() });
    return <main>{children}</main>;
  }

  beforeEach(() => {
    resetNavHistory();
    history.replaceState(null, "", "/");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    act(() => root.render(<Shell />));
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    resetNavHistory();
    history.replaceState(null, "", "/");
    vi.restoreAllMocks();
  });

  const pressKey = (event: KeyboardEvent, target: EventTarget = window) => {
    act(() => { target.dispatchEvent(event); });
    return event;
  };

  it("runs Back and Forward from the platform chords on a page, but never from a text field or terminal", () => {
    navigate("/overview");
    navigate("/inbox");
    const go = vi.spyOn(history, "go");
    const mac = currentPlatform() === "mac";
    const backEvent = mac
      ? new KeyboardEvent("keydown", { key: "[", code: "BracketLeft", metaKey: true, bubbles: true, cancelable: true })
      : new KeyboardEvent("keydown", { key: "ArrowLeft", code: "ArrowLeft", altKey: true, bubbles: true, cancelable: true });
    pressKey(backEvent);
    expect(backEvent.defaultPrevented).toBe(true);
    expect(go).toHaveBeenLastCalledWith(-1);

    const input = document.createElement("input");
    host.append(input);
    const fromInput = new KeyboardEvent("keydown", { key: mac ? "]" : "ArrowRight", code: mac ? "BracketRight" : "ArrowRight", ...(mac ? { metaKey: true } : { altKey: true }), bubbles: true, cancelable: true });
    act(() => { input.dispatchEvent(fromInput); });
    expect(fromInput.defaultPrevented).toBe(false);
    expect(go).toHaveBeenCalledTimes(1);

    const terminal = document.createElement("div");
    terminal.className = "xterm";
    const textarea = document.createElement("textarea");
    terminal.append(textarea);
    host.append(terminal);
    const fromTerminal = new KeyboardEvent("keydown", { key: mac ? "[" : "ArrowLeft", code: mac ? "BracketLeft" : "ArrowLeft", ...(mac ? { metaKey: true } : { altKey: true }), bubbles: true, cancelable: true });
    act(() => { textarea.dispatchEvent(fromTerminal); });
    expect(fromTerminal.defaultPrevented).toBe(false);
    expect(go).toHaveBeenCalledTimes(1);
  });

  it("walks in-app history on mouse side buttons (3 back, 4 forward), suppressing the native action even at a boundary", async () => {
    const go = vi.spyOn(history, "go");
    const atFirst = new MouseEvent("mouseup", { button: 3, bubbles: true, cancelable: true });
    act(() => { window.dispatchEvent(atFirst); });
    expect(atFirst.defaultPrevented).toBe(true);
    expect(go).not.toHaveBeenCalled();

    navigate("/overview");
    navigate("/inbox");
    const back = new MouseEvent("mouseup", { button: 3, bubbles: true, cancelable: true });
    act(() => { window.dispatchEvent(back); });
    expect(back.defaultPrevented).toBe(true);
    expect(go).toHaveBeenLastCalledWith(-1);
    // the browser's auxclick that follows the same press does not run a second move
    const aux = new MouseEvent("auxclick", { button: 3, bubbles: true, cancelable: true });
    act(() => { window.dispatchEvent(aux); });
    expect(aux.defaultPrevented).toBe(true);
    expect(go).toHaveBeenCalledTimes(1);

    const down = new MouseEvent("mousedown", { button: 4, bubbles: true, cancelable: true });
    act(() => { window.dispatchEvent(down); });
    expect(down.defaultPrevented).toBe(true);

    await new Promise<void>((resolve) => {
      addEventListener("popstate", () => resolve(), { once: true });
      history.go(-1);
    });
    expect(location.pathname).toBe("/overview");
    const forward = new MouseEvent("mouseup", { button: 4, bubbles: true, cancelable: true });
    act(() => { window.dispatchEvent(forward); });
    expect(forward.defaultPrevented).toBe(true);
    expect(go).toHaveBeenLastCalledWith(1);
  });
});
