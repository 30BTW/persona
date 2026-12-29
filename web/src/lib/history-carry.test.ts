import { afterEach, describe, expect, it, vi } from "vitest";
import type { Item, ItemsPage } from "./types";
import { carryReader, matchItems, OLDER_PAGES, reachReader, SEARCH_MS, stepsTo } from "./history-carry";

const at = (seq: number) => new Date(Date.parse("2026-11-28T08:00:00Z") + seq * 1000).toISOString();
/** `n` turns of six lines: a question, a thought, a command with its output, another command, and a reply. */
function chat(n: number): Item[] {
  let seq = 0;
  const row = (id: string, over: Partial<Item>): Item => ({ id: `${id}#0`, seq: ++seq, role: "assistant", kind: "text", text: `words of ${id}`, ts: at(seq), ...over });
  return Array.from({ length: n }, (_, i) => i + 1).flatMap((t) => [
    row(`u${t}`, { role: "user" }),
    row(`t${t}`, { kind: "thinking" }),
    row(`c${t}`, { kind: "tool_use", tool_use_id: `call-${t}`, tool_name: "Bash", tool_input: { command: `step ${t}` }, text: undefined }),
    row(`r${t}`, { role: "user", kind: "tool_result", tool_use_id: `call-${t}`, text: `output ${t}` }),
    row(`d${t}`, { kind: "tool_use", tool_use_id: `more-${t}`, tool_name: "Bash", tool_input: { command: `more ${t}` }, text: undefined }),
    row(`a${t}`, {}),
  ]);
}
/** The same words and times under other ids and line numbers. */
const renamed = (items: Item[], by = 1000) => items.map((i) => ({ ...i, id: `new-${i.id}`, seq: i.seq + by, ...(i.tool_use_id ? { tool_use_id: `new-${i.tool_use_id}` } : {}) }));
const ids = (map: Map<string, Item>) => Object.fromEntries([...map].map(([from, to]) => [from, to.id]));

afterEach(() => { vi.useRealTimers(); });

describe("the same item in a history told anew", () => {
  it("is found by its id, else by its time and words, never by its line number", () => {
    const old = chat(2);
    expect(matchItems(old, renamed(old)).size).toBe(old.length);
    expect(ids(matchItems(old, old.map((i) => ({ ...i, seq: i.seq + 7 }))))).toEqual(Object.fromEntries(old.map((i) => [i.id, i.id])));
    const shifted = old.map((i, n) => ({ ...i, id: old[(n + 6) % old.length]!.id })); // ids that are positions now name others
    expect(matchItems(old, shifted).get("u1#0")).toMatchObject({ text: "words of u1" });
  });
  it("is not taken for the one that has its line number now, when ids are only that", () => {
    const lined = (items: Item[]) => items.map((i, n) => ({ ...i, seq: n + 1, id: `${n + 1}#0` }));
    const old = lined([...chat(12), { ...chat(12).at(-1)!, kind: "image", text: undefined, ts: at(90) } as Item]), cut = lined(old.slice(18)); // the first three turns are gone
    const found = matchItems(old, cut);
    expect(found.size).toBe(cut.length - 1); // all but the picture, which says nothing
    for (const [id, item] of found) expect([item.ts, item.text, item.tool_input], id).toEqual([old[+id.split("#")[0]! - 1]!.ts, old[+id.split("#")[0]! - 1]!.text, old[+id.split("#")[0]! - 1]!.tool_input]);
    expect(carryReader(old, cut, found, ["27#0"])).toEqual({ from: "27#0", id: "9#0", exact: true });
    expect(matchItems(old, old).size).toBe(old.length); // and an unchanged one is known whole
    // the same words under the same number say nothing without a time, nor under a name of its own at another time
    const ok = (over: Partial<Item>): Item => ({ id: "7#0", seq: 7, role: "user", kind: "tool_result", text: "ok", ...over });
    expect(matchItems([ok({})], [ok({})]).size).toBe(0);
    expect(matchItems([ok({ id: "step-3#0", ts: at(1) })], [ok({ id: "step-3#0", ts: at(2) })]).size).toBe(0);
    expect(matchItems([ok({ id: "step-3#0", ts: at(1) })], [ok({ id: "step-3#0", ts: at(1), text: "ok, and more" })]).size).toBe(1);
  });
  it("is not guessed when two say the same in the same second, or when it has no time", () => {
    const [u, , c] = chat(1) as [Item, Item, Item];
    const twice = [u, c, { ...c, id: "c1b#0", seq: 9 }];
    expect(Object.keys(ids(matchItems(twice, renamed(twice))))).toEqual(["u1#0"]);
    expect(matchItems([{ ...u, ts: undefined }], renamed([{ ...u, ts: undefined }])).size).toBe(0);
    expect(matchItems([u], renamed([{ ...u, ts: at(99) }])).size).toBe(0);
    expect(matchItems([u], renamed([{ ...u, text: "other words" }])).size).toBe(0);
  });
});

describe("the reader's item", () => {
  const old = chat(5), find = (next: Item[], id = "c3#0") => carryReader(old, next, matchItems(old, next), ["gone#0", id]);
  it("keeps its place under its new name", () => expect(find(renamed(old))).toEqual({ from: "c3#0", id: "new-c3#0", exact: true }));
  it("gives way to the nearest one before it that is still there", () => {
    const left = (gone: RegExp) => renamed(old.filter((i) => !gone.test(i.id)));
    expect(find(left(/^c3/))).toEqual({ from: "c3#0", id: "new-t3#0", exact: false });
    expect(find(left(/^[utcrda]3/))).toEqual({ from: "c3#0", id: "new-a2#0", exact: false });
  });
  it("is as many drawn steps into its turn as there are calls, thoughts and words before it", () => {
    expect(stepsTo(old, "u3#0")).toEqual({ turn: "u3#0", steps: 0 });
    expect(stepsTo(old, "r3#0")).toEqual({ turn: "u3#0", steps: 2 }); // a thought and the call the output belongs to
    expect(stepsTo(old, "a3#0")).toEqual({ turn: "u3#0", steps: 5 });
    expect(stepsTo(old.slice(1), "t1#0")).toBeUndefined();
  });
  it("gives way to the last one of its time or before, else to the first there is", () => {
    const other = renamed(old).map((i) => ({ ...i, text: `told otherwise ${i.id}`, tool_input: undefined }));
    expect(find(other)).toEqual({ from: "c3#0", id: "new-c3#0", exact: false });
    expect(find(other.slice(-6))).toEqual({ from: "c3#0", id: "new-u5#0", exact: false });
  });
});

describe("reading back to the reader", () => {
  const old = chat(30), next = renamed(old);
  const cut = (items: Item[], before: number, turns: number): ItemsPage => {
    const range = items.filter((i) => i.seq < before), first = range.filter((i) => i.role === "user" && i.kind === "text").at(-turns)?.seq ?? range[0]?.seq ?? 0;
    const got = range.filter((i) => i.seq >= first);
    return { history: "h2", items: got, has_more: got.length < range.length };
  };
  const search = (over: Partial<Parameters<typeof reachReader>[0]> = {}) => {
    const older = vi.fn(async (before: number) => cut(next, before, 10));
    return { older, run: () => reachReader({ prev: () => old, page: cut(next, Infinity, 2), reading: () => ["c5#0"], opened: new Map(), older, range: async () => ({ items: [] }), ...over }) };
  };
  const span = (page: ItemsPage) => [page.items![0]!.id, page.items!.length, page.has_more];

  it("stops as soon as the reader's message is there, without a line lost", async () => {
    const { older, run } = search();
    const { page } = await run();
    expect(older.mock.calls.map(([before]) => before)).toEqual([1169, 1109, 1049]);
    expect(span(page)).toEqual(["new-u1#0", 180, false]);
    expect(page.items!.map((i) => i.seq)).toEqual(next.map((i) => i.seq));
    const near = search({ reading: () => ["c25#0"] });
    await near.run();
    expect(near.older).toHaveBeenCalledTimes(1);
  });
  it("goes by what the reader looks at now, and stops when they are at the end", async () => {
    let looks = 0;
    const moved = search({ reading: () => (looks++ ? ["c20#0"] : ["c2#0"]) });
    await moved.run();
    expect(moved.older).toHaveBeenCalledTimes(1);
    vi.useFakeTimers();
    let here: string[] | undefined = ["c2#0"], asked: AbortSignal | undefined;
    const stuck = search({ reading: () => here, older: vi.fn((_: number, signal: AbortSignal) => { asked = signal; return new Promise<ItemsPage>(() => {}); }) }).run();
    await vi.advanceTimersByTimeAsync(500);
    here = undefined; // went to the end while a page was on its way
    await vi.advanceTimersByTimeAsync(150);
    expect(span((await stuck).page)).toEqual(["new-u29#0", 12, true]);
    expect([asked!.aborted, vi.getTimerCount()]).toEqual([true, 0]);
    vi.useRealTimers();
    const left = search({ reading: () => undefined });
    expect(span((await left.run()).page)).toEqual(["new-u29#0", 12, true]);
    expect(left.older).not.toHaveBeenCalled();
  });
  it("stops past the time of an item that is gone", async () => {
    const without = next.filter((i) => !/^new-[utcrda]25#/.test(i.id)), older = vi.fn(async (before: number) => cut(without, before, 10));
    await search({ reading: () => ["c25#0"], older }).run();
    expect(older).toHaveBeenCalledTimes(1);
  });
  it("gives up after so many pages, a failed one, another history, or 8 seconds, and keeps what it has", async () => {
    const long = chat(150), told = renamed(long), older = vi.fn(async (before: number) => cut(told, before, 10));
    const { page } = await reachReader({ prev: () => long, page: cut(told, Infinity, 2), reading: () => ["c1#0"], opened: new Map(), older, range: async () => ({ items: [] }) });
    expect(older).toHaveBeenCalledTimes(OLDER_PAGES);
    expect(span(page)).toEqual(["new-u49#0", 102 * 6, true]);
    for (const answer of [() => Promise.reject(new Error("offline")), async () => ({ ...cut(next, 1169, 10), history: "h3" }), async () => ({ history: "h2", items: [], has_more: true })]) {
      expect(span((await search({ older: vi.fn(answer) }).run()).page)).toEqual(["new-u29#0", 12, true]);
    }
    vi.useFakeTimers();
    const slow = search({ older: vi.fn(() => new Promise<ItemsPage>(() => {})) }).run();
    await vi.advanceTimersByTimeAsync(SEARCH_MS);
    expect(span((await slow).page)).toEqual(["new-u29#0", 12, true]);
  });
  it("brings the steps of the summaries the reader had opened", async () => {
    const work = (items: Item[], turn: number) => items.filter((i) => new RegExp(`(^|-)[tcrd]${turn}#`).test(i.id));
    const fold = (steps: Item[]): Item => ({ id: `fold:${steps[0]!.id}`, seq: steps[0]!.seq, role: "assistant", kind: "fold", ts: steps[0]!.ts, fold: { items: 4, tools: 2, thoughts: 1, through_seq: steps.at(-1)!.seq, through_id: steps.at(-1)!.id } } as Item);
    const folded = (items: Item[], open: number[] = []) => items.flatMap((i) => { const turn = +/\d+/.exec(i.id)![0], steps = work(items, turn); return open.includes(turn) || !steps.includes(i) ? [i] : i === steps[0] ? [fold(steps)] : []; });
    const range = vi.fn(async (from: number, through: number) => ({ history: "h2", items: next.filter((i) => i.seq >= from && i.seq <= through) }));
    const { page, opened } = await reachReader({
      prev: () => folded(old, [24, 26]), page: cut(folded(next), Infinity, 2), reading: () => ["c24#0"], range,
      opened: new Map([24, 26].map((turn) => { const f = fold(work(old, turn)); return [f.id, { ...f.fold!, seq: f.seq }]; })),
      older: async (before) => cut(folded(next), before, 10),
    });
    expect(opened.map((f) => f.id).sort()).toEqual(["fold:new-t24#0", "fold:new-t26#0"]);
    expect(range).toHaveBeenCalledTimes(2);
    expect(page.items!.map((i) => i.id)).toEqual(folded(next, [24, 26]).filter((i) => i.seq >= page.items![0]!.seq).map((i) => i.id));
    expect(matchItems(folded(old, [24, 26]), page.items!).get("c24#0")!.id).toBe("new-c24#0");
  });
});
