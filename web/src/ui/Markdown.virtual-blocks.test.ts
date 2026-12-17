// The oversized-reply reader splits a finished reply at stream/chunks.ts top-level blocks (Android long-reply parity):
// fences, lists, quotes, tables, math and reference definitions stay inside one block.
import { describe, expect, it } from "vitest";
import { LONG_REPLY_BLOCK_VIRTUALIZE_CHARS, splitVirtualMarkdownBlocks } from "./Markdown";

describe("long reply block split", () => {
  it("uses 64 KiB as the oversized threshold (Android's long-reply reader)", () => {
    expect(LONG_REPLY_BLOCK_VIRTUALIZE_CHARS).toBe(65_536);
  });

  it("cuts between top-level blocks and keeps every byte addressable", () => {
    const md = ["# Heading", "First paragraph.", "```ts\nconst a = 1;\n\nconst b = 2;\n```", "- one\n\n- two", "> quoted\n\n> again", "Last paragraph."].join("\n\n");
    const split = splitVirtualMarkdownBlocks(md)!;
    expect(split.blocks.length).toBeGreaterThanOrEqual(6);
    expect(split.contents.join("")).toContain("# Heading");
    expect(split.contents.join("")).toContain("Last paragraph.");
    // the fenced code, list and quote are each one block
    expect(split.contents.some((c) => c.includes("```ts") && c.includes("const b = 2"))).toBe(true);
    expect(split.contents.some((c) => c.includes("- one") && c.includes("- two"))).toBe(true);
    expect(split.contents.some((c) => c.includes("> quoted"))).toBe(true);
    expect(split.contents.some((c) => c.includes("> again"))).toBe(true);
    for (const block of split.blocks) expect(Number.isFinite(block.start)).toBe(true);
  });

  it("prefixes shared reference definitions where a block uses them", () => {
    const md = "see [the guide]\n\nanother [link]\n\n[the guide]: https://example.com/guide\n[link]: https://example.com/other\n\nlast paragraph";
    const split = splitVirtualMarkdownBlocks(md)!;
    expect(split.contents.some((c) => c.startsWith("[the guide]:"))).toBe(true);
    expect(split.contents.find((c) => c.includes("see [the guide]"))).toContain("[the guide]: https://example.com/guide");
  });

  it("keeps footnotes in one parse but still windows fenced examples and ordinary references", () => {
    const prose = "Long paragraph. ".repeat(4100);
    const definition = "[^note]: A note.\n\n    Continued.";
    expect(splitVirtualMarkdownBlocks(`First[^note].\n\n${prose}\n\nAgain[^note].\n\n${definition}`)).toBeNull();
    expect(splitVirtualMarkdownBlocks("Reference[^note].\n\n> " + definition)).toBeNull();
    const example = ["See [guide].", prose, "    [^code]: Literal.", "```md\n" + definition + "\n```", "[guide]: https://example.com"].join("\n\n");
    expect(splitVirtualMarkdownBlocks(example)?.blocks.length).toBeGreaterThan(2);
  });

  it("leaves a single top-level block on the normal rich path", () => {
    expect(splitVirtualMarkdownBlocks("one very long paragraph without blank lines")).toBeNull();
  });
});
