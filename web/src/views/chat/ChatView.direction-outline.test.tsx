// @vitest-environment jsdom
// The direction question outline (#38708) pinned above a conversation is opt-in twice over: its placement
// (core/conversation.question-outline, hidden by default) and its Labs switch (off by default). Until both are on the
// chat draws neither the outline nor its Open outline bar, loads none of it and reads nothing about it. With both on,
// the main conversation and a direction's carry it; an empty outline stays a slim bar.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import { initI18n } from "../../i18n";

await initI18n("en");

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: q.includes("pointer: fine"), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../shell/chat/Composer", async (importOriginal) => ({ ...await importOriginal<typeof import("../shell/chat/Composer")>(), Composer: () => null }));
const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  history: "h1" as string | undefined,
  replaceEpoch: 0,
  reconcileEpoch: 0,
  pageEpoch: 0,
  replacing: false,
  loading: false,
  firstRead: true,
  error: "",
  hasMore: false,
  loadingEarlier: false,
  earlierPage: undefined as symbol | undefined,
  streaming: "",
  loadEarlier: (() => Promise.resolve(undefined)) as () => Promise<symbol | undefined>,
}));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("./NavRail", async (importOriginal) => ({
  ...await importOriginal<typeof import("./NavRail")>(),
  NavRail: () => null,
}));
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
// Whether the owner placed the question outline in Interface layout (pinned), as the hub's public layout says.
const layout = vi.hoisted(() => ({ placed: false }));
vi.mock("../../lib/ui-placements-client", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/ui-placements-client")>();
  const wire = await import("../../lib/ui-placements-wire");
  const entries = () => layout.placed
    ? [{ id: wire.uIPlacementID("core/conversation.question-outline"), visibility: "pinned" as const, binding: { hosts: ["web"] } }]
    : [];
  return {
    ...real,
    usePublicUIPlacements: (): import("../../lib/ui-placements-client").PublicPlacements => ({
      layout: { owner: { kind: "hub_public", hub_scope: "test", manager_id: wire.uIPlacementManagerID("owner") },
        revision: wire.uIPlacementRevision("one"), baseline: [], overrides: [] },
      recommendation: { digest: "test", baseline: [] },
      effective: (["web:regular", "web:compact"] as const).map((scope) => ({
        scope: wire.uIPlacementScope(scope), region_id: wire.uIPlacementRegionID("core/conversation.chrome"), entries: entries(),
      })),
    }),
  };
});

import { openFirstScreenGateForRoute } from "../../lib/first-screen-gate";
import { DIRECTION_OUTLINE_LAB_KEY } from "../../lib/labs";
import { resetRoster, setRoster } from "../../lib/managers";
import { applyCompleteSessions, getState, reset, setOutbox } from "../../lib/store";
const { ChatView } = await import("../shell/chat/ChatView");
const { SUBBAR_ROW } = await import("./conversation-subbar");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "mac";
const SID = "outline-main";
const DIR = "outline-direction";
const OTHER = "outline-other";

let host: HTMLDivElement;
let root: Root;

const sessionRow = (sid: string, title: string) => ({ ...row, session_id: sid, title }) as Session;
const row = {
  machine_id: MID,
  session_id: SID,
  title: "Main conversation",
  cwd: "/code",
  status: "idle",
  state: "idle",
  assistant: true,
} as Session;

const flush = async (rounds = 6) => {
  for (let i = 0; i < rounds; i++) {
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
  }
};

const outlineReads = () => (fetch as unknown as { mock: { calls: [RequestInfo | URL][] } }).mock.calls
  .map(([input]) => typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url)
  .filter((url) => url.includes("overview-outline"));

let outlineItems = 0;
const outlineAnswer = () => JSON.stringify({ group_by: "day", view: "all", today: "2026-12-25",
  sections: outlineItems ? [{ key: "today", nodes: [{ id: "g", kind: "group", title: "Group", children: [
    { id: "n1", direction_id: "", kind: "question", source_kind: "chat", title: "Pick a hotel", status: "concluded", revision: 1, read: false },
  ] }] }] : [],
  counts: { all: outlineItems, unread: outlineItems, read: 0, active_blocked: 0, cleared: 0 } });

beforeEach(() => {
  localStorage.clear();
  outlineItems = 0;
  layout.placed = true;
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const body = url.includes("overview-outline") ? outlineAnswer() : "{}";
    return Promise.resolve(new Response(body, { status: 200, headers: { "Content-Type": "application/json" } }));
  }));
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => window.setTimeout(() => cb(performance.now()), 0));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => window.clearTimeout(id));
  for (const key of Object.keys(getState().outbox)) setOutbox(key, []);
  openFirstScreenGateForRoute({ name: "persona" });
  getState().assistant = { machine_id: MID, main: SID, leaders: [DIR], conversations: [] };
  applyCompleteSessions([row, sessionRow(DIR, "Trip direction"), sessionRow(OTHER, "Another chat")]);
  setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Assistant", online: true, feed_tail: true }] });
  transcript.items = [
    { id: "u1#0", seq: 1, ts: "2026-12-07T07:02:00Z", role: "user", kind: "text", text: "What should I do today?" },
    { id: "a1#0", seq: 2, ts: "2026-12-07T07:02:10Z", role: "assistant", kind: "text", text: "Here is the plan." },
  ];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  reset();
  resetRoster();
  localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const renderChat = async (sid = SID) => {
  act(() => root.render(<ChatView mid={MID} sid={sid} assistant inPage />));
  await act(async () => { await vi.dynamicImportSettled(); });
  await flush();
};

const directionOf = (url: string) => new URL(url, "http://hub").searchParams.get("direction_id");

describe("ChatView's pinned direction outline", () => {
  it("draws nothing and reads nothing by default: neither placed nor switched on", async () => {
    layout.placed = false;
    outlineItems = 1;
    await renderChat();
    expect(host.textContent).toContain("Here is the plan.");
    expect(host.querySelector("[data-pinned-outline]")).toBeNull();
    expect(host.querySelector("[data-open-outline]")).toBeNull();
    expect(outlineReads()).toHaveLength(0);
  });

  it("draws nothing and reads nothing with the switch on while the placement stays hidden", async () => {
    localStorage.setItem(DIRECTION_OUTLINE_LAB_KEY, "1");
    layout.placed = false;
    outlineItems = 1;
    await renderChat();
    expect(host.querySelector("[data-pinned-outline]")).toBeNull();
    expect(outlineReads()).toHaveLength(0);
  });

  it("draws no outline and no Open outline bar, and reads no outline, while the switch is off even when placed", async () => {
    outlineItems = 1;
    await renderChat();
    expect(host.textContent).toContain("Here is the plan.");
    expect(host.querySelector("[data-pinned-outline]")).toBeNull();
    expect(host.querySelector("[data-open-outline]")).toBeNull();
    expect(outlineReads()).toHaveLength(0);
    await renderChat(DIR);
    expect(host.querySelector("[data-pinned-outline]")).toBeNull();
    expect(outlineReads()).toHaveLength(0);
  });

  it("placed and switched on, leaves only the slim bar above the main conversation while its outline is empty", async () => {
    localStorage.setItem(DIRECTION_OUTLINE_LAB_KEY, "1");
    await renderChat();
    expect(host.textContent).toContain("Here is the plan.");
    expect(host.querySelector('[data-pinned-outline="closed"] [data-open-outline]')).not.toBeNull();
    const closed = host.querySelector('[data-pinned-outline="closed"]');
    expect(closed?.getAttribute("data-ui-placement")).toBe("core/conversation.question-outline");
    expect(closed?.className).toBe(`${SUBBAR_ROW} gap-1`);
    expect(closed?.className).toContain("min-h-8");
    expect(closed?.className).toContain("border-b");
    expect(closed?.className).toContain("px-3");
    expect(closed?.className).toContain("sm:px-4");
    expect(host.querySelector('[data-pinned-outline="open"]')).toBeNull();
    expect(outlineReads().map(directionOf)).toEqual([""]);
    // Above the messages, outside the scroller, so it never scrolls away.
    expect(host.querySelector("[data-chat-scroll] [data-pinned-outline]")).toBeNull();
  });

  it("placed and switched on, opens the main conversation's own outline when it has items", async () => {
    localStorage.setItem(DIRECTION_OUTLINE_LAB_KEY, "1");
    outlineItems = 1;
    await renderChat();
    const pinned = host.querySelector('[data-pinned-outline="open"]');
    expect(pinned?.className).toContain("px-3");
    expect(pinned?.className).toContain("sm:px-4");
    expect(pinned?.querySelector("[data-direction-outline]")?.getAttribute("data-direction-outline")).toBe("main-chat");
    expect(pinned?.textContent).toContain("Pick a hotel");
    expect(pinned?.textContent).toContain("Show all");
  });

  it("placed and switched on, pins a direction's outline above its conversation, and nothing above other chats", async () => {
    localStorage.setItem(DIRECTION_OUTLINE_LAB_KEY, "1");
    outlineItems = 1;
    await renderChat(DIR);
    expect(host.querySelector("[data-direction-outline]")?.getAttribute("data-direction-outline")).toBe("direction-chat");
    expect(outlineReads().map(directionOf)).toEqual([DIR]);
    await act(async () => root.unmount());
    root = createRoot(host);
    await renderChat(OTHER);
    expect(host.querySelector("[data-pinned-outline]")).toBeNull();
    expect(outlineReads()).toHaveLength(1);
  });
});
