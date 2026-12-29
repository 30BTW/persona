// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";
import { landComment, landMessage, landSearchHit } from "./land-message";
import { savedInputTarget } from "../../lib/message-pin-store";
import { pinMessage, resetMessagePinsForTests } from "../../lib/message-pins";
import { starRoute } from "../StarredMessages";
import { getPanel, openPanel } from "../../lib/panel";
import type { Star } from "../../lib/starred-rows";
import type { Transcript } from "./useTranscript";

const mocks = vi.hoisted(() => ({ fullItem: vi.fn(), loadFold: vi.fn(), toast: vi.fn() }));
vi.mock("../../lib/api", async (original) => ({ ...await original<typeof import("../../lib/api")>(), fullItem: mocks.fullItem }));
vi.mock("./useFoldSearch", async (original) => ({ ...await original<typeof import("./useFoldSearch")>(), loadFold: mocks.loadFold }));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast: mocks.toast }));

const reply = (id: string, seq: number, text: string) => ({ id, seq, text, kind: "text", role: "assistant" }) as Item;
const folded = { id: "fold#0", seq: 10, kind: "fold", fold: { through_seq: 20 } } as Item;
const old = reply("reply#0", 15, "旧回复里的**可定位文字**。");
const anchor = { item: old.id, start: 0, end: 5, exact: "可定位文字" };

function harness(initial: Item[], hasMore = false) {
  const scroller = document.createElement("div");
  const row = document.createElement("div");
  row.dataset.items = old.id;
  row.dataset.answer = "true";
  row.textContent = "旧回复里的可定位文字。";
  const transcript = {
    items: initial,
    hasMore,
    firstRead: true,
    loading: false,
    loadingEarlier: false,
    expandFold: vi.fn(async () => { transcript.items = [old]; scroller.append(row); }),
  };
  const loadEarlier = vi.fn(async () => { transcript.items = [folded, ...initial]; transcript.hasMore = false; });
  const options = {
    target: anchor.item, mid: "demo", sid: "chat", fromLink: true, current: () => true, loadEarlier,
    view: { scope: "demo/chat:", transcript: () => transcript as unknown as Transcript, lineFor: () => undefined, beginSeek: () => scroller, land: vi.fn() },
  };
  return { options, transcript, loadEarlier, row, scroller, land: vi.fn(), light: vi.fn(), flash: vi.fn() };
}

beforeEach(() => {
  vi.resetAllMocks();
  vi.stubGlobal("CSS", { escape: (id: string) => id });
  vi.stubGlobal("Highlight", class {});
});

afterEach(() => {
  openPanel(null);
  resetMessagePinsForTests();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

function numericStar(text: string, omitted: number, generation?: string): Star {
  return { id: "saved", machine_id: "demo", session_id: "chat", item_id: "8#0", conversation: "agent", role: "user",
    title: "Trip", speaker: "", written_at: "2026-12-10T01:00:00Z", starred_at: "2026-12-10T01:00:10Z",
    input_generation: generation, text, omitted_chars: omitted };
}

function numericLink(star: Star) {
  const route = starRoute(star);
  if (route.name !== "session" || !route.at) throw new Error("Missing numeric jump");
  return route.at;
}

describe("numeric input jumps", () => {
  it.each([3999, 4000, 4001, 4017])("checks %i Unicode code points and the omitted count", async (n) => {
    const generation = "a".repeat(32);
    const text = "🧭".repeat(3998) + "a" + (n > 4000 ? " " + "🌍".repeat(n - 4000) : "b".repeat(n - 3999));
    const snapshot = [...text].slice(0, 4000).join("");
    const omitted = Math.max(0, n - 4000);
    const item: Item = { id: "8#0", seq: 8, role: "user", kind: "text", text, ts: "2026-12-10T02:00:00Z", input_generation: generation };
    const h = harness([item]);
    const opened = vi.fn(() => true);
    vi.spyOn(window, "requestAnimationFrame").mockImplementation((f) => { f(0); return 1; });
    const jump = (star: Star) => landMessage({ ...h.options, target: numericLink(star), view: { ...h.options.view, openDetached: opened } });
    const star = numericStar(snapshot, omitted, generation);
    await jump(star);
    expect(opened).toHaveBeenCalledOnce();
    expect(mocks.fullItem).not.toHaveBeenCalled();
    h.transcript.items = [{ ...item, text: "clipped", full_size: 50000 }];
    mocks.fullItem.mockResolvedValue(item);
    await jump(star);
    expect(opened).toHaveBeenCalledTimes(2);
    await jump({ ...star, omitted_chars: omitted + 1 });
    await jump({ ...star, input_generation: undefined });
    await jump({ ...star, input_generation: "b".repeat(32) });
    expect(opened).toHaveBeenCalledTimes(2);
    expect(mocks.toast).toHaveBeenCalledTimes(3);
  });

  it("separates missing and epoch times and opens only verified blocks", async () => {
    const generation = "a".repeat(32);
    const epoch = "1970-01-01T00:00:00Z";
    const item: Item = { id: "8#0", seq: 8, role: "user", kind: "text", text: "Train", input_generation: generation };
    const h = harness([item]);
    const opened = vi.fn(() => true);
    vi.spyOn(window, "requestAnimationFrame").mockImplementation((f) => { f(0); return 1; });
    const jump = (target: string) => landMessage({ ...h.options, target, view: { ...h.options.view, openDetached: opened } });
    const pin = { mid: "demo", sid: "chat", id: item.id, role: "user" } as const;
    const missing = savedInputTarget(item.id, item.role);
    const zero = savedInputTarget(item.id, item.role, epoch);
    expect(missing).not.toBe(zero);
    pinMessage(pin, "Train");
    await jump(missing);
    await jump("input-at:0:8#0");
    expect(getPanel()).toMatchObject({ kind: "message", text: "Train" });
    expect(opened).not.toHaveBeenCalled();
    resetMessagePinsForTests();
    pinMessage({ ...pin, generation }, "Train");
    await jump(missing);
    await jump("input-at:0:8#0");
    expect(opened).toHaveBeenCalledTimes(2);
    const replacement = { ...item, input_generation: "b".repeat(32), ts: epoch };
    h.transcript.items = [replacement];
    mocks.fullItem.mockResolvedValue(replacement);
    await jump(missing);
    expect(opened).toHaveBeenCalledTimes(2);
    resetMessagePinsForTests();
    pinMessage({ ...pin, ts: epoch }, "Train");
    await jump(zero);
    await jump("input-at:0:8#0");
    expect(opened).toHaveBeenCalledTimes(4);
    h.transcript.items = [item];
    mocks.fullItem.mockResolvedValue(item);
    await jump(zero);
    expect(opened).toHaveBeenCalledTimes(4);
  });
});

describe("comment jumps through transcript history", () => {
  it("opens an exact numeric ID when reparsing changes only its fallback time", async () => {
    const generation = "a".repeat(32);
    const item: Item = { id: "8#0", input_generation: generation, seq: 8, kind: "text", role: "user", ts: "2026-12-10T01:01:00Z", text: "Train" };
    const h = harness([item]);
    const opened = vi.fn(() => true);
    const ts = "2026-12-10T01:00:00Z";
    pinMessage({ mid: "demo", sid: "chat", id: item.id, role: "user", ts, generation }, "Train");
    const target = savedInputTarget(item.id, item.role, ts);
    vi.spyOn(window, "requestAnimationFrame").mockImplementation((f) => { f(0); return 1; });
    await landMessage({ ...h.options, target, view: { ...h.options.view, openDetached: opened } });
    expect(opened).toHaveBeenCalledWith(item.id, undefined);
    expect(mocks.fullItem).not.toHaveBeenCalled();
    const star = numericLink(numericStar("Train", 0, generation));
    await landMessage({ ...h.options, target: star, view: { ...h.options.view, openDetached: opened } });
    expect(opened).toHaveBeenCalledTimes(2);
    h.transcript.items = [{ ...item, text: "A different message" }];
    mocks.fullItem.mockResolvedValue(h.transcript.items[0]);
    for (const link of [target, star]) {
      await landMessage({ ...h.options, target: link, view: { ...h.options.view, openDetached: opened } });
    }
    expect(opened).toHaveBeenCalledTimes(2);
    expect(mocks.toast).toHaveBeenCalledTimes(2);
  });

  it("locates the precise saved block and refuses a different user message at a reused position", async () => {
    const item: Item = { id: "orca-msg-YW5zd2Vy#0", previous_item_id: "8#0", seq: 8, kind: "text",
      role: "user", ts: "2026-12-10T01:00:00Z", text: "Train" };
    const h = harness([{ ...item, id: "another", previous_item_id: "8#1" }, item]);
    const opened = vi.fn(() => true);
    const target = savedInputTarget("8#0", "user", item.ts);
    vi.spyOn(window, "requestAnimationFrame").mockImplementation((f) => { f(0); return 1; });
    const options = { ...h.options, target, view: { ...h.options.view, openDetached: opened } };
    await landMessage(options);
    expect(opened).toHaveBeenCalledWith(item.id, undefined);
    expect(mocks.fullItem).not.toHaveBeenCalled();
    h.transcript.items = [{ ...item, id: "replacement", ts: "2026-12-10T01:00:01Z" }];
    mocks.fullItem.mockResolvedValue(h.transcript.items[0]);
    await landMessage(options);
    expect(mocks.fullItem).toHaveBeenCalledWith("demo", "chat", "8#0");
    expect(opened).toHaveBeenCalledTimes(1);
    expect(mocks.toast).toHaveBeenCalledOnce();

    h.transcript.items = [];
    mocks.fullItem.mockResolvedValue(item);
    await landMessage({ ...options, view: { ...options.view, openEarlierItem: async () => true } });
    expect(opened).toHaveBeenCalledTimes(2);
    expect(opened).toHaveBeenLastCalledWith(item.id, undefined);
    await landMessage({ ...options, target: savedInputTarget("8#0", "user") });
    expect(opened).toHaveBeenCalledTimes(2);
  });
  it("opens a fold found after paging and highlights the whole reply if the displayed words changed", async () => {
    mocks.fullItem.mockResolvedValue(old);
    const h = harness([reply("latest#0", 100, "Newer reply")], true);
    h.row.textContent = "已修改的回复。";
    await landComment(h.options, anchor, anchor.exact, h.land, h.light, h.flash);
    await vi.waitFor(() => expect(h.light).toHaveBeenCalledWith(h.row));
    expect(h.loadEarlier).toHaveBeenCalledOnce();
    expect(h.transcript.expandFold).toHaveBeenCalledWith(folded);
    expect(h.land).toHaveBeenCalledWith(h.row, expect.any(Number));
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("recovers a draft without an item ID by scanning older compacted Markdown", async () => {
    mocks.loadFold.mockResolvedValue([old]);
    const h = harness([reply("latest#0", 100, "Newer reply")], true);
    h.row.textContent = "已修改的回复。";
    await landComment(h.options, undefined, anchor.exact, h.land, h.light, h.flash);
    expect(h.loadEarlier).toHaveBeenCalledOnce();
    expect(mocks.loadFold).toHaveBeenCalledWith("demo", "chat", folded);
    expect(h.transcript.expandFold).toHaveBeenCalledWith(folded);
    expect(h.light).toHaveBeenCalledWith(h.row);
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("waits for the first read even when a cached page has already drawn", async () => {
    const h = harness([reply("cached#0", 40, "Cached reply")]);
    h.transcript.firstRead = false;
    const jump = landComment(h.options, undefined, anchor.exact, h.land, h.light, h.flash);
    await Promise.resolve();
    expect(mocks.toast).not.toHaveBeenCalled();
    h.transcript.items = [old];
    h.transcript.firstRead = true;
    h.row.textContent = "旧回复里另有一些文字。";
    h.scroller.append(h.row);
    await jump;
    await vi.waitFor(() => expect(h.light).toHaveBeenCalledWith(h.row));
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("does not jump to the wrong reply when the old quote matches multiple messages", async () => {
    const h = harness([old, reply("different#0", 50, old.text!)]);
    await landComment(h.options, undefined, anchor.exact, h.land, h.light, h.flash);
    expect(h.land).not.toHaveBeenCalled();
    expect(h.light).not.toHaveBeenCalled();
  });

  it("routes detached search hits to openDetached instead of falling back to a nearby timeline row (R17)", async () => {
    const detachedItem = reply("detached#0", 25, "Detached patrol output");
    const h = harness([detachedItem]);
    const opened: string[] = [];
    const endSeek = vi.fn();
    await landSearchHit(detachedItem.id, undefined, {
      ...h.options.view,
      endSeek,
      lineFor: () => "preceding-owner-line",
      openDetached: (id) => {
        opened.push(id);
        return true;
      },
    }, () => true);
    expect(opened).toEqual([detachedItem.id]);
    expect(endSeek).toHaveBeenCalledOnce();
    expect(h.options.view.land).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();
  });
});
