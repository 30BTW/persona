// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { TIMELINE_ENTRY_CLASSES } from "../../lib/assistant-timeline-wire";
import { receiveFeedItems, type FeedItem } from "../../lib/feed";
import { resetManagerChoice } from "../../lib/manager-choice";
import { resetRoster, setRoster } from "../../lib/managers";
import { applyCompleteSessions, getState, reset, type ItemsEvent } from "../../lib/store";
import type { Item, Session } from "../../lib/types";
import { forgetExpanded } from "./expanded";

// What the hub answers, through the real transcript and feed readers, to what the timeline draws (#45094).

await initI18n("en");

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});
vi.mock("../shell/chat/Composer", async (load) => ({ ...await load<typeof import("../shell/chat/Composer")>(), Composer: () => null }));
vi.mock("../../lib/panel", async (load) => ({ ...await load<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
const placements = vi.hoisted(() => ({ value: undefined as unknown }));
vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()), usePublicUIPlacements: () => placements.value,
}));
const live = vi.hoisted(() => new Set<(event: ItemsEvent) => void>());
vi.mock("../../lib/store", async (original) => {
  const store = await original<typeof import("../../lib/store")>();
  return { ...store, listenSession: (...args: Parameters<typeof store.listenSession>) => {
    const { items } = args[2], off = store.listenSession(...args);
    if (items) live.add(items);
    return () => { if (items) live.delete(items); off(); };
  } };
});
const { ChatView } = await import("../shell/chat/ChatView");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "hub", MAIN = "main-chat", MANAGER = "manager-a";
const row: Session = { machine_id: MID, session_id: MAIN, title: "Persona", cwd: "/example", status: "idle", state: "idle", assistant: true };
const assistant = { machine_id: MID, main: MAIN, leaders: [], conversations: [row], manager: MANAGER };
const roster = { managers: [{ id: MANAGER, name: "A", online: true, feed_tail: true, assistant_timeline_v1: true }], default: MANAGER };
const { cases } = JSON.parse(readFileSync("../spec/fixtures/background-fold/cases.json", "utf8")) as {
  cases: { name: string; items: Item[] }[];
};
const failedRound = cases.find((c) => c.name === "failed_tool_then_failed_reply")!.items;
const FAILURE = "The remote endpoint timed out.";
const owner = (seq: number, minute: number, text: string): Item[] => [
  { id: `o${seq}#0`, seq, ts: `2026-12-21T08:${minute}:00Z`, role: "user", kind: "text", text, client_msg_id: `o${seq}` },
  { id: `o${seq + 1}#0`, seq: seq + 1, ts: `2026-12-21T08:${minute}:30Z`, role: "assistant", kind: "text", text: `Answer to ${text}` },
];
const answered = [...owner(10, 10, "First"), ...owner(20, 40, "Second")];
/** The failed round as it would be recorded later in the chat. */
const failedLater = failedRound.map((it): Item => ({
  ...it, id: `late-${it.id}`, seq: it.seq + 30, ts: it.ts!.replace("T08:0", "T08:5"),
  ...(it.tool_use_id ? { tool_use_id: `late-${it.tool_use_id}` } : {}),
}));

/** One transcript read as the hub answers it (durablehistory FinalizePage): only a page asked for with `timeline_meta`
 *  has verdicts, only one asked for with folding has marks, a catch-up (`after_seq`) has neither, and neither covers the
 *  last round of an older page (`before_seq`), which may go on after it. */
function readItems(transcript: readonly Item[], query: URLSearchParams) {
  const common = { history: "h1", to_seq: transcript.at(-1)!.seq };
  if (query.has("after_seq")) return { ...common, items: transcript.filter((it) => it.seq > Number(query.get("after_seq"))) };
  const before = Number(query.get("before_seq") ?? Infinity);
  const upTo = transcript.filter((it) => it.seq < before);
  const opens = (it: Item) => it.role === "user" && it.kind === "text";
  const from = upTo.filter(opens).at(-Number(query.get("turns")))?.seq ?? 0;
  const page = upTo.filter((it) => it.seq >= from);
  const tail = page.findLast(opens)?.seq;
  const failures = page.filter((it) => it.role === "assistant" && it.is_error).map((it) => {
    const open = page.findLast((o) => opens(o) && o.seq < it.seq)!;
    return { open, last: it };
  }).filter(({ open }) => before === Infinity || open.seq !== tail);
  const marked = query.has("fold_background") || query.has("fold_classes") ? failures.map(({ last }) => last.id) : [];
  return {
    ...common, has_more: page[0]?.seq !== transcript[0].seq,
    items: page.map((it) => marked.includes(it.id) ? { ...it, supervision_user: true } : it),
    ...(query.get("timeline_meta") === "1" ? { timeline_entries: failures.map(({ open, last }) => ({
      id: `transcript:round:${open.id}`, class_id: "patrol_followup", eligibility: "locked_outside", lock_reason: "failure_or_alert",
      anchor: { source_kind: "transcript", seq: open.seq, through_seq: last.seq, at: open.ts, source_rank: 10 },
    })) } : {}),
  };
}
const today = (extra: Record<string, unknown> = {}) => ({ date: "2026-12-21", done: [{ id: "t1", title: "Weekly backup" }], ...extra });
const card = (id: string, minute: number, kind: FeedItem["kind"], body: Record<string, unknown>): FeedItem =>
  ({ id, conversation: MAIN, at: `2026-12-21T08:${minute}:00Z`, kind, body });
const meta = (item: FeedItem, class_id: string, lock_reason?: string) => ({
  id: `feed:${item.id}`, class_id, eligibility: lock_reason ? "locked_outside" : "movable", ...(lock_reason ? { lock_reason } : {}),
  anchor: { source_kind: "feed", item_id: item.id, at: item.at, source_rank: 20 },
});
const everyClassInside = {
  layout: { owner: { kind: "hub_public", hub_scope: "hub-a", manager_id: MANAGER }, revision: "r1", baseline: [], overrides: [], timeline: { adopted: true, baseline: [], overrides: [] } },
  recommendation: { digest: "d", baseline: [] }, effective: [],
  effective_timeline: [{ scope: "global", grouping: "adjacent", entries: TIMELINE_ENTRY_CLASSES.map((class_id) => ({ class_id, position: "inside" })) }],
};

let host: HTMLDivElement, root: Root, answer: { feed: FeedItem[]; feedMeta: unknown[]; items: Item[] }, reads: URLSearchParams[];

beforeEach(() => {
  setToken("tok");
  localStorage.setItem("persona.token", "tok");
  forgetExpanded();
  reset();
  placements.value = undefined;
  answer = { feed: [], feedMeta: [], items: [...failedRound, ...answered] };
  reads = [];
  setRoster(roster);
  Object.assign(getState(), { loaded: true, pushGrading: true, features: ["assistant_timeline_v1"], assistant });
  applyCompleteSessions([row]);
  history.replaceState(null, "", `/persona/${MAIN}`);
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, "http://localhost");
    if (url.pathname.endsWith("/api/v1/managers")) return Response.json(roster);
    if (url.pathname.endsWith("/api/v1/assistant")) return Response.json(assistant);
    if (url.pathname.endsWith("/feed")) return Response.json({
      items: url.searchParams.has("tail") || url.searchParams.has("since") ? answer.feed : [], watermark: "2026-12-21T09:00:00Z", next_cursor: "",
      ...(url.searchParams.get("timeline_meta") === "1" ? { timeline_entries: answer.feedMeta } : {}),
    });
    if (url.pathname.endsWith(`/${MAIN}/items`) && !url.searchParams.has("user_inputs")) {
      reads.push(url.searchParams);
      return Response.json(readItems(answer.items, url.searchParams));
    }
    return Response.json({});
  }));
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  history.replaceState(null, "", "/");
  reset();
  resetRoster();
  resetManagerChoice();
  setToken("");
  localStorage.clear();
  vi.unstubAllGlobals();
});

const settle = async () => { for (let i = 0; i < 8; i++) await act(async () => { await vi.dynamicImportSettled(); }); };
async function open() {
  await act(async () => { root.render(<ChatView mid={MID} sid={MAIN} assistant />); });
  await settle();
}
const groups = () => [...host.querySelectorAll("[data-background-fold-group]")];

const SETTINGS = [["default settings", undefined], ["every category in the background group", everyClassInside]] as const;

describe.each(SETTINGS)("a failed round with %s", (_name, layout) => {
  beforeEach(() => { placements.value = layout; });
  const shown = () => {
    expect(host.textContent).toContain(FAILURE);
    expect(groups()).toHaveLength(0);
  };

  it("shows its text on the newest page", async () => {
    answer.items = [...answered, ...failedLater];
    await open();
    shown();
  });

  it("shows its text at the end of an older page, before what came after it", async () => {
    await open();
    expect(reads.some((query) => query.get("before_seq") === "10")).toBe(true);
    shown();
    const order = [FAILURE, "Answer to First", "Answer to Second"].map((text) => host.textContent!.indexOf(text));
    expect(order).toEqual([...order].sort((a, b) => a - b));
  });

  it("shows its text when it comes in a catch-up while the page is open, and after reopening", async () => {
    answer.items = answered;
    await open();
    expect(host.textContent).not.toContain(FAILURE);
    answer.items = [...answered, ...failedLater];
    // A push that starts past what the page has: it reads what is between.
    await act(async () => { for (const push of live) push({ machine_id: MID, session_id: MAIN, history: "h1", items: [], from_seq: 34, to_seq: 34 }); });
    await act(async () => { await vi.waitFor(() => expect(reads.at(-1)!.get("after_seq")).toBe("21"), { timeout: 5_000 }); });
    await settle();
    shown();
    const before = host.textContent!.indexOf("Answer to Second");
    expect(before).toBeLessThan(host.textContent!.indexOf(FAILURE));
    await act(async () => root.unmount());
    root = createRoot(host);
    await open();
    shown();
    expect(host.textContent!.indexOf("Answer to Second")).toBeLessThan(host.textContent!.indexOf(FAILURE));
  });
});

it("shows a failed round's text from a hub that sends no verdict and no mark", async () => {
  answer.items = [...answered, ...failedLater];
  const fetchItems = vi.mocked(fetch).getMockImplementation()!;
  vi.mocked(fetch).mockImplementation(async (input, init) => {
    const url = String(input);
    if (!url.includes(`/${MAIN}/items`)) return fetchItems(input, init);
    return fetchItems(url.replace(/&(?:timeline_meta|fold_background|fold_classes)=[^&]*/g, ""), init);
  });
  await open();
  expect(host.textContent).toContain(FAILURE);
  expect(groups()).toHaveLength(0);
});

it("folds Today and a completion notice set to the background group, in place, and keeps locked ones out", async () => {
  placements.value = everyClassInside;
  const done = card("done", 20, "notice", { text: "Build artifacts verified.", state: "done" });
  const fine = card("today-ok", 21, "today", today());
  const broken = card("today-bad", 45, "today", today({ failed: [{ id: "t2", title: "Nightly sync broke" }], failed_total: 1 }));
  answer.feed = [done, fine, broken];
  answer.feedMeta = [meta(done, "task_done_notice"), meta(fine, "today_briefing"), meta(broken, "today_briefing", "failure_or_alert")];
  await open();
  expect(groups()).toHaveLength(1);
  expect(groups()[0].getAttribute("data-background-fold-count")).toBe("2");
  expect(host.textContent).not.toContain("Build artifacts verified.");
  const order = ["Answer to First", groups()[0].textContent!, "Second"].map((text) => host.textContent!.indexOf(text));
  expect(order).toEqual([...order].sort((a, b) => a - b));
  expect(order).not.toContain(-1);
  await act(async () => { groups()[0].querySelector("button")!.click(); });
  await settle();
  expect(host.textContent!.indexOf("Build artifacts verified.")).toBeLessThan(host.textContent!.indexOf("Weekly backup"));
  expect(host.querySelectorAll("[data-background-fold-feed]")).toHaveLength(2);
});

it("leaves the same cards on the timeline until the layout is adopted", async () => {
  const done = card("done", 20, "notice", { text: "Build artifacts verified.", state: "done" });
  answer.feed = [done];
  answer.feedMeta = [meta(done, "task_done_notice")];
  await open();
  expect(host.textContent).toContain("Build artifacts verified.");
});

it("shows a card pushed live until the hub says it may move, and again once its body fails", async () => {
  placements.value = everyClassInside;
  await open();
  const done = card("done", 50, "notice", { text: "Build artifacts verified.", state: "done" });
  answer.feed = [done];
  answer.feedMeta = [meta(done, "task_done_notice")];
  await act(async () => { receiveFeedItems([done]); });
  await settle();
  expect(groups()).toHaveLength(1);
  const failed = card("done", 50, "notice", { text: "Build artifacts are corrupt.", state: "failed" });
  answer.feed = [failed];
  answer.feedMeta = [meta(failed, "task_done_notice", "failure_or_alert")];
  await act(async () => { receiveFeedItems([failed]); });
  expect(host.textContent).toContain("Build artifacts are corrupt.");
  await settle();
  expect(host.textContent).toContain("Build artifacts are corrupt.");
  expect(groups()).toHaveLength(0);
});
