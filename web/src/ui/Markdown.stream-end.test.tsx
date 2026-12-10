// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Markdown, MermaidDiagram } from "./Markdown";
import { loadReplyImages } from "./reply-images-lazy";

vi.mock("./Mermaid", () => ({ MermaidBlock: ({ code }: { code: string }) => <figure>{code}</figure> }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("Markdown stream completion", () => {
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

  it("keeps later paragraphs and hydrated blocks mounted when the reply settles", async () => {
    await MermaidDiagram.preload();
    const text = [
      "Opening paragraph.",
      "Paragraph halfway through the reply.",
      "- A list item\n- Another list item",
      "```js\nconst count = 2;\n```",
      "```mermaid\ngraph TD; A-->B\n```",
      "Final paragraph.",
    ].join("\n\n");

    await act(async () => root.render(<Markdown text={text} streaming skipFade />));
    const visibleBlocks = () => Array.from(host.querySelectorAll(".prose-j > :is(p, ul, figure, [data-code-block])"));
    const blocks = visibleBlocks();
    expect(blocks.map((block) => (block.querySelector("pre") ?? block).textContent?.trim())).toEqual([
      "Opening paragraph.",
      "Paragraph halfway through the reply.",
      "A list item\nAnother list item",
      "const count = 2;",
      "graph TD; A-->B",
      "Final paragraph.",
    ]);

    await act(async () => root.render(<Markdown text={text} skipFade />));
    const settled = visibleBlocks();
    expect(settled).toHaveLength(blocks.length);
    settled.forEach((block, index) => expect(block).toBe(blocks[index]));
  });

  it.each([
    ["reference", "See [the guide][guide].\n\n> [guide]: https://example.com/guide", "the guide"],
    ["multiline reference", "See [the guide][example guide].\n\n[example\nguide]: https://example.com/guide", "the guide"],
    ["footnote", "See the footnote.[^note]\n\n[^note]: A detail.", "1"],
  ])("keeps document-wide %s resolution through settlement", async (_name, text, label) => {
    await act(async () => root.render(<Markdown text={text} streaming skipFade />));
    await act(async () => root.render(<Markdown text={text} skipFade />));
    expect(host.querySelector("a")?.textContent).toBe(label);
  });

  it("keeps pictures in adjacent Markdown paragraphs in one run", async () => {
    await loadReplyImages();
    const text = [
      "Introduction.",
      "![First image](https://example.com/one.png)",
      "![Second image](https://example.com/two.png)",
      "Conclusion.",
    ].join("\n\n");
    act(() => root.render(<Markdown text={text} streaming skipFade />));
    const first = host.querySelectorAll("[data-reply-images]");
    expect(first).toHaveLength(1);
    await act(async () => root.render(<Markdown text={text} skipFade />));
    expect(host.querySelectorAll("[data-reply-images]")).toHaveLength(1);
    expect(host.querySelector("[data-reply-images]")).toBe(first[0]);
  });
});
