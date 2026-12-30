// Which list a row on screen is drawn from: a paged list can be the whole one, one under a filter, or one of the sections it
// is grouped in, and each reads by itself (lib/session-list.ts). So what lies over a row (views/SidebarRowHoverCard.tsx) asks
// for the row's own list; the whole one can lack the row or have it older. Off the first screen, as the paged lists are.
import type { SessionList } from "./session-list";

const lists = new WeakMap<Element, SessionList<unknown>>();

/** A ref for an element whose rows are drawn from `list`. */
export const drawnFrom = <T>(list: SessionList<T>) => (el: Element | null) => {
  if (el) lists.set(el, list as SessionList<unknown>);
};

/** The list that `row`, an element in it, is drawn from; undefined where the list is a complete one. */
export function listOf(row: Element | null): SessionList<unknown> | undefined {
  for (let el = row; el; el = el.parentElement) if (lists.has(el)) return lists.get(el);
  return undefined;
}
