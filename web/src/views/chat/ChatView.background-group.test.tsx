// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { TIMELINE_ENTRY_CLASSES } from "../../lib/assistant-timeline-wire";
import { receiveFeedItems, type FeedItem } from "../../lib/feed";
import { resetManagerChoice } from "../../lib/manager-choice";
import { resetRoster, setRoster } from "../../lib/managers";
import { applyCompleteSessions, getState, reset } from "../../lib/store";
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
const items = [...failedRound, ...owner(10, 10, "First"), ...owner(20, 40, "Second")];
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

let host: HTMLDivElement, root: Root, answer: { feed: FeedItem[]; feedMeta: unknown[]; locked: boolean };

beforeEach(() => {
  setToken("tok");
  localStorage.setItem("persona.token", "tok");
  forgetExpanded();
  reset();
  placements.value = undefined;
  answer = { feed: [], feedMeta: [], locked: true };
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
    if (url.pathname.endsWith(`/${MAIN}/items`)) return Response.json({
      items, has_more: false, history: "h1", to_seq: 21,
      ...(answer.locked && url.searchParams.get("timeline_meta") === "1" ? { timeline_entries: [{
        id: "transcript:round:u1#0", class_id: "patrol_followup", eligibility: "locked_outside", lock_reason: "failure_or_alert",
        anchor: { source_kind: "transcript", seq: 1, through_seq: 4, at: failedRound[0].ts, source_rank: 10 },
      }] } : {}),
    });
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

it.each([["default settings", undefined], ["every category in the background group", everyClassInside]])(
  "shows a failed round's text without a click with %s", async (_name, layout) => {
    placements.value = layout;
    await open();
    expect(host.textContent).toContain("Answer to First");
    expect(host.textContent).toContain(FAILURE);
    expect(groups()).toHaveLength(0);
  });

it("keeps today's folding for a hub that sends no verdict", async () => {
  answer.locked = false;
  await open();
  expect(groups()).toHaveLength(1);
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
