import { describe, expect, it } from "vitest";
import type { MenuItem } from "../../ui/menu-model";
import { MESSAGE_FOOTER_ENTRY_IDS } from "./message-footer-placements";
import { arrangeMessageMenu } from "./message-menu-sections";

const row = (key: string): MenuItem => ({ key, label: key, onSelect: () => {} });
const id = (name: string) => `core/message.${name}`;
const arrange = (keys: string[], order: readonly string[] = MESSAGE_FOOTER_ENTRY_IDS, idsOf = (key: string): (string | undefined)[] => [id(key)]) =>
  arrangeMessageMenu(keys.map(row), order, ({ key }) => idsOf(key)).map(({ key, divider }) => (divider ? "| " : "") + key);

describe("the message menu's parts", () => {
  it("puts the everyday rows first, then keeping and passing on, going back, and Delete last", () => {
    expect(arrange(["delete", "rewind-conversation", "forward", "star", "translate", "copy", "pin"]))
      .toEqual(["copy", "translate", "| star", "pin", "forward", "| rewind-conversation", "| delete"]);
  });

  it("starts without a line when a part is missing", () => {
    expect(arrange(["delete", "forward"])).toEqual(["forward", "| delete"]);
  });

  it("ends the second part with rows the footer does not place", () => {
    expect(arrange(["delete", "side-read", "copy", "forward"], MESSAGE_FOOTER_ENTRY_IDS, (key) => [key === "side-read" ? undefined : id(key)]))
      .toEqual(["copy", "| forward", "side-read", "| delete"]);
  });

  it("puts a row that stands for several entries where the first of them is", () => {
    const order = [id("rewind-fork"), id("copy"), id("rewind-conversation")];
    expect(arrange(["copy", "rewind"], order, (key) => key === "rewind" ? [id("rewind-conversation"), id("rewind-fork")] : [id(key)]))
      .toEqual(["rewind", "| copy"]);
  });
});
