// @vitest-environment jsdom
// A computer's live screen in the side panel (#22670): the screen-share module's page in a frame with #panel=1, named by
// the panel's header; Enlarge fills the display through the frame's box (the connection carries on) and gives the way
// back; a window of its own takes the screen there and closes the panel, so the Mac has one viewer.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { getState, reset } from "../../lib/store";
import type { Machine } from "../../lib/types";
import { ScreenPanel } from "./ScreenPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const button = (label: string) => host.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`) ?? [...host.querySelectorAll("button")].find((b) => b.textContent === label) ?? null;

beforeEach(async () => {
  await initI18n("zh-Hans");
  Object.assign(getState(), { machines: [{ id: "mac", name: "Mac Studio", online: true } as Machine] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("the live screen's side panel", () => {
  it("frames the module's page for the computer, named by the panel", () => {
    act(() => root.render(<ScreenPanel mid="mac" onClose={() => {}} />));
    const frame = host.querySelector("iframe")!;
    expect(frame.getAttribute("src")).toMatch(/\/screen\/mac#panel=1&name=Mac%20Studio$/);
    expect(frame.title).toBe(t("sidepanel.screen_named", { name: "Mac Studio" }));
    expect(host.querySelector("header")?.textContent).toContain("Mac Studio");
  });

  it("enlarges to the whole display and comes back", async () => {
    let shown: Element | null = null;
    Object.defineProperty(document, "fullscreenElement", { configurable: true, get: () => shown });
    const enter = vi.fn(function (this: Element) { shown = this; document.dispatchEvent(new Event("fullscreenchange")); return Promise.resolve(); });
    const leave = vi.fn(() => { shown = null; document.dispatchEvent(new Event("fullscreenchange")); return Promise.resolve(); });
    Object.defineProperty(HTMLElement.prototype, "requestFullscreen", { configurable: true, value: enter });
    Object.defineProperty(document, "exitFullscreen", { configurable: true, value: leave });
    try {
      act(() => root.render(<ScreenPanel mid="mac" onClose={() => {}} />));
      expect(button(t("sidepanel.screen_restore"))).toBeNull();
      expect(button(t("sidepanel.screen_enlarge"))).toBeNull();
      await act(async () => button(t("chat-chatview.more_actions"))!.click());
      const fullscreen = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')]
        .find((row) => row.textContent === t("sidepanel.screen_enlarge"));
      await act(async () => fullscreen!.click());
      // the frame's own box, so the frame and its connection stay where they are
      expect(enter).toHaveBeenCalledTimes(1);
      expect(shown).toBe(host.querySelector("iframe")!.parentElement);
      await act(async () => button(t("sidepanel.screen_restore"))!.click());
      expect(leave).toHaveBeenCalledTimes(1);
      expect(button(t("sidepanel.screen_restore"))).toBeNull();
    } finally {
      delete (HTMLElement.prototype as { requestFullscreen?: unknown }).requestFullscreen;
      delete (document as { exitFullscreen?: unknown }).exitFullscreen;
      delete (document as { fullscreenElement?: unknown }).fullscreenElement;
    }
  });

  it("moves the screen to a window of its own and closes the panel", () => {
    const open = vi.fn(() => null);
    vi.stubGlobal("open", open);
    const onClose = vi.fn();
    act(() => root.render(<ScreenPanel mid="mac" onClose={onClose} />));
    act(() => button(t("sidepanel.screen_window"))!.click());
    expect(open).toHaveBeenCalledWith(expect.stringMatching(/\/screen\/mac$/), "persona-screen-mac", expect.any(String));
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
