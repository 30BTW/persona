// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { MessagingPart } from "../../lib/extension-wire";
import { MessageParts } from "./MessagingThread";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("MessageParts", () => {
  it("renders inline runs of one paragraph on one line inside a single block", () => {
    const parts = [
      { kind: "text", text: "Hello ", block: "paragraph", block_id: "p1" },
      { kind: "mention", text: "@Alice", user_id: "u1", block: "paragraph", block_id: "p1" },
      { kind: "text", text: " see ", block: "paragraph", block_id: "p1" },
      { kind: "link", text: "docs", url: "https://example.com/docs", block: "paragraph", block_id: "p1" },
      { kind: "emoji", key: "OK", text: "👌", block: "paragraph", block_id: "p1" },
      { kind: "text", text: "Second", block: "paragraph", block_id: "p2" },
    ] as MessagingPart[];
    act(() => root.render(<MessageParts parts={parts} sourceId="larkx" />));
    const blocks = [...host.querySelectorAll<HTMLElement>('[data-message-block="paragraph"]')];
    expect(blocks).toHaveLength(2);
    expect(blocks[0].textContent).toBe("Hello @Alice see docs👌");
    expect(blocks[0].querySelector("a")?.getAttribute("href")).toBe("https://example.com/docs");
    expect(blocks[1].textContent).toBe("Second");
  });

  it("renders one marker per ordered list item and keeps inline marks", () => {
    const item = (blockId: string) => ({ block: "list_item", block_id: blockId, list: { ordered: true, level: 0 } });
    const parts = [
      { kind: "text", text: "first", marks: ["bold", "underline"], ...item("i1") },
      { kind: "text", text: "second", marks: ["italic", "strike", "code"], ...item("i2") },
    ] as MessagingPart[];
    act(() => root.render(<MessageParts parts={parts} sourceId="larkx" />));
    const items = [...host.querySelectorAll<HTMLElement>('[data-message-block="list_item"]')];
    expect(items.map((node) => node.textContent)).toEqual(["1. first", "2. second"]);
    const first = [...items[0].querySelectorAll("span")].find((node) => node.textContent === "first");
    expect(first?.className).toContain("font-semibold");
    expect(first?.className).toContain("underline");
    const second = [...items[1].querySelectorAll("span")].find((node) => node.textContent === "second");
    expect(second?.className).toContain("italic");
    expect(second?.className).toContain("line-through");
    expect(second?.className).toContain("font-mono");
  });
});
