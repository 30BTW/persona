// @vitest-environment jsdom
// A waiting card is told again when its chat's name changes (docs/protocol/protocol.md, Interaction `bot`, #50482): the
// same id and created_at with another session_title and bot. The page takes the new names into the card where it stands.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cardArrivalKey, detectNewCards } from "../../lib/attention";
import { loadPages } from "../../lib/lazy-page";
import { connect, flushPushes, getState, reset, useStore } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { PendingCards } from "./Interactions";

await loadPages();

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class Socket {
  static last: Socket;
  static readonly OPEN = 1;
  readyState = 1;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  constructor() { Socket.last = this; }
  send() {}
  close() { this.readyState = 3; }
}
const push = (msg: Record<string, unknown>) => act(() => { Socket.last.onmessage?.({ data: JSON.stringify(msg) }); flushPushes(); });

const helper = { id: "b", name: "Helper" };
const card = (id: string, created: string, over: Partial<Interaction> = {}): Interaction => ({
  id, machine_id: "studio", session_id: "home", session_title: "Helper", kind: "question", tool_name: "AskUserQuestion", created_at: `2026-12-30T10:00:0${created}Z`, bot: { ...helper, home: true },
  questions: [{ question: `Which one for ${id}?`, header: "", options: [{ label: `Yes ${id}` }, { label: `No ${id}` }] }], ...over,
} as Interaction);
const [first, second] = [card("one", "1"), card("two", "2")];
// another computer's bot of the same id, in a chat of the same id
const twin = card("three", "3", { machine_id: "study" });
// the bot has another Home Chat now, which the old one is folded under
const renamed: Interaction = { ...first, session_title: "Home", bot: { ...helper, home: false, untitled: true }, folded_under_machine_id: "studio", folded_under: "home-2", folded_as: "side" };

// the hub no longer names the chat on the card (#50607)
const unnamed: Interaction = { ...first, session_title: undefined };

let host: HTMLDivElement, root: Root;
function Chat({ narrow }: { narrow: boolean }) {
  const all = useStore((s) => s.interactions);
  return <PendingCards interactions={all.filter((ix) => ix.machine_id === "studio")} answered={[]} narrow={narrow} keyboard={false} onDismissKeyboard={() => {}} />;
}
beforeEach(() => {
  localStorage.clear();
  vi.stubGlobal("WebSocket", Socket);
  vi.stubGlobal("matchMedia", (media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { headers: { "Content-Type": "application/json" } })));
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  act(() => { connect(); Socket.last.onopen?.(); });
  push({ type: "hello", server_version: "v1", event_stream: "e", event_seq: 1 });
  push({ type: "machines", machines: [{ id: "studio", name: "Studio", online: true }] });
  push({ type: "sessions", machine_id: "studio", sessions: [{ machine_id: "studio", session_id: "home", title: "Helper", cwd: "/x", status: "blocked", state: "needs_you", capabilities: { read: true, send: true, approve: true } }] });
  for (const ix of [first, second, twin]) push({ type: "interaction", interaction: ix });
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

const type = (box: HTMLTextAreaElement | HTMLInputElement, text: string) => act(() => {
  Object.getOwnPropertyDescriptor(Object.getPrototypeOf(box), "value")!.set!.call(box, text);
  box.dispatchEvent(new Event("input", { bubbles: true }));
});

describe("a waiting card whose chat goes by another name", () => {
  it.each([["wide", false, renamed], ["phone", true, renamed], ["without a name now", false, unnamed]])("stays the first, with the words typed into it and the focus (%s)", async (_, narrow, again) => {
    await act(async () => root.render(<Chat narrow={narrow} />));
    const box = host.querySelector<HTMLTextAreaElement | HTMLInputElement>("textarea, input")!;
    act(() => box.focus());
    type(box, "Neither, wait a day");
    expect(document.activeElement).toBe(box);
    push({ type: "interaction", interaction: again });
    await act(async () => { await new Promise((r) => setTimeout(r)); });
    expect(host.querySelector("[data-pending-card]")!.textContent).toContain("Which one for one?");
    expect(host.querySelector("textarea, input")).toBe(box);
    expect(box.value).toBe("Neither, wait a day");
    expect(document.activeElement).toBe(box);
  });

  it("is still one card, and another computer's of the same bot and chat ids keeps its names", () => {
    push({ type: "interaction", interaction: renamed });
    expect(getState().interactions).toHaveLength(3);
    expect(getState().interactions).toEqual(expect.arrayContaining([renamed, second, twin]));
  });

  it("is no new question to tell anyone about, while a later one under the same id is", () => {
    const bot = { machine_id: "studio", session_id: "home", status: "blocked", state: "needs_you" } as Session;
    const waiting = new Map([["studio/home", "needs_you" as const]]);
    const known = new Map([first, second].map((ix) => [cardArrivalKey(ix), 1]));
    const told = (cards: Interaction[]) => detectNewCards(known, cards, waiting, waiting, [bot], new Set(), 2).events;
    expect(told([renamed, second])).toEqual([]);
    expect(told([{ ...renamed, created_at: "2026-12-30T11:00:00Z" }, second])).toHaveLength(1);
  });
});
