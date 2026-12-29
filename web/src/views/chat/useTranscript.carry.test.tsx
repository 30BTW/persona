// @vitest-environment jsdom
// A history told anew under other ids and lines, while the reader is above the end: the old rows stay until the new
// ones reach back to what they look at.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ItemsEvent } from "../../lib/store";
import type { Item, ItemsPage } from "../../lib/types";
import { clearMemoryPages } from "../../lib/feed-cache";
import { expandedEntries, forgetExpanded, openExpanded } from "./expanded";

interface Call { url: string; resolve: (page: ItemsPage) => void; reject: (error: unknown) => void }
const calls: Call[] = [];
const heard = new Set<(event: ItemsEvent) => void>();
const push = (event: Partial<ItemsEvent>) => heard.forEach((h) => h({ machine_id: "m", session_id: "s", items: [], ...event } as ItemsEvent));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (url: string) => new Promise((resolve, reject) => calls.push({ url, resolve, reject })),
}));
vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  listenSession: (_mid: string, _sid: string, h: { items?: (e: ItemsEvent) => void }) => {
    if (h.items) heard.add(h.items);
    return () => { if (h.items) heard.delete(h.items); };
  },
  send: () => {},
}));
import { useTranscript, type Transcript } from "./useTranscript";
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement, root: Root, shown: Transcript, reading: string[] | undefined;
const look = () => reading;
function Probe() {
  shown = useTranscript("m", "s", { reading: look });
  return null;
}
/** Another view of the same session (Background activity): it has no reader of its own. */
let other: Transcript;
function Drawer() {
  other = useTranscript("m", "s", {});
  return null;
}
const row = (id: string, seq: number, role: Item["role"] = "assistant"): Item => ({ id: `${id}#0`, seq, role, kind: "text", text: `words of ${id}`, ts: new Date(Date.UTC(2026, 10, 28, 8, 0, seq)).toISOString() });
const chat = Array.from({ length: 8 }, (_, i) => i + 1).flatMap((t) => [row(`u${t}`, t * 2 - 1, "user"), row(`a${t}`, t * 2)]);
const told = chat.map((i) => ({ ...i, id: `new-${i.id}`, seq: i.seq + 100 }));
const page = (history: string, items: Item[], over: Partial<ItemsPage> = {}): ItemsPage => ({ history, items, has_more: true, to_seq: items.at(-1)?.seq ?? 0, ...over });
const ids = () => shown.items.map((i) => i.id.replace("#0", ""));
const settle = () => act(async () => { await vi.dynamicImportSettled(); });
async function answer(part: string, answered: ItemsPage) {
  const i = calls.findIndex((c) => c.url.includes(part));
  expect(i, `${part} in ${calls.map((c) => c.url).join(" ")}`).toBeGreaterThanOrEqual(0);
  const [call] = calls.splice(i, 1);
  await act(async () => { call!.resolve(answered); await vi.dynamicImportSettled(); });
}

beforeEach(async () => {
  localStorage.setItem("persona.token", "tok");
  calls.length = 0;
  reading = undefined;
  clearMemoryPages();
  forgetExpanded();
  host = document.createElement("div");
  root = createRoot(host);
  act(() => root.render(<Probe />));
  await answer("turns=2", page("h1", chat.slice(12)));
  act(() => void shown.loadEarlier());
  await answer("before_seq=13", page("h1", chat.slice(0, 12), { has_more: false }));
  expect(ids()).toHaveLength(16);
});
afterEach(() => {
  act(() => root.unmount());
  localStorage.clear();
});

describe("a history told anew while the reader is above the end", () => {
  it("keeps the old rows until the new ones reach back to the reader, then shows them at once", async () => {
    reading = ["a2#0"];
    openExpanded(["m/s:thinking:a2#0"]);
    act(() => push({ history: "h2", to_seq: 116 }));
    await answer("turns=2", page("h2", told.slice(12)));
    expect([ids()[0], shown.replacing, shown.replaceEpoch]).toEqual(["u1", true, 0]);
    // what is said meanwhile is not lost
    act(() => push({ history: "h2", from_seq: 116, to_seq: 117, items: [row("late", 117)] }));
    await answer("turns=10&fold_work=1&lazy_images=1&before_seq=113", page("h2", told.slice(6, 12)));
    expect(shown.replacing).toBe(true);
    await answer("before_seq=107", page("h2", told.slice(0, 6), { has_more: false }));
    expect(ids()).toEqual([...told.map((i) => i.id.replace("#0", "")), "late"]);
    expect([shown.replacing, shown.replaceEpoch, shown.hasMore]).toEqual([false, 1, false]);
    expect(shown.carried).toMatchObject({ reader: { from: "a2#0", id: "new-a2#0", exact: true }, last: undefined });
    expect(expandedEntries("m/s:")).toEqual([["m/s:thinking:new-a2#0", true]]);
  });

  it("asks for no older page at the end, nor when the history only changed at its end", async () => {
    act(() => push({ history: "h2", to_seq: 116 }));
    await answer("turns=2", page("h2", told.slice(12)));
    expect(ids()).toEqual(["new-u7", "new-a7", "new-u8", "new-a8"]);
    expect(calls.filter((c) => c.url.includes("before_seq"))).toEqual([]);
    expect(shown.carried).toEqual({ reader: undefined, last: "new-a8#0" });
  });

  it("joins a changed end without reading back", async () => {
    reading = ["a2#0"];
    act(() => push({ history: "h2", to_seq: 16 }));
    await answer("turns=2", page("h2", [...chat.slice(12, 15), { ...chat[15]!, id: "again#0" }]));
    expect(ids()).toEqual([...chat.slice(0, 15).map((i) => i.id.replace("#0", "")), "again"]);
    expect(calls.filter((c) => c.url.includes("before_seq"))).toEqual([]);
    expect(shown.carried?.last).toBe("again#0"); // only its name is new
  });

  it("reads the page over HTTP when the socket brings it whole, so that it can be read back", async () => {
    reading = ["a2#0"];
    act(() => push({ ...page("h2", told.slice(12)), from_seq: 112 } as Partial<ItemsEvent>));
    expect(ids()[0]).toBe("u1");
    await answer("turns=2", page("h2", told.slice(12)));
    await answer("before_seq=113", page("h2", told.slice(0, 12), { has_more: false }));
    expect(ids()).toEqual(told.map((i) => i.id.replace("#0", "")));
  });

  it("starts over when the history changes again on the way", async () => {
    reading = ["a2#0"];
    act(() => push({ history: "h2", to_seq: 116 }));
    await answer("turns=2", page("h2", told.slice(12)));
    act(() => push({ history: "h3", to_seq: 216 }));
    const third = told.map((i) => ({ ...i, id: `third-${i.id}`, seq: i.seq + 100 }));
    await answer("before_seq=113", page("h2", told.slice(0, 12), { has_more: false }));
    expect(ids()[0]).toBe("u1");
    await answer("turns=2", page("h3", third.slice(12)));
    await answer("before_seq=213", page("h3", third.slice(0, 12), { has_more: false }));
    expect(ids()).toEqual(third.map((i) => i.id.replace("#0", "")));
    expect(shown.replaceEpoch).toBe(1);
  });

  it("shows the new history at once when the reader goes to the end on the way", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    try {
      reading = ["a2#0"];
      act(() => push({ history: "h2", to_seq: 116 }));
      await answer("turns=2", page("h2", told.slice(12)));
      expect(shown.replacing).toBe(true);
      reading = undefined;
      await act(async () => { vi.advanceTimersByTime(150); await vi.dynamicImportSettled(); });
      expect([shown.replacing, ids()]).toEqual([false, ["new-u7", "new-a7", "new-u8", "new-a8"]]);
    } finally { vi.useRealTimers(); }
  });

  it("does not start over for ever in a chat that says more than can be kept meanwhile", async () => {
    reading = ["a2#0"];
    act(() => push({ history: "h2", to_seq: 116 }));
    let seq = 116;
    const flood = () => act(() => { for (let i = 0; i < 65; i++) push({ history: "h2", from_seq: seq, to_seq: ++seq, items: [row(`more${seq}`, seq)] }); });
    for (let round = 0; round < 3; round++) {
      await answer("turns=2", page("h2", told.slice(12)));
      expect(calls.some((c) => c.url.includes("before_seq"))).toBe(true);
      flood();
      await settle();
      calls.splice(0, calls.findIndex((c) => c.url.includes("turns=2")));
    }
    await answer("turns=2", page("h2", told.slice(12)));
    await settle();
    expect([shown.replacing, ids().slice(0, 4)]).toEqual([false, ["new-u7", "new-a7", "new-u8", "new-a8"]]);
  });

  describe("with another view of the session open", () => {
    let second: Root;
    beforeEach(async () => {
      second = createRoot(document.createElement("div"));
      act(() => second.render(<Drawer />));
      await answer("after_seq=16", page("h1", [], { to_seq: 16, has_more: false })); // it starts from the saved copy
      reading = ["a2#0"];
      openExpanded(["m/s:thinking:a2#0", "m/s:work-4.0"]);
      act(() => push({ history: "h2", to_seq: 116 }));
      calls.splice(0).forEach((call, i) => { if (call.url.includes("turns=2")) reads[i ? "drawer" : "chat"] = call; });
    });
    afterEach(() => act(() => second.unmount()));
    const reads = {} as Record<"chat" | "drawer", Call>;
    const give = async (call: Call, answered: ItemsPage | Error) => act(async () => {
      if (answered instanceof Error) call.reject(answered); else call.resolve(answered);
      await vi.dynamicImportSettled();
    });
    /** The chat reads anew, back to its reader, and shows it with what is opened under its new name, once. */
    const arrives = async () => {
      expect([ids()[0], shown.replacing]).toEqual(["u1", true]);
      act(() => push({ history: "h2", from_seq: 116, to_seq: 117, items: [row("late", 117)] }));
      await answer("turns=2", page("h2", [...told.slice(12), row("late", 117)]));
      while (calls.some((c) => c.url.includes("before_seq"))) await answer("before_seq", page("h2", told.slice(0, 12), { has_more: false }));
      expect(ids()).toEqual([...told.map((i) => i.id.replace("#0", "")), "late"]);
      expect(shown.replacing).toBe(false);
      expect(shown.carried?.reader).toEqual({ from: "a2#0", id: "new-a2#0", exact: true });
      expect(expandedEntries("m/s:")).toEqual([["m/s:thinking:new-a2#0", true], ["m/s:work-104.0", true]]);
    };
    it("is not cut short when the other one's page comes while it reads back", async () => {
      await give(reads.chat, page("h2", told.slice(12)));
      await give(reads.drawer, page("h2", told.slice(12)));
      expect(other.items[0]!.id).toBe("new-u7#0");
      await arrives();
    });
    it("is not cut short, nor stuck, when the other one's page comes first", async () => {
      await give(reads.drawer, page("h2", told.slice(12)));
      await give(reads.chat, page("h2", told.slice(12)));
      await arrives();
    });
    it("is not stuck when the other one's page comes first and its own read fails", async () => {
      await give(reads.drawer, page("h2", told.slice(12)));
      await give(reads.chat, new Error("offline"));
      await arrives();
    });
  });

  it("shows what it has when an older page fails", async () => {
    reading = ["a2#0"];
    act(() => push({ history: "h2", to_seq: 116 }));
    await answer("turns=2", page("h2", told.slice(12)));
    const [call] = calls.splice(calls.findIndex((c) => c.url.includes("before_seq")), 1);
    await act(async () => { call!.reject(new Error("offline")); await vi.dynamicImportSettled(); });
    await settle();
    expect(ids()).toEqual(["new-u7", "new-a7", "new-u8", "new-a8"]);
    expect([shown.replacing, shown.hasMore, shown.error]).toEqual([false, true, ""]);
    expect(shown.carried?.reader).toEqual({ from: "a2#0", id: "new-u7#0", exact: false });
  });
});
