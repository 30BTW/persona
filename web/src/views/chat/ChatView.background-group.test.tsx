// @vitest-environment jsdom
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
const backgroundFoldFiles = import.meta.glob<{ cases: { name: string; items: Item[] }[] }>(
  "../../../../spec/fixtures/background-fold/cases.json",
  { eager: true, import: "default" },
);
const { cases } = backgroundFoldFiles["../../../../spec/fixtures/background-fold/cases.json"]!;
const failedRound = cases.find((c) => c.name === "failed_tool_then_failed_reply")!.items;
const quietRound = cases.find((c) => c.name === "quiet_patrol")!.items;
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
function readItems(transcript: readonly Item[], query: URLSearchParams, extraRoundMeta: readonly unknown[] = []) {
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
  const pageSeqs = new Set(page.map((it) => it.seq));
  const roundMeta = extraRoundMeta.filter((entry) => {
    const anchor = (entry as { anchor?: { seq?: number } }).anchor;
    return anchor?.seq !== undefined && pageSeqs.has(anchor.seq);
  });
  return {
    ...common, has_more: page[0]?.seq !== transcript[0].seq,
    items: page.map((it) => marked.includes(it.id) ? { ...it, supervision_user: true } : it),
    ...(query.get("timeline_meta") === "1" ? { timeline_entries: [
      ...failures.map(({ open, last }) => ({
        id: `transcript:round:${open.id}`, class_id: "patrol_followup", eligibility: "locked_outside", lock_reason: "failure_or_alert",
        anchor: { source_kind: "transcript", seq: open.seq, through_seq: last.seq, at: open.ts, source_rank: 10 },
      })),
      ...roundMeta,
    ] } : {}),
  };
}
const today = (extra: Record<string, unknown> = {}) => ({ date: "2026-12-21", done: [{ id: "t1", title: "Weekly backup" }], ...extra });
const card = (id: string, minute: number, kind: FeedItem["kind"], body: Record<string, unknown>): FeedItem =>
  ({ id, conversation: MAIN, at: `2026-12-21T08:${minute}:00Z`, kind, body });
const cardAt = (id: string, at: string, kind: FeedItem["kind"], body: Record<string, unknown>): FeedItem =>
  ({ id, conversation: MAIN, at, kind, body });
const meta = (item: FeedItem, class_id: string, lock_reason?: string) => ({
  id: `feed:${item.id}`, class_id, eligibility: lock_reason ? "locked_outside" : "movable", ...(lock_reason ? { lock_reason } : {}),
  anchor: { source_kind: "feed", item_id: item.id, at: item.at, source_rank: 20 },
});
const everyClassInside = {
  layout: { owner: { kind: "hub_public", hub_scope: "hub-a", manager_id: MANAGER }, revision: "r1", baseline: [], overrides: [], timeline: { adopted: true, baseline: [], overrides: [] } },
  recommendation: { digest: "d", baseline: [] }, effective: [],
  effective_timeline: [{ scope: "global", grouping: "adjacent", entries: TIMELINE_ENTRY_CLASSES.map((class_id) => ({ class_id, position: "inside" })) }],
};
const layoutWithOutside = (...outsideClasses: string[]) => {
  const outside = new Set(outsideClasses);
  return {
    ...everyClassInside,
    effective_timeline: [{
      scope: "global",
      grouping: "adjacent",
      entries: TIMELINE_ENTRY_CLASSES.map((class_id) => ({
        class_id,
        position: outside.has(class_id) ? "outside" : "inside",
      })),
    }],
  };
};
const quietSupervision: Item[] = [
  { id: "sup1#0", seq: 31, ts: "2026-12-21T08:51:00Z", role: "user", kind: "text", text: "Check background tasks.", source: { kind: "supervision" }, injected: { kind: "system", state: "supervise", line: "Supervision" } },
  { id: "sup2#0", seq: 32, ts: "2026-12-21T08:51:10Z", role: "assistant", kind: "tool_use", tool_use_id: "sup-call-2", tool_name: "mcp__persona__supervision_finish", tool_input: { visibility: "silent", summary: "All clear." } },
  { id: "sup3#0", seq: 33, ts: "2026-12-21T08:51:15Z", role: "user", kind: "tool_result", tool_use_id: "sup-call-2", text: '{"visibility":"silent"}' },
];
const quietScheduledTask: Item[] = [
  { id: "st1#0", seq: 34, ts: "2026-12-21T08:52:00Z", role: "user", kind: "text", text: "Run morning check.", source: { kind: "scheduled_task", title: "Morning check" } },
  { id: "st2#0", seq: 35, ts: "2026-12-21T08:52:10Z", role: "assistant", kind: "tool_use", tool_use_id: "st-call-2", tool_name: "Bash", tool_input: { command: "date" } },
  { id: "st3#0", seq: 36, ts: "2026-12-21T08:52:15Z", role: "user", kind: "tool_result", tool_use_id: "st-call-2", text: "ok" },
];
const quietRelay: Item[] = [
  { id: "cr1#0", seq: 37, ts: "2026-12-21T08:53:00Z", role: "user", kind: "text", text: "Relay update from side chat.", source: { kind: "conversation", title: "Release desk" } },
  { id: "cr2#0", seq: 38, ts: "2026-12-21T08:53:10Z", role: "assistant", kind: "tool_use", tool_use_id: "cr-call-2", tool_name: "Read", tool_input: { file_path: "README.md" } },
  { id: "cr3#0", seq: 39, ts: "2026-12-21T08:53:15Z", role: "user", kind: "tool_result", tool_use_id: "cr-call-2", text: "ok" },
];
const pendingQuestion: Item[] = [
  { id: "pq1#0", seq: 40, ts: "2026-12-21T08:54:00Z", role: "user", kind: "text", text: "Check pending decision.", source: { kind: "supervision" }, injected: { kind: "system", state: "supervise", line: "Supervision" } },
  { id: "pq2#0", seq: 41, ts: "2026-12-21T08:54:10Z", role: "assistant", kind: "tool_use", tool_use_id: "pq-call-2", tool_name: "mcp__persona__ask_user", tool_input: { questions: [{ question: "Keep the old route?" }] } },
];
const patrolTaskReview: Item[] = [
  { id: "ptr1#0", seq: 42, ts: "2026-12-21T08:55:00Z", role: "user", kind: "text", text: "Review nightly patrol output.", source: { kind: "patrol", title: "Nightly review" }, injected: { kind: "followup", state: "daily", title: "Nightly review", line: "Nightly review" } },
  { id: "ptr2#0", seq: 43, ts: "2026-12-21T08:55:10Z", role: "assistant", kind: "tool_use", tool_use_id: "ptr-call-2", tool_name: "mcp__persona__task_review", tool_input: { verdict: "accepted", note: "Looks good." } },
  { id: "ptr3#0", seq: 44, ts: "2026-12-21T08:55:15Z", role: "user", kind: "tool_result", tool_use_id: "ptr-call-2", text: '{"ok":true}' },
];
const relayAskEscalate: Item[] = [
  { id: "rae1#0", seq: 45, ts: "2026-12-21T08:56:00Z", role: "user", kind: "text", text: "Escalate task internally.", source: { kind: "conversation", title: "Release desk" } },
  { id: "rae2#0", seq: 46, ts: "2026-12-21T08:56:10Z", role: "assistant", kind: "tool_use", tool_use_id: "rae-call-2", tool_name: "mcp__persona__ask_escalate", tool_input: { todo_id: "t1", reason: "needs a rung up" } },
  { id: "rae3#0", seq: 47, ts: "2026-12-21T08:56:15Z", role: "user", kind: "tool_result", tool_use_id: "rae-call-2", text: '{"background":true,"message":"1 card went one level up"}' },
];

let host: HTMLDivElement, root: Root, answer: { feed: FeedItem[]; feedMeta: unknown[]; items: Item[]; itemMeta: unknown[]; watermark?: string }, reads: URLSearchParams[];
let feedRequests: string[];

beforeEach(() => {
  setToken("tok");
  localStorage.setItem("persona.token", "tok");
  forgetExpanded();
  reset();
  placements.value = undefined;
  answer = { feed: [], feedMeta: [], items: [...failedRound, ...answered], itemMeta: [], watermark: "2026-12-21T09:00:00Z" };
  reads = [];
  feedRequests = [];
  setRoster(roster);
  Object.assign(getState(), { loaded: true, pushGrading: true, features: ["assistant_timeline_v1"], assistant });
  applyCompleteSessions([row]);
  history.replaceState(null, "", `/persona/${MAIN}`);
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, "http://localhost");
    if (url.pathname.endsWith("/api/v1/managers")) return Response.json(roster);
    if (url.pathname.endsWith("/api/v1/assistant")) return Response.json(assistant);
    if (url.pathname.endsWith("/feed")) {
      feedRequests.push(url.search);
      // The hub's incremental read only returns rows newer than `since` (the Today card is dated at midnight);
      // the tail read returns the whole initial window. Verdicts are computed for the rows actually returned.
      const since = url.searchParams.get("since");
      const windowItems = since
        ? answer.feed.filter((it) => Date.parse(it.at) > Date.parse(since))
        : url.searchParams.has("tail") ? answer.feed : [];
      const metaIds = new Set(windowItems.map((it) => it.id));
      return Response.json({
        items: windowItems, watermark: answer.watermark, next_cursor: "",
        ...(url.searchParams.get("timeline_meta") === "1"
          ? { timeline_entries: answer.feedMeta.filter((entry) => metaIds.has((entry as { anchor: { item_id: string } }).anchor.item_id)) }
          : {}),
      });
    }
    if (url.pathname.endsWith(`/${MAIN}/items`) && !url.searchParams.has("user_inputs")) {
      reads.push(url.searchParams);
      return Response.json(readItems(answer.items, url.searchParams, answer.itemMeta));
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
    await act(async () => { await vi.waitFor(() => expect(reads.some((query) => query.get("before_seq") === "10")).toBe(true), { timeout: 3_000 }); });
    await settle();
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

it("folds a clean Today briefing pushed live without a refresh, fetching its verdict before its midnight at", async () => {
  placements.value = everyClassInside;
  await open();
  const midnight = "2026-12-21T00:00:00Z";
  const pushed = cardAt("today-live", midnight, "today", today());
  answer.feed = [pushed];
  answer.feedMeta = [meta(pushed, "today_briefing")];
  await act(async () => { receiveFeedItems([pushed]); });
  await settle();
  // The incremental read advances `since` past the midnight card's own timestamp before asking for its verdict.
  const metaRequest = feedRequests.find((q) => q.includes("timeline_meta=1") && q.includes("since="));
  expect(metaRequest).toBeDefined();
  expect(Date.parse(new URLSearchParams(metaRequest!).get("since")!)).toBeLessThan(Date.parse(midnight));
  expect(groups()).toHaveLength(1);
  expect(groups()[0]!.getAttribute("data-background-fold-count")).toBe("1");
});

it("keeps a failed Today briefing pushed live outside the group", async () => {
  placements.value = everyClassInside;
  await open();
  const broken = cardAt("today-live-bad", "2026-12-21T00:00:00Z", "today",
    today({ failed: [{ id: "t2", title: "Nightly sync broke" }], failed_total: 1 }));
  answer.feed = [broken];
  answer.feedMeta = [meta(broken, "today_briefing", "failure_or_alert")];
  await act(async () => { receiveFeedItems([broken]); });
  await settle();
  expect(host.textContent).toContain("Nightly sync broke");
  expect(groups()).toHaveLength(0);
});

it("does not fold a locked-out routed receipt pushed next to a background round", async () => {
  placements.value = everyClassInside;
  answer.items = [...quietRound, ...answered];
  await open();
  const receipt = card("routed-interrupted", 8, "routed", {
    from: "assistant",
    interrupted: true,
    text: "Routed work was interrupted",
  });
  answer.feed = [receipt];
  answer.feedMeta = [meta(receipt, "settled_dispatch", "failure_or_alert")];
  await act(async () => { receiveFeedItems([receipt]); });
  await settle();
  expect(host.textContent).toContain("Routed work was interrupted");
  expect(groups()).toHaveLength(1);
  expect(groups()[0]!.getAttribute("data-background-fold-count")).toBe("1");
  expect(groups()[0]!.textContent).not.toContain("Routed work was interrupted");
});

it("does not let a stale verdict response overwrite a newer failed push", async () => {
  placements.value = everyClassInside;
  await open();
  const done = card("race", 50, "notice", { text: "Build artifacts verified.", state: "done" });
  const failed = card("race", 50, "notice", { text: "Build artifacts are corrupt.", state: "failed" });
  const base = vi.mocked(fetch).getMockImplementation()!;
  const release: (() => void)[] = [];
  let verdictCalls = 0;
  vi.mocked(fetch).mockImplementation(async (input, init) => {
    const u = String(input);
    if (!u.includes("/feed?") || !u.includes("since=")) return base(input, init);
    verdictCalls++;
    // The first verdict read is still in flight when the same card is pushed again with a failure.
    if (verdictCalls === 1) await new Promise<void>((r) => release.push(r));
    const current = verdictCalls === 1 ? done : failed;
    const body = {
      items: [current], watermark: "2026-12-21T09:00:00Z", next_cursor: "",
      timeline_entries: [meta(current, "task_done_notice", current === failed ? "failure_or_alert" : undefined)],
    };
    return Response.json(body);
  });
  await act(async () => { receiveFeedItems([done]); });
  await settle();
  expect(release).toHaveLength(1);
  await act(async () => { receiveFeedItems([failed]); });
  await settle();
  expect(host.textContent).toContain("Build artifacts are corrupt.");
  // Release the stale read: its pre-push readingAt must discard the old body; the queued re-read returns the failure.
  await act(async () => { release[0]!(); });
  await settle();
  expect(host.textContent).toContain("Build artifacts are corrupt.");
  expect(groups()).toHaveLength(0);
});

describe("per-class timeline outside placement (#45548)", () => {
  it("keeps patrol_followup rounds on the timeline when only patrol_followup is set outside, while folding inside classes", async () => {
    placements.value = layoutWithOutside("patrol_followup");
    answer.items = [...quietRound, ...owner(10, 10, "First"), ...quietSupervision];
    await open();

    const latestRead = reads.findLast((query) => query.get("timeline_meta") === "1" && query.has("fold_classes"));
    expect(latestRead).toBeDefined();
    const requestedClasses = latestRead!.get("fold_classes")!.split(",");
    expect(requestedClasses).not.toContain("patrol_followup");
    expect(requestedClasses).toContain("supervision");

    // Only the supervision round (inside) folds into the background group; patrol_followup (outside) stays on the timeline.
    expect(groups()).toHaveLength(1);
    expect(groups()[0]!.getAttribute("data-background-fold-count")).toBe("1");
    expect(host.querySelector('[data-message-source="patrol"]')).not.toBeNull();
    expect(host.querySelector('[data-background-fold-group] [data-message-source="patrol"]')).toBeNull();
    expect(host.textContent).toContain("Answer to First");
  });

  it("keeps other movable classes on the timeline when set outside while folding patrol_followup when set inside", async () => {
    placements.value = layoutWithOutside("scheduled_task", "conversation_relay");
    answer.items = [...quietRound, ...owner(10, 10, "First"), ...quietScheduledTask, ...quietRelay];
    await open();

    // patrol_followup (inside) folds; scheduled_task and conversation_relay (outside) stay directly on the timeline.
    expect(groups()).toHaveLength(1);
    expect(groups()[0]!.getAttribute("data-background-fold-count")).toBe("1");
    expect(host.querySelector('[data-message-source="scheduled_task"]')).not.toBeNull();
    expect(host.querySelector('[data-message-source="conversation"]')).not.toBeNull();
    expect(host.querySelector('[data-background-fold-group] [data-message-source="scheduled_task"]')).toBeNull();
    expect(host.querySelector('[data-background-fold-group] [data-message-source="conversation"]')).toBeNull();
    expect(host.textContent).toContain("Answer to First");
  });

  it("keeps every round on the timeline when all timeline classes are set outside", async () => {
    placements.value = layoutWithOutside(...TIMELINE_ENTRY_CLASSES);
    answer.items = [...quietRound, ...owner(10, 10, "First"), ...quietSupervision, ...quietScheduledTask];
    await open();

    expect(groups()).toHaveLength(0);
    expect(host.querySelector('[data-message-source="patrol"]')).not.toBeNull();
    expect(host.querySelector('[data-message-source="scheduled_task"]')).not.toBeNull();
    expect(host.textContent).toContain("Answer to First");
  });

  it("keeps failures, pending decisions, and owner content outside the background group even when their class is inside", async () => {
    placements.value = everyClassInside;
    Object.assign(getState(), {
      interactions: [{
        id: "ix-pending-1",
        machine_id: MID,
        session_id: MAIN,
        tool_use_id: "pq-call-2",
        kind: "question",
        questions: [{
          question: "Keep the old route?",
          header: "Route",
          options: [
            { label: "Keep", description: "Keep old route" },
            { label: "Switch", description: "Switch route" },
          ],
        }],
        created_at: "2026-12-21T08:54:10Z",
      }],
    });
    answer.items = [...owner(10, 10, "First"), ...failedLater, ...pendingQuestion];
    await open();

    expect(groups()).toHaveLength(0);
    expect(host.textContent).toContain(FAILURE);
    expect(host.textContent).toContain("Answer to First");
    expect(host.textContent).toContain("Keep the old route?");
    const cardEl = host.querySelector("[data-card]");
    expect(cardEl).not.toBeNull();
    expect(cardEl!.textContent).toContain("Keep the old route?");
    expect(cardEl!.closest("[data-background-fold-group]")).toBeNull();
  });

  it("treats settled task_review and ask_escalate rounds as settled_approval across origin class layouts", async () => {
    const roundMeta = [
      {
        id: `transcript:round:${patrolTaskReview[0].id}`,
        class_id: "settled_approval",
        eligibility: "movable",
        anchor: { source_kind: "transcript", seq: patrolTaskReview[0].seq, through_seq: patrolTaskReview[2].seq, at: patrolTaskReview[0].ts, source_rank: 10 },
      },
      {
        id: `transcript:round:${relayAskEscalate[0].id}`,
        class_id: "settled_approval",
        eligibility: "movable",
        anchor: { source_kind: "transcript", seq: relayAskEscalate[0].seq, through_seq: relayAskEscalate[2].seq, at: relayAskEscalate[0].ts, source_rank: 10 },
      },
    ];
    // settled_approval outside while patrol_followup and conversation_relay are inside -> stays outside on the timeline.
    placements.value = layoutWithOutside("settled_approval");
    answer.items = [...owner(10, 10, "First"), ...patrolTaskReview, ...relayAskEscalate];
    answer.itemMeta = roundMeta;
    await open();
    expect(groups()).toHaveLength(0);
    expect(host.querySelector('[data-message-source="patrol"]')).not.toBeNull();
    expect(host.querySelector('[data-message-source="conversation"]')).not.toBeNull();

    // settled_approval inside while patrol_followup and conversation_relay are outside -> folds into background group.
    await act(async () => root.unmount());
    root = createRoot(host);
    placements.value = layoutWithOutside("patrol_followup", "conversation_relay");
    await open();
    expect(groups()).toHaveLength(1);
    expect(groups()[0]!.getAttribute("data-background-fold-count")).toBe("2");
  });

  it("keeps user routed messages, interrupted receipts, and settled task cards outside when pushGrading is off and settled_dispatch is outside", async () => {
    Object.assign(getState(), {
      pushGrading: false,
      todos: [{
        id: "todo-done-1",
        title: "Finished deploy task",
        done_at: "2026-12-21T08:52:12Z",
        created_at: "2026-12-21T08:00:00Z",
        updated_at: "2026-12-21T08:52:12Z",
      }],
    });
    placements.value = {
      ...everyClassInside,
      effective_timeline: [{
        scope: "global",
        grouping: "adjacent",
        entries: TIMELINE_ENTRY_CLASSES.map((class_id) => ({
          class_id,
          position: class_id === "scheduled_task" ? "inside" : "outside",
        })),
      }],
    };
    const userRouted = cardAt("routed-user", "2026-12-21T08:52:05Z", "routed", { text: "Owner routed follow-up" });
    const interruptedReceipt = cardAt("routed-interrupted", "2026-12-21T08:52:08Z", "routed", {
      from: "assistant",
      interrupted: true,
      text: "Routed work was interrupted",
    });
    const settledTaskCard: FeedItem = {
      ...cardAt("task-done-card", "2026-12-21T08:52:12Z", "task", { title: "Finished deploy task" }),
      ref: "todo-done-1",
    };
    answer.items = [...quietScheduledTask, ...owner(50, 55, "Later")];
    answer.feed = [userRouted, interruptedReceipt, settledTaskCard];
    answer.feedMeta = [
      meta(userRouted, "protected", "owner_content"),
      meta(interruptedReceipt, "settled_dispatch", "failure_or_alert"),
      meta(settledTaskCard, "settled_dispatch"),
    ];
    await open();

    // Only the scheduled_task round folds; all three feed cards stay visible outside any background group.
    expect(groups()).toHaveLength(1);
    expect(groups()[0]!.getAttribute("data-background-fold-count")).toBe("1");
    expect(host.textContent).toContain("Owner routed follow-up");
    expect(host.textContent).toContain("Routed work was interrupted");
    expect(host.textContent).toContain("Finished deploy task");
    expect(groups()[0]!.textContent).not.toContain("Owner routed follow-up");
    expect(groups()[0]!.textContent).not.toContain("Routed work was interrupted");
    expect(groups()[0]!.textContent).not.toContain("Finished deploy task");
  });

  it("preserves legacy folding when the timeline layout is not adopted", async () => {
    placements.value = {
      ...layoutWithOutside("patrol_followup"),
      layout: {
        ...everyClassInside.layout,
        timeline: { adopted: false, baseline: [], overrides: [] },
      },
    };
    answer.items = [...quietRound, ...owner(10, 10, "First")];
    await open();

    expect(groups()).toHaveLength(1);
    expect(groups()[0]!.getAttribute("data-background-fold-count")).toBe("1");
  });

  it("keeps a task_plan-only patrol round in patrol_followup across after_seq catch-up without timeline_entries", async () => {
    const base = owner(10, 10, "First");
    const patrolTaskPlan: Item[] = [
      { id: "tp1#0", seq: 20, ts: "2026-12-21T08:20:00Z", role: "user", kind: "text", text: "Plan nightly job", source: { kind: "patrol", title: "Nightly plan" }, injected: { kind: "followup", state: "daily", title: "Nightly plan", line: "Nightly plan" } },
      { id: "tp2#0", seq: 21, ts: "2026-12-21T08:20:10Z", role: "assistant", kind: "tool_use", tool_use_id: "tp-call", tool_name: "mcp__persona__task_plan", tool_input: { tasks: [{ title: "Run backup" }] } },
      { id: "tp3#0", seq: 22, ts: "2026-12-21T08:20:15Z", role: "user", kind: "tool_result", tool_use_id: "tp-call", text: '{"plan_id":"plan-started-1","state":"started"}' },
    ];
    // patrol_followup=outside + settled_approval=inside: after_seq catch-up keeps task_plan patrol round outside.
    placements.value = layoutWithOutside("patrol_followup");
    answer.items = base;
    await open();
    answer.items = [...base, ...patrolTaskPlan];
    await act(async () => { for (const push of live) push({ machine_id: MID, session_id: MAIN, history: "h1", items: [], from_seq: 22, to_seq: 22 }); });
    await act(async () => { await vi.waitFor(() => expect(reads.at(-1)!.get("after_seq")).toBe("11"), { timeout: 5_000 }); });
    await settle();
    expect(groups()).toHaveLength(0);
    expect(host.querySelector('[data-message-source="patrol"]')).not.toBeNull();

    // Reverse: patrol_followup=inside + settled_approval=outside: after_seq catch-up folds the task_plan patrol round.
    await act(async () => root.unmount());
    root = createRoot(host);
    reads = [];
    placements.value = layoutWithOutside("settled_approval");
    answer.items = base;
    await open();
    answer.items = [...base, ...patrolTaskPlan];
    await act(async () => { for (const push of live) push({ machine_id: MID, session_id: MAIN, history: "h1", items: [], from_seq: 22, to_seq: 22 }); });
    await act(async () => { await vi.waitFor(() => expect(reads.at(-1)!.get("after_seq")).toBe("11"), { timeout: 5_000 }); });
    await settle();
    expect(groups()).toHaveLength(1);
    expect(groups()[0]!.getAttribute("data-background-fold-count")).toBe("1");
  });

  it("keeps missing/unknown-verdict task_review visible on after_seq catch-up while folding accepted review as settled_approval", async () => {
    const base = owner(10, 10, "First");
    const unknownReview: Item[] = [
      { id: "ur1#0", seq: 20, ts: "2026-12-21T08:20:00Z", role: "user", kind: "text", text: "Review with empty input", source: { kind: "patrol", title: "Empty verdict review" }, injected: { kind: "followup", state: "daily", title: "Empty verdict review", line: "Empty verdict review" } },
      { id: "ur2#0", seq: 21, ts: "2026-12-21T08:20:10Z", role: "assistant", kind: "tool_use", tool_use_id: "ur-call", tool_name: "mcp__persona__task_review", tool_input: {} },
      { id: "ur3#0", seq: 22, ts: "2026-12-21T08:20:15Z", role: "user", kind: "tool_result", tool_use_id: "ur-call", text: '{"ok":true}' },
    ];
    const futureReview: Item[] = [
      { id: "fr1#0", seq: 23, ts: "2026-12-21T08:21:00Z", role: "user", kind: "text", text: "Review with unknown verdict", source: { kind: "patrol", title: "Unknown verdict review" }, injected: { kind: "followup", state: "daily", title: "Unknown verdict review", line: "Unknown verdict review" } },
      { id: "fr2#0", seq: 24, ts: "2026-12-21T08:21:10Z", role: "assistant", kind: "tool_use", tool_use_id: "fr-call", tool_name: "mcp__persona__task_review", tool_input: { verdict: "future_verdict" } },
      { id: "fr3#0", seq: 25, ts: "2026-12-21T08:21:15Z", role: "user", kind: "tool_result", tool_use_id: "fr-call", text: '{"ok":true}' },
    ];
    const acceptedReview: Item[] = [
      { id: "ar1#0", seq: 26, ts: "2026-12-21T08:22:00Z", role: "user", kind: "text", text: "Review accepted", source: { kind: "patrol", title: "Accepted review" }, injected: { kind: "followup", state: "daily", title: "Accepted review", line: "Accepted review" } },
      { id: "ar2#0", seq: 27, ts: "2026-12-21T08:22:10Z", role: "assistant", kind: "tool_use", tool_use_id: "ar-call", tool_name: "mcp__persona__task_review", tool_input: { verdict: "accepted" } },
      { id: "ar3#0", seq: 28, ts: "2026-12-21T08:22:15Z", role: "user", kind: "tool_result", tool_use_id: "ar-call", text: '{"ok":true}' },
    ];

    // Even with every class inside, missing/unknown-verdict task_review stays fail-visible on after_seq catch-up.
    placements.value = everyClassInside;
    answer.items = base;
    await open();
    answer.items = [...base, ...unknownReview, ...futureReview];
    await act(async () => { for (const push of live) push({ machine_id: MID, session_id: MAIN, history: "h1", items: [], from_seq: 25, to_seq: 25 }); });
    await act(async () => { await vi.waitFor(() => expect(reads.at(-1)!.get("after_seq")).toBe("11"), { timeout: 5_000 }); });
    await settle();
    expect(groups()).toHaveLength(0);
    expect(host.querySelectorAll('[data-message-source="patrol"]')).toHaveLength(2);

    // Positive control: settled accepted task_review folds as settled_approval even with patrol_followup=outside.
    await act(async () => root.unmount());
    root = createRoot(host);
    reads = [];
    placements.value = layoutWithOutside("patrol_followup");
    answer.items = base;
    await open();
    answer.items = [...base, ...acceptedReview];
    await act(async () => { for (const push of live) push({ machine_id: MID, session_id: MAIN, history: "h1", items: [], from_seq: 28, to_seq: 28 }); });
    await act(async () => { await vi.waitFor(() => expect(reads.at(-1)!.get("after_seq")).toBe("11"), { timeout: 5_000 }); });
    await settle();
    expect(groups()).toHaveLength(1);
    expect(groups()[0]!.getAttribute("data-background-fold-count")).toBe("1");
  });
});
