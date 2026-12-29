// @vitest-environment jsdom
// A row whose card comes from a chunk of its own (a hand-off run, views/assistant/Handoff.tsx HandoffFeedRun) draws an
// empty placeholder first and the card when its chunk is in: the content grows with no render of the conversation.
// A reader pinned to the end stays at the end (the content's size observer follows it), and one who scrolled up is
// left where they read. The harness is ChatView.follow-shrink.test.tsx's.
// (Original note of that harness:) a reader pinned to the end stays pinned when the content shrinks under them. A press on the view itself
// (its scroll bar, the side margin) often gets no release event (a scroll bar press, pointercancel, a release outside
// the window), so `dragging` stayed set; the browser clamping the offset when the content got shorter (a work group
// folding, the live line ending) then read as a scroll bar drag up and ended following, and the next message left the
// view where it was: the reader had to press "back to bottom". The size observer runs in the frame the content
// shrank, before that clamped scroll event is dispatched, as browsers order them.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: q.includes("pointer: fine"), addEventListener() {}, removeEventListener() {} });
  const observers: Array<(entries: ResizeObserverEntry[]) => void> = [];
  g.__resizeObservers = observers;
  g.ResizeObserver = class {
    constructor(cb: (entries: ResizeObserverEntry[]) => void) { observers.push(cb); }
    observe() {} unobserve() {} disconnect() {}
  };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});
vi.mock("../shell/chat/Composer", async (importOriginal) => ({ ...await importOriginal<typeof import("../shell/chat/Composer")>(), Composer: () => null }));
const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  history: "" as string | undefined,
  replaceEpoch: 0,
  replacing: false,
  loading: false,
  error: "",
  hasMore: true,
  loadingEarlier: false,
  earlierPage: undefined as symbol | undefined,
  streaming: "",
  streamEnded: false,
  loadEarlier: (() => Promise.resolve(undefined)) as () => Promise<symbol | undefined>,
}));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("./NavRail", async (importOriginal) => ({
  ...await importOriginal<typeof import("./NavRail")>(),
  NavRail: () => null,
}));
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("./InboxBack", () => ({ InboxBack: () => null }));

import { applyCompleteSessions, reset } from "../../lib/store";
const { ChatView } = await import("../shell/chat/ChatView");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

/** The size observers' callbacks, as the browser runs them after layout in the frame the content changed size. */
const sizesChanged = () => {
  for (const cb of (globalThis as unknown as { __resizeObservers: Array<(entries: ResizeObserverEntry[]) => void> }).__resizeObservers) cb([]);
};

let host: HTMLDivElement;
let root: Root;
let size = { scrollHeight: 0, clientHeight: 0 };
let top = 0;

beforeEach(() => {
  vi.useFakeTimers();
  localStorage.clear();
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { status: 200 }))));
  vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(() => size.scrollHeight);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(() => size.clientHeight);
  top = 0;
  vi.spyOn(HTMLElement.prototype, "scrollTop", "get").mockImplementation(() => top);
  vi.spyOn(HTMLElement.prototype, "scrollTop", "set").mockImplementation((v: number) => {
    top = Math.max(0, Math.min(v, Math.max(0, size.scrollHeight - size.clientHeight)));
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => {
    for (let i = 0; i < 4; i++) await Promise.resolve();
    root.unmount();
  });
  host.remove();
  reset();
  vi.restoreAllMocks();
  vi.clearAllTimers();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  await Promise.resolve();
});

const row = { machine_id: "mac", session_id: "s1", title: "s1", cwd: "/code", status: "idle", state: "idle" } as Session;

const currentItems: Item[] = [
  { id: "u2#0", seq: 20, ts: "2026-11-21T08:02:00Z", role: "user", kind: "text", text: "current turn" },
  { id: "a2#0", seq: 21, ts: "2026-11-21T08:02:10Z", role: "assistant", kind: "text", text: "current reply" },
];

describe("ChatView stays at the end when a card arrives after its row", () => {
  const render = () => act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
  const openAtEnd = () => {
    size = { scrollHeight: 2000, clientHeight: 800 };
    Object.assign(transcript, {
      items: [], history: "h1", replaceEpoch: 0, replacing: false, loading: true, hasMore: false,
      loadingEarlier: false, earlierPage: undefined, streaming: "", streamEnded: false, loadEarlier: () => Promise.resolve(undefined),
    });
    act(() => applyCompleteSessions([row]));
    render();
    Object.assign(transcript, { items: currentItems, loading: false });
    render();
    const scroller = host.querySelector<HTMLElement>("[data-chat-scroll]")!;
    expect(scroller.scrollTop).toBe(1200);
    act(() => scroller.dispatchEvent(new Event("scroll"))); // the browser's event for the pin itself
    return scroller;
  };

  it("follows to the new end when a card grows the content by its height with no render", () => {
    const scroller = openAtEnd();
    // the card's chunk comes in: its row grows from the empty placeholder to the card (about 80 px, its estimate)
    size = { scrollHeight: 2080, clientHeight: 800 };
    act(() => sizesChanged());
    act(() => scroller.dispatchEvent(new Event("scroll")));
    expect(scroller.scrollTop).toBe(1280);
  });

  it("follows to the new end when two cards come in one after the other", () => {
    const scroller = openAtEnd();
    size = { scrollHeight: 2080, clientHeight: 800 };
    act(() => sizesChanged());
    act(() => scroller.dispatchEvent(new Event("scroll")));
    size = { scrollHeight: 2160, clientHeight: 800 };
    act(() => sizesChanged());
    act(() => scroller.dispatchEvent(new Event("scroll")));
    expect(scroller.scrollTop).toBe(1360);
  });

  it("leaves a reader who scrolled up where they read when a card comes in below", () => {
    const scroller = openAtEnd();
    // dragged up by the scroll bar, as ChatView.follow-shrink.test.tsx leaves the end
    act(() => { scroller.dispatchEvent(new Event("pointerdown", { bubbles: true })); });
    scroller.scrollTop = 600;
    act(() => scroller.dispatchEvent(new Event("scroll")));
    size = { scrollHeight: 2080, clientHeight: 800 };
    act(() => sizesChanged());
    act(() => scroller.dispatchEvent(new Event("scroll")));
    expect(scroller.scrollTop).toBe(600);
  });
});
