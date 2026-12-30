// @vitest-environment jsdom
// Viewing an agent's chat on the web marks it seen, here and on the hub, and keeps it seen (#6493: the green unread dot
// came back after the chat was read). The old page only sent a WebSocket `seen` and changed nothing itself: a send while
// the socket was still connecting (opening a chat link, a reload) or over a socket that was gone went nowhere, and the
// next list from the hub put the dot back.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api } from "./api";
import { connect, getSession, getState, markRead, markSeen, reset, upsertSession, viewSession as openView } from "./store";
import { setManualReadLocal } from "./manual-read";
import { runtimeIdentity, runtimeSessions } from "./runtime-list";
import { heldCounts, heldSeen, SEEN_CONFIRM_MS, SEEN_SETTLE_MS } from "./seen-outbox";
import { activityOf } from "./format";
import type { Session } from "./types";

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));

class Socket {
  static OPEN = 1;
  static all: Socket[] = [];
  readyState = 0;
  sent: string[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: ((ev: { code: number }) => void) | null = null;
  constructor() { Socket.all.push(this); }
  send(s: string) { this.sent.push(s); }
  close() { this.readyState = 3; }
  open() { this.readyState = 1; this.onopen?.(); }
  push(msg: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(msg) }); }
  seen() { return this.sent.map((s) => JSON.parse(s)).filter((m) => m.type === "seen"); }
}
const sock = () => Socket.all[Socket.all.length - 1];

const T0 = "2026-01-01T00:00:00Z";
const unread = (patch: Partial<Session> = {}): Session => ({
  machine_id: "mac", session_id: "s1", title: "Fix the tests", cwd: "/code", status: "done", state: "unread",
  updated_at: "2025-12-31T23:59:00Z", seen_at: "0001-01-01T00:00:00Z", ...patch,
});
const seenPosts = () => vi.mocked(api).mock.calls.filter(([path]) => String(path).endsWith("/seen"));
let visibility: DocumentVisibilityState = "visible";
let focused = true;
Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visibility });
const toFront = () => { visibility = "visible"; document.dispatchEvent(new Event("visibilitychange")); };
const focusWindow = () => { focused = true; window.dispatchEvent(new Event("focus")); };
const blurWindow = () => { focused = false; window.dispatchEvent(new Event("blur")); };
// every view a test opens is closed after it: the registry of chats on screen lives as long as the module
const opened: Array<() => void> = [];
const viewSession = (mid: string, sid: string) => {
  const release = openView(mid, sid);
  let done = false;
  const once = () => { if (!done) { done = true; release(); } };
  opened.push(once);
  return once;
};

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date(T0));
  Socket.all = [];
  visibility = "visible";
  focused = true;
  vi.spyOn(document, "hasFocus").mockImplementation(() => focused);
  vi.stubGlobal("WebSocket", Socket);
  vi.stubGlobal("location", { protocol: "https:", host: "hub.example.com" });
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem: () => {}, removeItem: () => {} });
  reset();
  vi.mocked(api).mockReset().mockResolvedValue({});
});
afterEach(() => {
  setManualReadLocal(false);
  opened.splice(0).forEach((release) => release());
  reset();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

/** A connected page with the hub's hello, the machine's list pushed (a hub with sessions_delta). */
function online(rows: Session[] = [unread()]) {
  connect();
  sock().open();
  sock().push({ type: "hello", features: ["sessions_delta"], event_stream: "e", event_seq: 1 });
  sock().push({ type: "sessions", machine_id: "mac", sessions: rows });
  return sock();
}
const shown = () => activityOf(getSession("mac", "s1")!);
const ID = runtimeIdentity(unread());

describe("viewing a chat marks it seen", () => {
  it("shows it seen at once and tells the hub", () => {
    const s = online();
    const release = viewSession("mac", "s1");
    expect(shown()).toBe("idle");
    expect(s.seen()).toEqual([{ type: "seen", machine_id: "mac", session_id: "s1", observed_at: "2025-12-31T23:59:00Z" }]);
    release();
  });

  it("stays seen when the hub's next list still says unread (the bug), and sends it again over HTTP", () => {
    const s = online();
    viewSession("mac", "s1");
    // another machine's push, or a list the hub made before it read the seen: the agent is still unread there
    s.push({ type: "sessions", machine_id: "mac", sessions: [unread({ title: "Fix the tests (renamed)" })] });
    expect(shown()).toBe("idle");
    // nothing from the hub says it took the socket's seen: it goes again over HTTP, which answers
    vi.advanceTimersByTime(SEEN_CONFIRM_MS + 10);
    expect(seenPosts().map(([path]) => path)).toEqual(["/sessions/mac/s1/seen"]);
  });

  it("is sent once the socket is back when the chat opened while it was still connecting", async () => {
    connect(); // a reload or a chat link: the socket is not open yet
    upsertSession(unread());
    viewSession("mac", "s1");
    expect(shown()).toBe("idle");
    // the socket could not take it: HTTP did
    expect(seenPosts().map(([path]) => path)).toEqual(["/sessions/mac/s1/seen"]);
    vi.mocked(api).mockClear();
    sock().open();
    sock().push({ type: "hello", features: ["sessions_delta"], event_stream: "e", event_seq: 1 });
    // the HTTP answer had not come when the socket came back: sent again there too
    await Promise.resolve();
    expect(sock().seen().length + seenPosts().length).toBeGreaterThan(0);
  });

  it("lets go once the hub records it, and a new turn after that is unread again", () => {
    const s = online();
    viewSession("mac", "s1")();
    s.push({ type: "sessions", machine_id: "mac", sessions: [unread({ state: "idle", seen_at: "2026-01-01T00:00:01Z" })] });
    // recorded: nothing goes again, over the socket or HTTP
    expect(getState().seen[ID].recordedAt).toBeDefined();
    s.sent = [];
    vi.advanceTimersByTime(SEEN_CONFIRM_MS + 10);
    expect(seenPosts()).toEqual([]);
    expect(s.seen()).toEqual([]);
    s.push({ type: "sessions", machine_id: "mac", sessions: [unread({ updated_at: "2026-01-01T00:05:00Z", seen_at: "2026-01-01T00:00:01Z" })] });
    expect(getState().seen).toEqual({});
    expect(shown()).toBe("unread");
  });

  it("keeps the sidebar's own list seen until it reads again, once another list showed it recorded", () => {
    // A paging hub: the sidebar draws its list's own rows, read on that list's hints (at most once in two seconds),
    // while the chat's own read and the store's list read on theirs. The first of them to show the seen recorded let
    // the mark go, and the sidebar's row, still the one read before the look, went green again until its list read.
    const s = online();
    viewSession("mac", "s1");
    const before = { ...unread(), waiting: false };
    s.push({ type: "sessions", machine_id: "mac", sessions: [unread({ state: "idle", seen_at: "2026-01-01T00:00:01Z" })] });
    vi.advanceTimersByTime(1_500);
    expect(activityOf(heldSeen(before, getState().seen[ID], Date.now()))).toBe("idle");
    // the hub's counts read with that row still count it Unread: shown without it
    const counts = { total: 3, revision: "r", state: { unread: 2, idle: 1 }, machine: {}, project: {}, group: {} };
    expect(heldCounts(counts, [before], getState().seen, Date.now()).state).toEqual({ unread: 1, idle: 2 });
    // long after every list has read again, the mark is gone
    vi.advanceTimersByTime(SEEN_SETTLE_MS);
    s.push({ type: "sessions", machine_id: "mac", sessions: [unread({ state: "idle", seen_at: "2026-01-01T00:00:01Z" })] });
    expect(getState().seen).toEqual({});
  });

  it("does not mark from a background tab, and does when it comes to the front", () => {
    const s = online();
    visibility = "hidden";
    viewSession("mac", "s1");
    expect(shown()).toBe("unread");
    expect(s.seen()).toEqual([]);
    toFront();
    expect(shown()).toBe("idle");
    expect(s.seen().length).toBe(1);
  });

  it("keeps a turn that ends while the chat is on screen from lighting up", () => {
    const s = online([unread({ state: "working", status: "working" })]);
    const release = viewSession("mac", "s1");
    s.sent = [];
    // the turn ends: the push that says unread is shown seen in the same update
    s.push({ type: "sessions_delta", machine_id: "mac", upsert: [unread({ updated_at: "2026-01-01T00:01:00Z" })], remove: [] });
    expect(shown()).toBe("idle");
    expect(s.seen()).toEqual([{ type: "seen", machine_id: "mac", session_id: "s1", observed_at: "2026-01-01T00:01:00Z" }]);
    // once the chat is closed, the next finished turn is unread as before
    release();
    s.push({ type: "sessions_delta", machine_id: "mac", upsert: [unread({ state: "working", status: "working", updated_at: "2026-01-01T00:02:00Z" })], remove: [] });
    s.push({ type: "sessions_delta", machine_id: "mac", upsert: [unread({ updated_at: "2026-01-01T00:03:00Z" })], remove: [] });
    expect(shown()).toBe("unread");
  });

  it("does not mark a background tab's chat whose turn ends", () => {
    const s = online([unread({ state: "working", status: "working" })]);
    viewSession("mac", "s1");
    visibility = "hidden";
    s.sent = [];
    s.push({ type: "sessions_delta", machine_id: "mac", upsert: [unread({ updated_at: "2026-01-01T00:01:00Z" })], remove: [] });
    expect(shown()).toBe("unread");
    expect(s.seen()).toEqual([]);
  });

  it("holds the paged list's summary rows seen too", () => {
    const s = online();
    // a paging hub: the sidebar draws the list's own rows (state.sessionSummaries), which the list refetches
    const listed = { ...unread(), waiting: false };
    // the list's first page lands with the row still unread after the look
    viewSession("mac", "s1");
    (runtimeSessions as unknown as { publish: (p: object) => void }).publish({ rows: [listed], loaded: true });
    expect(activityOf(getState().sessionSummaries[0])).toBe("idle");
    expect(s.seen().length).toBe(1);
  });

  it("does not mark from a visible but unfocused window, and marks once focused", () => {
    const s = online([unread({ state: "working", status: "working" })]);
    blurWindow();
    viewSession("mac", "s1");
    // turn finishes while the window stays visible on screen but unfocused (e.g. a second desktop window)
    s.push({ type: "sessions_delta", machine_id: "mac", upsert: [unread({ updated_at: "2026-01-01T00:01:00Z" })], remove: [] });
    expect(shown()).toBe("unread");
    expect(s.seen()).toEqual([]);

    // focusing the window defers briefly so a click switching chats can unmount first, then marks if still viewed
    focusWindow();
    expect(shown()).toBe("unread");
    expect(s.seen()).toEqual([]);
    vi.advanceTimersByTime(200);
    expect(shown()).toBe("idle");
    expect(s.seen()).toEqual([{ type: "seen", machine_id: "mac", session_id: "s1", observed_at: "2026-01-01T00:01:00Z" }]);
  });

  it("does not mark a Just finished chat opened in an unfocused window until focused", () => {
    const jf = unread({ state: "idle", status: "idle", work: { phase: "done", just_finished: true } });
    const s = online([jf]);
    blurWindow();
    viewSession("mac", "s1");
    expect(getSession("mac", "s1")?.work?.just_finished).toBe(true);
    expect(s.seen()).toEqual([]);

    focusWindow();
    vi.advanceTimersByTime(200);
    expect(getSession("mac", "s1")?.work?.just_finished).toBe(false);
    expect(s.seen()).toEqual([{ type: "seen", machine_id: "mac", session_id: "s1", observed_at: "2025-12-31T23:59:00Z" }]);
  });

  it("does not mark the outgoing chat when clicking a sidebar link in an unfocused window switches sessions", () => {
    const s = online([unread({ session_id: "s1" }), unread({ session_id: "s2" })]);
    blurWindow();
    const releaseS1 = viewSession("mac", "s1");
    expect(activityOf(getSession("mac", "s1")!)).toBe("unread");
    expect(activityOf(getSession("mac", "s2")!)).toBe("unread");
    expect(s.seen()).toEqual([]);

    // Browser event sequence when clicking another sidebar chat in an unfocused desktop window:
    // window focus -> pointerdown (possibly held > 180ms) -> pointerup -> click -> unmount s1 & mount s2.
    focusWindow();
    window.dispatchEvent(new MouseEvent("pointerdown", { button: 0 }));
    // Even if held past the grace window and a WS push arrives mid-click, s1 must stay unread.
    vi.advanceTimersByTime(300);
    s.push({ type: "sessions_delta", machine_id: "mac", upsert: [unread({ session_id: "s1", updated_at: "2026-01-01T00:01:00Z" })], remove: [] });
    expect(activityOf(getSession("mac", "s1")!)).toBe("unread");
    expect(s.seen()).toEqual([]);

    window.dispatchEvent(new MouseEvent("pointerup", { button: 0 }));
    releaseS1();
    viewSession("mac", "s2");
    vi.advanceTimersByTime(250);

    expect(activityOf(getSession("mac", "s1")!)).toBe("unread");
    expect(activityOf(getSession("mac", "s2")!)).toBe("idle");
    // Only s2 was marked, once (no duplicate seen for s2, zero seen for s1).
    expect(s.seen()).toEqual([{ type: "seen", machine_id: "mac", session_id: "s2", observed_at: "2025-12-31T23:59:00Z" }]);
  });

  it("handles pointerdown arriving before window focus on an unfocused window click", () => {
    const s = online([unread({ session_id: "s1" }), unread({ session_id: "s2" })]);
    blurWindow();
    const releaseS1 = viewSession("mac", "s1");

    window.dispatchEvent(new MouseEvent("pointerdown", { button: 0 }));
    focusWindow();
    vi.advanceTimersByTime(300);
    expect(activityOf(getSession("mac", "s1")!)).toBe("unread");

    window.dispatchEvent(new MouseEvent("pointerup", { button: 0 }));
    releaseS1();
    viewSession("mac", "s2");
    vi.advanceTimersByTime(250);

    expect(activityOf(getSession("mac", "s1")!)).toBe("unread");
    expect(activityOf(getSession("mac", "s2")!)).toBe("idle");
    expect(s.seen()).toEqual([{ type: "seen", machine_id: "mac", session_id: "s2", observed_at: "2025-12-31T23:59:00Z" }]);
  });

  it("cancels deferred focus marking if the window blurs or hides before the grace window elapses, and marks once on recovery", () => {
    const s = online();
    blurWindow();
    viewSession("mac", "s1");

    focusWindow();
    vi.advanceTimersByTime(80);
    blurWindow();
    vi.advanceTimersByTime(300);
    expect(shown()).toBe("unread");
    expect(s.seen()).toEqual([]);

    // Blurring mid-press clears pointer state so the next focus still settles and marks once.
    focusWindow();
    window.dispatchEvent(new MouseEvent("pointerdown", { button: 0 }));
    blurWindow();
    vi.advanceTimersByTime(300);
    expect(shown()).toBe("unread");

    // Hiding before the timer fires cancels deferred marking too.
    focusWindow();
    vi.advanceTimersByTime(80);
    visibility = "hidden";
    document.dispatchEvent(new Event("visibilitychange"));
    vi.advanceTimersByTime(300);
    expect(shown()).toBe("unread");
    expect(s.seen()).toEqual([]);

    // Repeated focus once visible again marks exactly once after the grace window.
    visibility = "visible";
    focused = false;
    document.dispatchEvent(new Event("visibilitychange"));
    focusWindow();
    vi.advanceTimersByTime(60);
    focusWindow();
    vi.advanceTimersByTime(200);
    expect(shown()).toBe("idle");
    expect(s.seen()).toHaveLength(1);
  });

  it("defers marking across native dragstart/pointercancel until drop replaces the session or dragend cancels", () => {
    const s = online([unread({ session_id: "s1" }), unread({ session_id: "s2" })]);
    blurWindow();
    const releaseS1 = viewSession("mac", "s1");

    // Native drag from sidebar onto a split pane: focus -> pointerdown -> dragstart -> pointercancel -> long drag -> drop.
    focusWindow();
    window.dispatchEvent(new MouseEvent("pointerdown", { button: 0 }));
    window.dispatchEvent(new Event("dragstart"));
    window.dispatchEvent(new Event("pointercancel"));
    vi.advanceTimersByTime(400);
    expect(activityOf(getSession("mac", "s1")!)).toBe("unread");
    expect(s.seen()).toEqual([]);

    // Drop replaces s1 with s2 before the post-drop grace window expires.
    window.dispatchEvent(new Event("drop"));
    releaseS1();
    viewSession("mac", "s2");
    vi.advanceTimersByTime(250);
    expect(activityOf(getSession("mac", "s1")!)).toBe("unread");
    expect(activityOf(getSession("mac", "s2")!)).toBe("idle");
    expect(s.seen()).toEqual([{ type: "seen", machine_id: "mac", session_id: "s2", observed_at: "2025-12-31T23:59:00Z" }]);

    // If a drag is cancelled without replacing s1, dragend arms the grace window and marks s1 once.
    const releaseS2 = opened.pop()!;
    releaseS2();
    s.sent = [];
    blurWindow();
    viewSession("mac", "s1");
    focusWindow();
    window.dispatchEvent(new MouseEvent("pointerdown", { button: 0 }));
    window.dispatchEvent(new Event("dragstart"));
    window.dispatchEvent(new Event("pointercancel"));
    vi.advanceTimersByTime(400);
    expect(activityOf(getSession("mac", "s1")!)).toBe("unread");
    window.dispatchEvent(new Event("dragend"));
    vi.advanceTimersByTime(250);
    expect(activityOf(getSession("mac", "s1")!)).toBe("idle");
    expect(s.seen()).toEqual([{ type: "seen", machine_id: "mac", session_id: "s1", observed_at: "2025-12-31T23:59:00Z" }]);
  });

  it("does not stick dragging=true when a component handler calls preventDefault() on dragstart (hold-arrange)", async () => {
    const s = online([unread({ session_id: "s1" }), unread({ session_id: "s2" })]);
    const prevent = (e: Event) => e.preventDefault();
    window.addEventListener("dragstart", prevent, true);
    try {
      // Simulate hold-arrange cancelling native drag on a focused window (no drop/dragend ever fires).
      window.dispatchEvent(new MouseEvent("pointerdown", { button: 0 }));
      window.dispatchEvent(new Event("dragstart", { cancelable: true }));
      await Promise.resolve();
      window.dispatchEvent(new MouseEvent("pointerup", { button: 0 }));

      // Subsequent session open in the same focused window must still mark immediately (not stuck in dragging).
      viewSession("mac", "s1");
      expect(activityOf(getSession("mac", "s1")!)).toBe("idle");
      expect(s.seen()).toEqual([{ type: "seen", machine_id: "mac", session_id: "s1", observed_at: "2025-12-31T23:59:00Z" }]);
    } finally {
      window.removeEventListener("dragstart", prevent, true);
    }
  });

  it("keeps active focus/pointer protection intact against remote manual-read off, visibilitychange, and late/duplicate mounts", () => {
    // 1. Remote manual-read toggle off while holding pointer down on another sidebar row.
    setManualReadLocal(true);
    const s = online([unread({ session_id: "s1" }), unread({ session_id: "s2" })]);
    blurWindow();
    const releaseS1 = viewSession("mac", "s1");
    focusWindow();
    window.dispatchEvent(new MouseEvent("pointerdown", { button: 0 }));
    setManualReadLocal(false);
    // Also simulate a visibilitychange and a second view mount of s1 mid-press.
    document.dispatchEvent(new Event("visibilitychange"));
    const releaseS1Dup = viewSession("mac", "s1");
    vi.advanceTimersByTime(300);
    expect(activityOf(getSession("mac", "s1")!)).toBe("unread");
    expect(s.seen()).toEqual([]);

    // Completing the click releases s1 (both refs) and mounts s2; s1 stays unread.
    window.dispatchEvent(new MouseEvent("pointerup", { button: 0 }));
    releaseS1Dup();
    releaseS1();
    viewSession("mac", "s2");
    vi.advanceTimersByTime(250);
    expect(activityOf(getSession("mac", "s1")!)).toBe("unread");
    expect(activityOf(getSession("mac", "s2")!)).toBe("idle");
    expect(s.seen()).toEqual([{ type: "seen", machine_id: "mac", session_id: "s2", observed_at: "2025-12-31T23:59:00Z" }]);

    // 2. Context menu release resumes deferred marking for a still-mounted chat.
    const releaseS2 = opened.pop()!;
    releaseS2();
    s.sent = [];
    blurWindow();
    viewSession("mac", "s1");
    focusWindow();
    window.dispatchEvent(new MouseEvent("pointerdown", { button: 0 }));
    vi.advanceTimersByTime(300);
    expect(activityOf(getSession("mac", "s1")!)).toBe("unread");
    window.dispatchEvent(new MouseEvent("contextmenu"));
    vi.advanceTimersByTime(250);
    expect(activityOf(getSession("mac", "s1")!)).toBe("idle");
    expect(s.seen()).toHaveLength(1);
  });

  it("sends seen once when a WS sessions_delta arrives right before the focus grace timer fires", () => {
    const s = online([unread({ updated_at: "2025-12-31T23:59:00Z" })]);
    blurWindow();
    viewSession("mac", "s1");
    focusWindow();
    vi.advanceTimersByTime(170);
    // Push right before the 180ms timer without reading getSession/getState so pendingSeeViewed stays queued.
    s.push({ type: "sessions_delta", machine_id: "mac", upsert: [unread({ updated_at: "2026-01-01T00:01:00Z" })], remove: [] });
    vi.advanceTimersByTime(30);
    expect(s.seen()).toEqual([{ type: "seen", machine_id: "mac", session_id: "s1", observed_at: "2026-01-01T00:01:00Z" }]);
    expect(shown()).toBe("idle");
  });

  it("does not resend an already-recorded settling seen mark on refocus or visibility return", () => {
    const s = online();
    viewSession("mac", "s1");
    s.push({ type: "sessions", machine_id: "mac", sessions: [unread({ state: "idle", seen_at: "2026-01-01T00:00:01Z" })] });
    expect(getState().seen[ID]?.recordedAt).toBeDefined();
    s.sent = [];

    // Refocusing within SEEN_SETTLE_MS does not resend seen for the recorded turn.
    vi.advanceTimersByTime(2_000);
    blurWindow();
    focusWindow();
    vi.advanceTimersByTime(250);
    expect(s.seen()).toEqual([]);

    // Returning from hidden within SEEN_SETTLE_MS also does not resend seen.
    visibility = "hidden";
    document.dispatchEvent(new Event("visibilitychange"));
    toFront();
    expect(s.seen()).toEqual([]);

    // Explicit markRead still sends manual: true even during settling.
    markRead("mac", "s1");
    expect(s.seen()).toEqual([{ type: "seen", machine_id: "mac", session_id: "s1", manual: true, observed_at: "2025-12-31T23:59:00Z" }]);
  });

  it("clears dangling pointer and drag state on reset() so a new login marks focused chats immediately", () => {
    online();
    blurWindow();
    const release = viewSession("mac", "s1");
    focusWindow();
    window.dispatchEvent(new MouseEvent("pointerdown", { button: 0 }));
    window.dispatchEvent(new Event("dragstart"));
    release();

    reset();
    focused = true;
    const s2 = online();
    viewSession("mac", "s1");
    expect(shown()).toBe("idle");
    expect(s2.seen()).toHaveLength(1);
  });

  it("does not mark on visibilitychange to visible if the window still lacks focus", () => {
    const s = online();
    visibility = "hidden";
    focused = false;
    viewSession("mac", "s1");
    toFront();
    expect(shown()).toBe("unread");
    expect(s.seen()).toEqual([]);

    focusWindow();
    vi.advanceTimersByTime(200);
    expect(shown()).toBe("idle");
    expect(s.seen().length).toBe(1);
  });

  it("marks normally when document.hasFocus is unavailable", () => {
    const s = online();
    const orig = Object.getOwnPropertyDescriptor(Document.prototype, "hasFocus");
    vi.restoreAllMocks();
    Object.defineProperty(document, "hasFocus", { configurable: true, value: undefined });
    try {
      viewSession("mac", "s1");
      expect(shown()).toBe("idle");
      expect(s.seen().length).toBe(1);
    } finally {
      Reflect.deleteProperty(document, "hasFocus");
      if (orig) Object.defineProperty(Document.prototype, "hasFocus", orig);
    }
  });
});

describe("focus-gated auto-seen reference model (seeded property check)", () => {
  const FOCUS_DELAY = 180;
  function mulberry32(seed: number) {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6d2b79f5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  it("matches the focus/pointer/drag/manual-read state-machine invariants across seeded interleaved traces", () => {
    const sids = ["s1", "s2"] as const;
    for (let seed = 1; seed <= 40; seed++) {
      const rand = mulberry32(seed * 7919);
      opened.splice(0).forEach((release) => release());
      setManualReadLocal(false);
      reset();
      visibility = "visible";
      focused = true;
      vi.setSystemTime(new Date(T0));

      let turnSeq = 1;
      const nextTurnTs = () => new Date(Date.parse(T0) + turnSeq++ * 10_000).toISOString();
      const initialTs = { s1: nextTurnTs(), s2: nextTurnTs() };
      const s = online(sids.map((sid) => unread({ session_id: sid, updated_at: initialTs[sid] })));

      // Reference model state (tracks both local visibility/unread state and exact WS `seen` emission count).
      const model = {
        visible: true,
        focused: true,
        pointerDown: false,
        dragging: false,
        manual: false,
        now: Date.parse(T0),
        timerAt: null as number | null,
        focusViewed: new Set<string>(),
        releases: { s1: [] as Array<() => void>, s2: [] as Array<() => void> },
        unread: { s1: true, s2: true } as Record<"s1" | "s2", boolean>,
        updatedAt: { ...initialTs } as Record<"s1" | "s2", string>,
        // Mark state matching seen-outbox: none | pending (sent, unrecorded) | recorded (settling for SEEN_SETTLE_MS).
        mark: {
          s1: null as null | { recordedAt?: number; updatedBefore: number; markedAt: number },
          s2: null as null | { recordedAt?: number; updatedBefore: number; markedAt: number },
        },
        // Whether a WS push queued pendingSeeViewed without an immediate store read (tests async timer/WS races).
        pendingDerived: false,
        notifyAt: null as number | null,
        expectedSeenSent: 0,
      };

      const isFocused = () => model.visible && model.focused;
      const markSettling = (sid: "s1" | "s2") => {
        const m = model.mark[sid];
        if (!m || m.recordedAt === undefined) return false;
        const expired = model.now - m.markedAt > 10 * 60_000 || model.now - m.recordedAt > SEEN_SETTLE_MS;
        const newTurn = Date.parse(model.updatedAt[sid]) > m.updatedBefore + 2_000;
        return !expired && !newTurn;
      };
      const modelCancel = () => { model.timerAt = null; model.focusViewed.clear(); };
      const modelArm = () => { model.timerAt = model.now + FOCUS_DELAY; };
      const modelSchedule = () => {
        const mounted = sids.filter((sid) => model.releases[sid].length > 0);
        if (!mounted.length || !isFocused()) return;
        for (const sid of mounted) model.focusViewed.add(sid);
        if (model.pointerDown || model.dragging) model.timerAt = null;
        else modelArm();
      };
      const modelMarkLocally = (sid: "s1" | "s2") => {
        if (model.manual) return;
        if (model.unread[sid]) {
          model.unread[sid] = false;
          model.mark[sid] = { updatedBefore: Date.parse(model.updatedAt[sid]), markedAt: model.now };
          model.expectedSeenSent++;
          return;
        }
        if (markSettling(sid)) return;
        model.expectedSeenSent++;
      };
      const modelFlushDerived = () => {
        model.notifyAt = null;
        if (!model.pendingDerived) return;
        model.pendingDerived = false;
        if (!isFocused()) return;
        for (const sid of sids) {
          if (model.releases[sid].length === 0 || model.focusViewed.has(sid)) continue;
          if (model.unread[sid] && !model.mark[sid]) modelMarkLocally(sid);
        }
      };
      const modelSeeViewed = () => {
        if (!isFocused()) return;
        for (const sid of sids) {
          if (model.releases[sid].length === 0 || model.focusViewed.has(sid)) continue;
          modelMarkLocally(sid);
        }
      };
      const modelAdvance = (ms: number) => {
        const end = model.now + ms;
        while (true) {
          const nextNotify = model.notifyAt !== null && model.notifyAt <= end ? model.notifyAt : Infinity;
          const nextFocus = model.timerAt !== null && model.timerAt <= end ? model.timerAt : Infinity;
          const next = Math.min(nextNotify, nextFocus);
          if (!Number.isFinite(next)) break;
          model.now = next;
          if (next === nextNotify) {
            modelFlushDerived();
          } else {
            modelFlushDerived();
            model.timerAt = null;
            const ids = [...model.focusViewed];
            model.focusViewed.clear();
            if (isFocused()) {
              for (const sid of ids as Array<"s1" | "s2">) {
                if (model.releases[sid].length > 0) modelMarkLocally(sid);
              }
            }
          }
        }
        model.now = end;
      };

      const preventDrag = (e: Event) => e.preventDefault();

      for (let step = 0; step < 45; step++) {
        const seenBefore = s.seen().length;
        const pick = Math.floor(rand() * 16);
        const sid = sids[Math.floor(rand() * sids.length)]!;

        if (pick === 0) {
          // blur
          model.focused = false;
          model.pointerDown = false;
          model.dragging = false;
          modelCancel();
          blurWindow();
        } else if (pick === 1) {
          // focus
          model.focused = true;
          modelSchedule();
          focusWindow();
        } else if (pick === 2) {
          // hide tab
          model.visible = false;
          model.pointerDown = false;
          model.dragging = false;
          modelCancel();
          visibility = "hidden";
          document.dispatchEvent(new Event("visibilitychange"));
        } else if (pick === 3) {
          // show tab
          model.visible = true;
          if (!isFocused()) modelCancel();
          else if (model.pointerDown || model.dragging || model.focusViewed.size) modelSchedule();
          else { model.pendingDerived = false; modelSeeViewed(); }
          toFront();
        } else if (pick === 4) {
          // pointerdown
          model.pointerDown = true;
          model.timerAt = null;
          window.dispatchEvent(new MouseEvent("pointerdown", { button: 0 }));
        } else if (pick === 5) {
          // pointerup
          if (model.pointerDown || model.dragging) {
            model.pointerDown = false;
            model.dragging = false;
            if (model.focusViewed.size && isFocused()) modelArm();
          }
          window.dispatchEvent(new MouseEvent("pointerup", { button: 0 }));
        } else if (pick === 6) {
          // native dragstart + pointercancel (not prevented)
          model.dragging = true;
          model.pointerDown = false;
          model.timerAt = null;
          window.dispatchEvent(new Event("dragstart", { cancelable: true }));
          window.dispatchEvent(new Event("pointercancel"));
        } else if (pick === 7) {
          // prevented dragstart (hold-arrange) + pointerup — must NOT stick dragging=true
          window.addEventListener("dragstart", preventDrag, true);
          window.dispatchEvent(new Event("dragstart", { cancelable: true }));
          window.removeEventListener("dragstart", preventDrag, true);
          if (model.pointerDown || model.dragging) {
            model.pointerDown = false;
            model.dragging = false;
            if (model.focusViewed.size && isFocused()) modelArm();
          } else if (model.focusViewed.size && isFocused()) {
            modelArm();
          }
          window.dispatchEvent(new MouseEvent("pointerup", { button: 0 }));
        } else if (pick === 8) {
          // drop / dragend
          if (model.dragging) {
            model.dragging = false;
            if (!model.pointerDown && model.focusViewed.size && isFocused()) modelArm();
          }
          window.dispatchEvent(new Event(rand() < 0.5 ? "drop" : "dragend"));
        } else if (pick === 9) {
          // open viewSession (flushes prior pendingDerived before adding sid to viewed)
          modelFlushDerived();
          const release = viewSession("mac", sid);
          model.releases[sid].push(release);
          if (isFocused()) {
            if (model.pointerDown || model.dragging || model.focusViewed.has(sid)) modelSchedule();
            else modelMarkLocally(sid);
          }
        } else if (pick === 10) {
          // close viewSession
          const release = model.releases[sid].pop();
          if (release) {
            modelFlushDerived();
            release();
            if (model.releases[sid].length === 0) {
              model.focusViewed.delete(sid);
              if (model.focusViewed.size === 0) modelCancel();
            }
          }
        } else if (pick === 11) {
          // WS push making sid unread with a newer turn — deliberately skip immediate getSession()
          // so pendingSeeViewed can cross into the next timer/focus event!
          const ts = nextTurnTs();
          model.updatedAt[sid] = ts;
          model.unread[sid] = true;
          model.mark[sid] = null;
          s.push({ type: "sessions_delta", machine_id: "mac", upsert: [unread({ session_id: sid, updated_at: ts })], remove: [] });
          if (sids.some((k) => model.releases[k].length > 0)) {
            model.pendingDerived = true;
            if (model.notifyAt === null) model.notifyAt = model.now + 100;
          }
        } else if (pick === 12) {
          // Hub confirms recorded seen_at for a locally marked session (enters 15s settling window)
          const m = model.mark[sid];
          if (m && m.recordedAt === undefined && !model.unread[sid]) {
            m.recordedAt = model.now;
            const seenAt = new Date(model.now + 1_000).toISOString();
            s.push({ type: "sessions_delta", machine_id: "mac", upsert: [unread({ session_id: sid, state: "idle", updated_at: model.updatedAt[sid], seen_at: seenAt })], remove: [] });
          }
        } else if (pick === 13) {
          // toggle manual read
          modelFlushDerived();
          model.manual = !model.manual;
          setManualReadLocal(model.manual);
          if (model.manual) {
            for (const checkSid of sids) {
              const m = model.mark[checkSid];
              if (m && m.recordedAt === undefined) {
                model.mark[checkSid] = null;
                model.unread[checkSid] = true;
              }
            }
          } else {
            if (model.pointerDown || model.dragging || model.focusViewed.size) modelSchedule();
            else modelSeeViewed();
          }
        } else {
          // advance time (short 80ms step or 200ms step past both 100ms notify fallback & 180ms focus delay)
          const dt = pick === 14 ? 80 : 200;
          modelAdvance(dt);
          vi.advanceTimersByTime(dt);
        }

        // Invariant 1: never send automatic `seen` while unfocused, hidden, or in manual-read mode.
        if (!isFocused() || model.manual) {
          expect(s.seen().length, `seed=${seed} step=${step} pick=${pick}`).toBe(seenBefore);
        }

        // Invariant 2: exact WS `seen` emission count matches the reference model (catches double-sends and settling resends).
        // When pick === 11 left a WS push queued (pendingDerived), do not call getSession() yet so the next step can
        // exercise the un-flushed WS + timer / focus / unmount race!
        if (!model.pendingDerived) {
          expect(s.seen().length, `seen count seed=${seed} step=${step} pick=${pick}`).toBe(model.expectedSeenSent);
          for (const checkSid of sids) {
            expect(activityOf(getSession("mac", checkSid)!), `state seed=${seed} step=${step} pick=${pick} sid=${checkSid}`).toBe(
              model.unread[checkSid] ? "unread" : "idle",
            );
          }
        }
      }

      // Final drain & parity check at end of trace.
      modelFlushDerived();
      expect(s.seen().length, `final seen count seed=${seed}`).toBe(model.expectedSeenSent);
      for (const checkSid of sids) {
        expect(activityOf(getSession("mac", checkSid)!), `final state seed=${seed} sid=${checkSid}`).toBe(
          model.unread[checkSid] ? "unread" : "idle",
        );
      }

      for (const sid of sids) {
        while (model.releases[sid].length) model.releases[sid].pop()!();
      }
      setManualReadLocal(false);
    }
  });
});

describe("mark all as seen", () => {
  it("holds them seen against a stale list from the hub", () => {
    const s = online([unread(), unread({ session_id: "s2" })]);
    markSeen(getState().sessions.mac);
    s.push({ type: "sessions", machine_id: "mac", sessions: [unread(), unread({ session_id: "s2" })] });
    expect(getState().sessions.mac.map(activityOf)).toEqual(["idle", "idle"]);
  });
});
