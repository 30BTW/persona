// A chat's history told anew under other ids and line numbers (a runtime's own items giving way to its transcript, a
// rewritten file): what the reader was looking at and had opened, found again in it. Loaded with
// transcript-reconcile.ts, which joins the histories that only changed at their end.
import { insideFold, mergeItems } from "./turns";
import type { Item, ItemsPage } from "./types";

/** Older pages are read ten turns at a time (the hub's most), so many times and for so long. */
export const OLDER_TURNS = 10;
export const OLDER_PAGES = 10;
export const SEARCH_MS = 8_000;
/** How often a page on its way is weighed against a reader who went to the end meanwhile. */
const LEFT_MS = 100;
/** How many of the summaries the reader had opened are read before the new history shows, the nearest first. */
const OPENED_FOLDS = 6;

type Fold = NonNullable<Item["fold"]> & { seq: number };
export interface Reached { page: ItemsPage; opened: Item[] }
/** The reader's item in the new history. Not `exact`: it is gone (or was not reached), and this is the nearest before it. */
export interface CarriedReader { from: string; id: string; exact: boolean }

const isMessage = (item: Item) => item.role === "user" && item.kind === "text";
/** Block `x#2` of an entry: its part, 0 for the first. */
const block = (id: string) => id.split("#")[1] ?? "0";
const entry = (id: string) => id.split("#")[0]!;

const words = (item: Item) => item.text ?? (item.tool_input === undefined ? "" : JSON.stringify(item.tool_input));
/** What an item says, with the time its own computer gave it. Line numbers and ids start over with a history; the time
 *  and the words do not. None without a time or words. */
const telling = (item: Item) => item.ts && words(item).trim() ? JSON.stringify([item.role, item.kind, item.ts, item.tool_name ?? "", words(item)]) : undefined;
/** Whether an id is made of its line's number, as several runtimes make them (`29#2`): another line has it next time. */
const byNumber = (item: Item) => { const id = entry(item.id), line = String(item.seq); return id.endsWith(line) && !/\d/.test(id.at(-line.length - 1) ?? ""); };
/** The item under the same id is the same one unless its time or its words speak against it (a reply still being written
 *  goes on from its words). When the id is only a line number, both have to be there and the same. */
function sameItem(a: Item, b: Item): boolean {
  if (a.role !== b.role || a.kind !== b.kind || (a.tool_name ?? "") !== (b.tool_name ?? "") || (a.ts && b.ts && a.ts !== b.ts)) return false;
  const said = words(a), says = words(b);
  if (byNumber(a) || byNumber(b)) return Boolean(a.ts && b.ts) && said === says;
  return said.startsWith(says) || says.startsWith(said);
}

/** Each old item's place in the new history: by its id, else by what it says. Two that say the same are not told apart. */
export function matchItems(prev: readonly Item[], next: readonly Item[]): Map<string, Item> {
  const found = new Map<string, Item>(), byId = new Map(next.map((item) => [item.id, item]));
  const taken = new Set<string>();
  for (const item of prev) {
    const same = byId.get(item.id);
    if (same && sameItem(item, same)) { found.set(item.id, same); taken.add(same.id); }
  }
  // Only what the ids left over: an edit's input can be long, and most of a history keeps its ids.
  const said = (items: readonly Item[]) => {
    const by = new Map<string, Item | null>();
    for (const item of items) { const key = telling(item); if (key) by.set(key, by.has(key) ? null : item); }
    return by;
  };
  const before = said(prev.filter((item) => !found.has(item.id)));
  if (!before.size) return found;
  const after = said(next.filter((item) => !taken.has(item.id)));
  for (const [key, item] of before) { const other = item && after.get(key); if (other) found.set(item.id, other); }
  return found;
}

/** The message an item answers to: the last one at or before it. */
const turnOf = (items: readonly Item[], at: number) => { for (let i = at; i >= 0; i--) if (isMessage(items[i]!)) return items[i]; };
const timeAt = (items: readonly Item[], at: number) => { for (let i = at; i >= 0; i--) if (items[i]!.ts) return items[i]!.ts!; };

/** The first of `ids` among the old items, looked for in the new history. */
export function carryReader(prev: readonly Item[], next: readonly Item[], found: ReadonlyMap<string, Item>, ids: readonly string[]): CarriedReader | undefined {
  const from = ids.find((id) => prev.some((item) => item.id === id));
  if (from === undefined || !next.length) return undefined;
  const at = prev.findIndex((item) => item.id === from);
  for (let i = at; i >= 0; i--) {
    const item = found.get(prev[i]!.id);
    if (item) return { from, id: item.id, exact: i === at };
  }
  const time = timeAt(prev, at);
  const last = time === undefined ? undefined : next.findLast((item) => item.ts !== undefined && item.ts <= time);
  return { from, id: (last ?? next[0]!).id, exact: false };
}

/** The turn an item is in, by its message, and how many steps are drawn up to it: a long summary opens with those. An
 *  output belongs to its call, and words between the steps start a group with a header of its own (work-groups.ts). */
export function stepsTo(items: readonly Item[], id: string): { turn: string; steps: number } | undefined {
  const at = items.findIndex((item) => item.id === id), message = turnOf(items, at);
  if (!message) return undefined;
  const cost = (item: Item) => (item.kind === "tool_result" || item.kind === "image" ? 0 : item.kind === "text" ? 2 : 1);
  return { turn: message.id, steps: items.slice(items.indexOf(message) + 1, at + 1).reduce((sum, item) => sum + cost(item), 0) };
}

/** Whether the new items reach far enough back: they hold the reader's item or its message, or go past its time. */
function reaches(prev: readonly Item[], items: readonly Item[], ids: readonly string[]): boolean {
  const at = prev.findIndex((item) => ids.includes(item.id));
  if (at < 0) return true;
  const found = matchItems(prev, items), message = turnOf(prev, at), time = timeAt(prev, at);
  if (found.has(prev[at]!.id) || (message && found.has(message.id))) return true;
  const first = items.find((item) => item.ts)?.ts;
  return time !== undefined && first !== undefined && first < time;
}

interface Search {
  prev: () => readonly Item[];
  page: ItemsPage;
  /** What the reader is at now, the likeliest item first; none once they are at the end. */
  reading: () => readonly string[] | undefined;
  opened: ReadonlyMap<string, Fold>;
  older: (before: number, signal: AbortSignal) => Promise<ItemsPage>;
  range: (from: number, through: number, signal: AbortSignal) => Promise<ItemsPage>;
  /** The read of the newest page this belongs to. */
  signal?: AbortSignal;
}

/** Goes back from the newest page until it holds what the reader is looking at, and reads the summaries they opened, so
 *  that all of it can take the old rows' place at once. Where the reader is is asked again after each page. */
export async function reachReader({ prev, page, reading, opened, older, range, signal }: Search): Promise<Reached> {
  const current = (p: ItemsPage) => !p.fallback && (!p.history || p.history === page.history);
  const stop = new AbortController(), end = () => stop.abort();
  const stopped = new Promise<undefined>((done) => stop.signal.addEventListener("abort", () => done(undefined)));
  const timer = setTimeout(end, SEARCH_MS), watch = setInterval(() => { if (!reading()?.length) end(); }, LEFT_MS);
  signal?.addEventListener("abort", end);
  if (signal?.aborted) end();
  const ask = (read: Promise<ItemsPage>) => Promise.race([read.catch(() => undefined), stopped]);
  let items = page.items ?? [], more = Boolean(page.has_more);
  try {
    for (let n = 0; more && n < OLDER_PAGES && !stop.signal.aborted; n++) {
      const ids = reading();
      if (!ids?.length || reaches(prev(), items, ids)) break;
      const p = await ask(older(items[0]!.seq, stop.signal));
      if (!p || !current(p) || !p.items?.length || p.items[0]!.seq >= items[0]!.seq) break;
      items = mergeItems(p.items, items);
      more = Boolean(p.has_more);
    }
    const ids = reading(), folds = stop.signal.aborted || !ids?.length ? [] : openedFolds(prev(), items, opened, ids);
    const work = await Promise.all(folds.map(async (fold) => {
      const steps: Item[] = [];
      for (let from = fold.seq; !stop.signal.aborted;) {
        const p = await ask(range(from, fold.fold!.through_seq, stop.signal));
        if (!p || !current(p)) return [];
        steps.push(...(p.items ?? []));
        if (!p.more || !p.items?.length) return p.more ? [] : steps.filter((item) => insideFold(item, fold));
        from = p.items.at(-1)!.seq + 1;
      }
      return [];
    }));
    for (const steps of work) if (steps.length) items = mergeItems(items, steps);
    return { page: { ...page, items, has_more: more }, opened: folds.filter((_, i) => work[i]!.length > 0) };
  } finally {
    clearTimeout(timer);
    clearInterval(watch);
    signal?.removeEventListener("abort", end);
  }
}

/** The new history's placeholders for the summaries the reader had opened: in the same message's turn, the same one
 *  counted from its start. */
function openedFolds(prev: readonly Item[], items: readonly Item[], opened: ReadonlyMap<string, Fold>, ids: readonly string[]): Item[] {
  if (!opened.size) return [];
  const found = matchItems(prev, items), reader = prev.find((item) => ids.includes(item.id))?.seq ?? Infinity;
  const near = [...opened.values()].sort((a, b) => Math.abs(a.seq - reader) - Math.abs(b.seq - reader)).slice(0, OPENED_FOLDS);
  const places: Item[] = [];
  for (const fold of near) {
    const first = prev.findIndex((item) => item.seq >= fold.seq), message = turnOf(prev, first - 1), turn = message && found.get(message.id);
    if (!message || !turn) continue;
    const nth = [...opened.values(), ...prev.filter((item) => item.fold)].filter((f) => f.seq > message.seq && f.seq < fold.seq).length;
    const start = items.indexOf(turn), next = items.findIndex((item, i) => i > start && isMessage(item));
    const place = items.slice(start + 1, next < 0 ? undefined : next).filter((item) => item.fold)[nth];
    if (place && !places.includes(place)) places.push(place);
  }
  return places;
}

/** The names what the reader opened goes by (views/chat/expanded.ts keys) under the new history: `key` for a kept choice,
 *  `line` for a line number. A name made of a line number that found no place has none: another row has that number now. */
export function carriedNames(prev: readonly Item[], found: ReadonlyMap<string, Item>) {
  const ids = new Map<string, string>(), numbers = new Map<string, string>(), seqs = new Map<number, number>();
  let renumbered = false;
  for (const item of prev) {
    const to = found.get(item.id);
    if (!to) { renumbered = true; continue; }
    ids.set(item.id, to.id);
    ids.set(entry(item.id), entry(to.id));
    if (item.tool_use_id && to.tool_use_id) ids.set(item.tool_use_id, to.tool_use_id);
    numbers.set(`${item.seq}.${block(item.id)}`, `${to.seq}.${block(to.id)}`);
    if (!seqs.has(item.seq)) seqs.set(item.seq, to.seq);
    renumbered ||= item.seq !== to.seq;
  }
  const line = (seq: number) => seqs.get(seq) ?? (renumbered ? undefined : seq);
  const named = (name: string) => {
    const seq = /^exchange-(\d+)$/.exec(name)?.[1];
    if (seq) { const to = line(+seq); return to === undefined ? undefined : `exchange-${to}`; }
    const [, seg = "", id = name] = /^(seg:)(.+)$/.exec(name) ?? []; // an exchange is named after its message (turns.ts)
    return seg + (ids.get(id) ?? id);
  };
  const key = (key: string) => {
    const [, turn, part = ""] = /^work-turn-(.+?)(:work|:thinking)?$/.exec(key) ?? []; // SegmentView.tsx workIdentity
    if (turn) { const to = named(turn); return to && `work-turn-${to}${part}`; }
    const number = /^work-(\d+\.\w+)$/.exec(key)?.[1];
    if (number) { const to = numbers.get(number); return to ? `work-${to}` : renumbered ? undefined : key; }
    const [, kind, name] = /^([\w-]+:)(.+)$/.exec(key) ?? [];
    if (!kind || !name) return key;
    const to = named(name);
    return to && kind + to;
  };
  return { key, line };
}
