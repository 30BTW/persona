// A message's menu reads in four parts, wherever it opens and in the layout settings' preview of it: what is done most,
// keeping and passing it on, going back to it, and deleting it. The order inside is the footer's own (core/message.footer).
import type { MenuItem } from "../../ui/menu-model";

const KEEP = 1;
const SECTIONS: Readonly<Record<string, number>> = {
  "core/message.star": KEEP,
  "core/message.pin": KEEP,
  "core/message.forward": KEEP,
  "core/message.share-image": KEEP,
  "core/message.use-as-context": KEEP,
  "core/message.save-as-prompt": KEEP,
  "core/message.select-text": KEEP,
  "core/message.rewind-conversation": 2,
  "core/message.rewind-code": 2,
  "core/message.rewind-fork": 2,
  "core/message.delete": 3,
};

/** `items` in the footer's `order`, with a line where the part changes. A row for several entries stands where the first
 *  of them does. Rows the footer does not place (side threads,
 *  the conversation this was asked from, selecting several messages) end the second part, in the order given. */
export function arrangeMessageMenu<T extends MenuItem>(
  items: readonly T[], order: readonly string[], idsOf: (item: T) => readonly (string | undefined)[],
): T[] {
  const place = new Map(order.map((id, index) => [id, index]));
  const placed: { item: T; section: number; at: number }[] = [];
  const others: T[] = [];
  for (const item of items) {
    const at = Math.min(...idsOf(item).map((id) => place.get(id ?? "") ?? Infinity));
    if (at === Infinity) others.push(item);
    else placed.push({ item, section: SECTIONS[order[at]!] ?? 0, at });
  }
  placed.sort((a, b) => a.at - b.at);
  const rows = placed.map(({ item, section }) => ({ item, section }));
  rows.splice(rows.findLastIndex(({ section }) => section <= KEEP) + 1, 0, ...others.map((item) => ({ item, section: KEEP })));
  return rows.map(({ item, section }, index) => ({ ...item, divider: index > 0 && section !== rows[index - 1]!.section }));
}
