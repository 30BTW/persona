// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { AutoGrowingTextarea, DEFAULT_AUTO_TEXTAREA_MAX_HEIGHT, fitAutoTextarea } from "./AutoGrowingTextarea";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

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
});

describe("AutoGrowingTextarea", () => {
  it("starts at one row, clears inline height when empty, grows with content, and clamps at maxHeight", () => {
    act(() => root.render(<AutoGrowingTextarea value="" onChange={() => {}} aria-label="Answer" />));
    const area = host.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(area.rows).toBe(1);
    expect(area.style.height).toBe("");

    let scrollHeight = 64;
    Object.defineProperty(area, "scrollHeight", { configurable: true, get: () => scrollHeight });
    Object.defineProperty(area, "clientHeight", { configurable: true, get: () => 24 });
    Object.defineProperty(area, "offsetHeight", { configurable: true, get: () => 26 });

    act(() => root.render(<AutoGrowingTextarea value={"Line 1\nLine 2\nLine 3"} onChange={() => {}} aria-label="Answer" />));
    expect(area.style.height).toBe("66px");

    scrollHeight = 240;
    act(() => root.render(<AutoGrowingTextarea value={"Line 1\nLine 2\nLine 3\nLine 4\nLine 5\nLine 6"} onChange={() => {}} aria-label="Answer" />));
    expect(area.style.height).toBe(`${DEFAULT_AUTO_TEXTAREA_MAX_HEIGHT}px`);

    act(() => root.render(<AutoGrowingTextarea value="" onChange={() => {}} aria-label="Answer" />));
    expect(area.style.height).toBe("");
  });

  it("grows during IME composition without collapsing to 0px and restores parent minHeight after measuring", () => {
    const parent = document.createElement("div");
    parent.style.minHeight = "20px";
    parent.getBoundingClientRect = () => ({ height: 48, width: 200, top: 0, left: 0, right: 200, bottom: 48, x: 0, y: 0, toJSON() {} });
    const area = document.createElement("textarea");
    parent.append(area);
    document.body.append(parent);

    try {
      let scrollHeight = 52;
      Object.defineProperty(area, "scrollHeight", { configurable: true, get: () => scrollHeight });
      Object.defineProperty(area, "clientHeight", { configurable: true, get: () => 24 });
      Object.defineProperty(area, "offsetHeight", { configurable: true, get: () => 24 });

      const heightWrites: string[] = [];
      const origDesc = Object.getOwnPropertyDescriptor(CSSStyleDeclaration.prototype, "height");
      Object.defineProperty(area.style, "height", {
        configurable: true,
        get() { return origDesc?.get?.call(this) ?? ""; },
        set(v: string) {
          heightWrites.push(v);
          origDesc?.set?.call(this, v);
        },
      });

      fitAutoTextarea(area, "ni'hao", true, 112);
      expect(heightWrites).toEqual(["52px"]);
      expect(area.style.height).toBe("52px");

      heightWrites.length = 0;
      scrollHeight = 76;
      fitAutoTextarea(area, "你好\n第二行", false, 112);
      expect(heightWrites).toEqual(["0px", "76px"]);
      expect(parent.style.minHeight).toBe("20px");
    } finally {
      parent.remove();
    }
  });
});
