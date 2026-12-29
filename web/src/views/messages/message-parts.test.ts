import { describe, expect, it } from "vitest";
import type { MessagingPart } from "../../lib/extension-wire";
import { groupMessageParts } from "./message-parts";

const text = (value: string, fields: Record<string, unknown> = {}): MessagingPart =>
  ({ kind: "text", text: value, ...fields }) as MessagingPart;
const mention = (value: string, fields: Record<string, unknown> = {}): MessagingPart =>
  ({ kind: "mention", text: value, ...fields }) as MessagingPart;
const link = (value: string, url: string, fields: Record<string, unknown> = {}): MessagingPart =>
  ({ kind: "link", text: value, url, ...fields }) as MessagingPart;
const emoji = (key: string, value: string, fields: Record<string, unknown> = {}): MessagingPart =>
  ({ kind: "emoji", key, text: value, ...fields }) as MessagingPart;

describe("groupMessageParts", () => {
  it("groups inline runs sharing a block_id into one paragraph and starts a new block for another id", () => {
    const groups = groupMessageParts([
      text("Hello ", { block: "paragraph", block_id: "p1" }),
      mention("@Alice", { block: "paragraph", block_id: "p1" }),
      text(" see ", { block: "paragraph", block_id: "p1" }),
      link("docs", "https://example.com/docs", { block: "paragraph", block_id: "p1" }),
      emoji("OK", "👌", { block: "paragraph", block_id: "p1" }),
      text("Second", { block: "paragraph", block_id: "p2" }),
    ]);
    expect(groups.map((group) => group.block)).toEqual(["paragraph", "paragraph"]);
    expect(groups.map((group) => group.marker)).toEqual(["", ""]);
    expect(groups[0].parts).toHaveLength(5);
    expect(groups[1].parts).toHaveLength(1);
  });

  it("draws one marker per list item and advances ordered lists per level", () => {
    const item = (blockId: string, ordered: boolean, level = 0, start?: number) => ({
      block: "list_item",
      block_id: blockId,
      list: start === undefined ? { ordered, level } : { ordered, level, start },
    });
    const groups = groupMessageParts([
      text("first ", item("i1", true, 0, 3)),
      link("link", "https://example.com/a", item("i1", true, 0, 3)),
      text("nested", item("i2", true, 1)),
      text("second", item("i3", true, 0, 3)),
      text("bullet", item("i4", false)),
    ]);
    expect(groups.map((group) => group.marker)).toEqual(["3. ", "1. ", "4. ", "• "]);
    expect(groups.map((group) => group.level)).toEqual([0, 1, 0, 0]);
    expect(groups[0].parts).toHaveLength(2);
  });

  it("joins blockless inline parts to the surrounding block and keeps non-inline parts standalone", () => {
    const groups = groupMessageParts([
      mention("@Alice"),
      text(" first", { block: "paragraph", block_id: "p1" }),
      emoji("OK", "👌"),
      { kind: "image", media: "messages/m1/media/0" },
      text(" after", { block: "paragraph", block_id: "p2" }),
    ]);
    expect(groups.map((group) => group.block)).toEqual(["paragraph", "", "paragraph"]);
    expect(groups[0].parts.map((part) => part.text)).toEqual(["@Alice", " first", "👌"]);
    expect(groups[1].parts[0].kind).toBe("image");
    expect(groups[2].parts.map((part) => part.text)).toEqual([" after"]);
  });

  it("marks quotes once and keeps a blockless picture inside an ordered item from resetting numbering", () => {
    const quote = { block: "quote", block_id: "q1" };
    const quoted = groupMessageParts([
      text("quoted ", quote),
      mention("@Bob", quote),
      text("tail", { block: "quote", block_id: "q2" }),
    ]);
    expect(quoted.map((group) => group.marker)).toEqual(["› ", "› "]);
    expect(quoted[0].parts).toHaveLength(2);

    const item = (blockId: string) => ({ block: "list_item", block_id: blockId, list: { ordered: true, level: 0 } });
    const groups = groupMessageParts([
      text("before ", item("i1")),
      { kind: "image", media: "messages/m1/media/0" },
      text("after", item("i1")),
      text("second", item("i2")),
    ]);
    expect(groups.map((group) => group.marker)).toEqual(["1. ", "", "2. "]);
    expect(groups[0].parts.map((part) => part.text)).toEqual(["before ", "after"]);
  });
});
