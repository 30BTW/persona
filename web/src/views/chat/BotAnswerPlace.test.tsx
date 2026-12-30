// @vitest-environment jsdom
// When a closed chat's question card may say that its answer goes to the bot's Home Chat (#50239): a message sent from the
// page can open the chat again before its row says so, so the line goes with the send and comes back only once Orca,
// asked after that, has it closed. Over the real store, outbox and REST client.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { refreshAgentSessions, resetAgents } from "../../lib/agents";
import { ApiError } from "../../lib/api";
import { resetBotHomesForTests } from "../../lib/bot-home";
import { beginMessageSend } from "../../lib/message-send";
import { discardOutbox, keepFailed } from "../../lib/outbox";
import { applyCompleteSessions, getState, reset } from "../../lib/store";
import type { Interaction, Machine, Session } from "../../lib/types";
import { BotAnswerPlace } from "./BotAnswerPlace";
import { ApprovalHostChat } from "./chat-context";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const chat = (status: string, mid = "m1"): Session => ({ machine_id: mid, session_id: "old", title: "Home", cwd: "/x", status, state: status === "offline" ? "offline" : "idle", bot: { id: "b-1", name: "Helper", home: false } }) as Session;
const card = (mid: string) => ({ id: `i-${mid}`, machine_id: mid, session_id: "old", kind: "question", bot: { id: "b-1", name: "Helper", home: false } }) as Interaction;
/** Two computers with a bot of one name, one id and one chat id, each with a question left on its closed chat. */
const rows = ["m1", "m2"].map((mid) => ({
  id: `bot_${mid}:endpoint`, source: `bot_${mid}`, sessionKey: "endpoint", provider: "bot", title: "Helper", canSend: true, unreadCount: 0, rankTimeMs: 1,
  bot: { botId: "b-1", machineId: mid, sessionId: "home", status: "needs_you", chatsAvailable: true, waiting: [{ id: "q", sessionId: "old", closed: true }] },
}));
let host: HTMLDivElement, root: Root;
/** Each reading of a bot's chats, answered when the test says so: whether Orca has the chat closed. */
let asked: { mid: string; answer: (closed: boolean) => Promise<void>; fail: () => Promise<void> }[];
let turn = 0;
const settle = async () => { for (let i = 0; i < 4; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); }); };
const says = (mid = "m1") => Boolean(host.querySelector(`[data-on=${mid}] [data-bot-answer-place]`));
const push = (status: string, mid = "m1") => act(async () => applyCompleteSessions([chat(status, mid)]));
const send = async (mid = "m1") => { const id = `msg-${++turn}`; let flight!: ReturnType<typeof beginMessageSend>; await act(async () => { flight = beginMessageSend(mid, "old", id, "hello"); }); return { id, flight }; };
const fail = (id: string, e: unknown) => act(async () => keepFailed("m1", "old", { id, text: "hello", images: [], at: 1 }, e));
const REFUSED = new ApiError(422, "no", { error: "no", code: "refused" }), LOST = new TypeError("Failed to fetch"), DOUBT = new ApiError(504, "?", { error: "?", delivered: "unknown" });

beforeAll(() => initI18n("en"));
beforeEach(async () => {
  localStorage.clear();
  resetAgents();
  resetBotHomesForTests();
  asked = [];
  read = undefined;
  getState().features = ["sessions_lookup"];
  getState().conn = "online";
  vi.stubGlobal("fetch", (url: string) => {
    const { pathname } = new URL(url, "https://example.invalid");
    const json = (body: unknown) => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
    const mid = /\/agents\/sessions\/bot_(m\d)[^/]*\/chats$/.exec(pathname)?.[1];
    if (mid) {
      return new Promise<Response>((yes, no) => {
        asked.push({ mid, answer: async (closed) => { yes(json({ machineId: mid, botId: "b-1", canCreate: true, chats: [{ chatId: "h", sessionId: "home", home: true }, { chatId: "o", sessionId: "old", closed }] })); await settle(); }, fail: async () => { no(new TypeError("Failed to fetch")); await settle(); } });
      });
    }
    if (pathname === "/api/v1/sessions") {
      const q = new URL(url, "https://example.invalid").searchParams, mid = q.get("machine_id") ?? "";
      const found = q.get("session_id") === "old" && read ? [chat(read, mid)] : [];
      return Promise.resolve(json({ sessions: found, remove: [], total: found.length, has_more: false, revision: "r" }));
    }
    return Promise.resolve(json(pathname === "/api/v1/agents/sessions" ? { sessions: rows } : pathname === "/api/v1/agents" ? { sources: rows.map((r) => ({ source: r.source, enabled: true })) } : {}));
  });
  getState().machines = ["m1", "m2"].map((id) => ({ id, name: id, online: true, engines: [{ id: "orca", name: "Orca", available: true, version: "1.4.327" }] })) as Machine[];
  await refreshAgentSessions();
  applyCompleteSessions([chat("offline"), chat("offline", "m2")]);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetAgents();
  vi.unstubAllGlobals();
});
let read: string | undefined; // the status of the chat's row as the hub has it, read by computer and session
const inbox = async (mid = "m1") => { await act(async () => root.render(<div data-on={mid}><BotAnswerPlace ix={card(mid)} /></div>)); await settle(); };
const draw = async (mids = ["m1"]) => { await act(async () => root.render(mids.map((mid) => <div key={mid} data-on={mid}><ApprovalHostChat.Provider value={{ mid, sid: "old" }}><BotAnswerPlace ix={card(mid)} /></ApprovalHostChat.Provider></div>))); await settle(); };
/** The line on the page, as Orca has just confirmed it. */
const shown = async () => { await draw(); await asked[0].answer(true); expect(says()).toBe(true); };

describe("the line on a closed chat's question", () => {
  it("waits for Orca's word, asks again when there is none, and is not said when the chat is open after all", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"], shouldAdvanceTime: true });
    try {
      await draw();
      expect([says(), asked.length]).toEqual([false, 1]);
      await asked[0].fail();
      expect(says()).toBe(false);
      await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
      expect(asked.length).toBe(2);
      await asked[1].answer(false); // this page's row is behind
      expect(says()).toBe(false);
    } finally {
      vi.useRealTimers();
    }
  });

  it("goes with the send, before any answer or push, and stays away when the chat opened", async () => {
    await shown();
    const { flight } = await send();
    expect([says(), asked.length]).toEqual([false, 1]);
    await act(async () => flight.finish("delivered"));
    await push("offline"); // a row from before the message
    await asked[1].answer(false);
    expect(says()).toBe(false);
    await push("done");
    expect(says()).toBe(false);
  });

  it("does not come back for an old row that arrives after the open one, but does once Orca has the chat closed again", async () => {
    await shown();
    await act(async () => (await send()).flight.finish("delivered"));
    await push("done");
    await push("offline"); // out of order
    await asked.at(-1)!.answer(false);
    expect(says()).toBe(false);
    await push("done");
    await push("offline"); // closed at the computer
    expect(says()).toBe(false);
    await asked.at(-1)!.answer(true);
    expect(says()).toBe(true);
  });

  it("is not fooled by a message sent while the page still took the replaced chat for open", async () => {
    await push("idle"); // Orca has closed it, the page does not know yet
    await draw();
    const { flight } = await send();
    await act(async () => flight.finish("delivered")); // opens it again
    await push("offline"); // the news of the closing, late
    expect(says()).toBe(false);
    await asked.at(-1)!.answer(false);
    expect(says()).toBe(false);
  });

  it("comes back after a refused message only when Orca, asked since, still has the chat closed", async () => {
    await shown();
    const { id, flight } = await send();
    await act(async () => flight.finish("failed"));
    expect([says(), asked.length]).toEqual([false, 1]);
    await fail(id, REFUSED);
    expect([says(), asked.length]).toEqual([false, 2]);
    await asked[1].answer(true);
    expect(says()).toBe(true);
    await act(async () => { discardOutbox("m1", "old", id); }); // the failed bubble deleted
    expect(says()).toBe(true);
  });

  it.each([["the connection dropped", LOST], ["the hub cannot tell", DOUBT]])("stays away after a message when %s, also once its bubble is deleted", async (_, e) => {
    await shown();
    const { id, flight } = await send();
    await act(async () => flight.finish("failed"));
    await fail(id, e);
    await act(async () => { discardOutbox("m1", "old", id); });
    await push("offline");
    await settle();
    expect([says(), asked.length]).toEqual([false, 1]);
  });

  it("takes no answer to a question from before the message, nor one refusal for two messages", async () => {
    await draw();
    const first = await send(), second = await send();
    await asked[0].answer(true); // asked before both
    expect(says()).toBe(false);
    await act(async () => first.flight.finish("failed"));
    await fail(first.id, REFUSED);
    expect([says(), asked.length]).toEqual([false, 1]);
    await act(async () => second.flight.finish("failed"));
    await fail(second.id, REFUSED);
    await asked[1].answer(true);
    expect(says()).toBe(true);
  });

  it("asks again when the page is left after a message and opened before the row changes", async () => {
    await shown();
    await act(async () => (await send()).flight.finish("delivered"));
    act(() => root.render(null));
    await draw();
    expect(says()).toBe(false);
    await asked.at(-1)!.answer(false);
    expect(says()).toBe(false);
  });

  it("is each computer's own, though bot, name and chat id are the same", async () => {
    await draw(["m1", "m2"]);
    for (const a of [...asked]) await a.answer(true);
    expect([says("m1"), says("m2")]).toEqual([true, true]);
    await send("m2");
    expect([says("m1"), says("m2")]).toEqual([true, false]);
    await push("done", "m2");
    expect([says("m1"), says("m2")]).toEqual([true, false]);
  });

  it("goes by the chat's own row, read by computer and session, where no list has it: the Inbox", async () => {
    read = "done"; // the row this page kept from before says closed; the hub has it open
    await inbox();
    await asked[0].answer(true);
    expect(says()).toBe(false);
    act(() => root.render(null));
    read = "offline";
    await inbox();
    await asked.at(-1)!.answer(true);
    expect(says()).toBe(true);
    await push("offline", "m2");
    await push("done", "m2"); // the same bot, chat and card on another computer
    expect(says()).toBe(true);
    await push("done");
    expect(says()).toBe(false);
  });

  it("says nothing where the hub knows no such chat", async () => {
    reset();
    getState().features = ["sessions_lookup"];
    getState().conn = "online";
    await inbox();
    expect([says(), asked.length]).toEqual([false, 0]);
  });
});
