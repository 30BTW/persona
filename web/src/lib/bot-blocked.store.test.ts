// @vitest-environment jsdom
// A bot kept to Orca as the page hears of it: over the socket, and by the refusal of what this page asks, sends or answers.
// Nothing is sent again by itself, and an outcome nobody knows is never told as "not sent".
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { createElement } from "react";
import { interactionCanAnswer, cardToRead } from "./answer-target";
import { api, ApiError, setToken } from "./api";
import { resetBotBlockedForTests } from "./bot-blocked";
import { botNews, useBotChatShut, useBotRowShut } from "./bot-shut";
import { answerCard } from "./card-answer";
import { createBotChat, unconfirmedBotChat } from "./bot-chats";
import { untilDelivered } from "./ops";
import { entryReason, keepFailed, outboxEntry, outboxKey, retryOutboxEntry } from "./outbox";
import { connect, getState, reset, setOutbox } from "./store";
import type { AgentSession } from "./agents";
import type { Interaction, Session } from "./types";

class Socket {
  static OPEN = 1;
  static last: Socket;
  readyState = 1;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  constructor(public url: string) { Socket.last = this; }
  send() {}
  close() { this.readyState = 3; }
  push(value: unknown) { this.onmessage?.({ data: JSON.stringify(value) }); }
}
const REFUSED = { error: "This Bot is handled in Orca only.", code: "bot_blocked", retryable: false, delivered: "none" };
const bot = { id: "b1", name: "Helper" };
const chat = (sid: string, over: object = {}) => ({ machine_id: "m1", session_id: sid, title: sid, cwd: "/w", status: "idle", state: "idle", capabilities: { send: true, approve: true, read: true }, bot, ...over }) as unknown as Session;
const card = { id: "ix 1", machine_id: "m1", session_id: "side", kind: "question", created_at: "2026-12-31T00:00:00Z", questions: [{ question: "Which one?", options: [{ label: "A" }, { label: "B" }] }], bot } as unknown as Interaction;
let answers: (path: string, init: RequestInit) => Response | Promise<Response> | undefined;
let sent: string[];
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const read = <T,>(hook: () => T): T => { let out!: T; renderToStaticMarkup(createElement(() => { out = hook(); return null; })); return out; };
const shut = (sid: string, mid = "m1") => read(() => useBotChatShut(mid, sid));
const now = () => getState().interactions.find((x) => x.id === card.id)!;

beforeEach(() => {
  localStorage.clear();
  setToken("t1");
  resetBotBlockedForTests();
  sent = [];
  answers = () => undefined;
  vi.stubGlobal("WebSocket", Socket);
  vi.stubGlobal("fetch", vi.fn(async (url: string, init: RequestInit = {}) => {
    const path = new URL(url, "http://demo").pathname.replace("/api/v1", "");
    if ((init.method ?? "GET") !== "GET") sent.push(path);
    return (await answers(path, init)) ?? json(200, {});
  }));
  connect();
  Socket.last.onopen?.();
  Socket.last.push({ type: "hello", features: [] });
  Socket.last.push({ type: "sessions", machine_id: "m1", sessions: [chat("home"), chat("side")] });
  Socket.last.push({ type: "interaction", interaction: card });
});
afterEach(() => {
  reset();
  vi.unstubAllGlobals();
});

describe("over the socket", () => {
  it("a subscription that is refused for it closes that chat, and any other failed one none", () => {
    const failed = { type: "error", machine_id: "m1", session_id: "home", backlog: true, incomplete: true, error: "…" };
    for (const code of ["node_unreachable", "forbidden", "session_gone", undefined]) Socket.last.push({ ...failed, code });
    Socket.last.push({ type: "error", code: "bot_blocked" }); // of no chat
    expect(shut("home")).toBe(false);
    Socket.last.push({ ...failed, code: "bot_blocked", retryable: false, delivered: "none" });
    expect([shut("home"), shut("side"), shut("home", "m2")]).toEqual([true, false, false]);
    Socket.last.push({ type: "sessions", machine_id: "m1", sessions: [chat("home"), chat("side")] });
    expect(shut("home")).toBe(false);
  });

  it("a card that says it closes its chat and stays where it is, to read", () => {
    Socket.last.push({ type: "interaction", interaction: { ...card, terminal_only: true, answer_in: "orca", bot: { ...bot, blocked: true } } });
    expect(shut("side")).toBe(true);
    expect(getState().interactions).toHaveLength(1);
    expect([cardToRead(now()), interactionCanAnswer(now(), chat("side"))]).toEqual(["orca", false]);
    // the same card without the marks can be answered again
    Socket.last.push({ type: "interaction", interaction: card });
    expect(interactionCanAnswer(now(), chat("side"))).toBe(true);
  });
});

describe("a refused request", () => {
  it("closes the chat or the bot's row it was for, whatever its path has in it", async () => {
    answers = () => json(403, REFUSED);
    await expect(api("/sessions/m1/a%2Fb/queue")).rejects.toBeInstanceOf(ApiError);
    await expect(api("/agents/sessions/bot_a%3Aendpoint/messages?limit=50")).rejects.toBeInstanceOf(ApiError);
    expect([shut("a/b"), read(() => useBotRowShut("bot_a:endpoint")), shut("home")]).toEqual([true, true, false]);
  });

  it("makes an answered card one to read: not answered, not gone, and asked once", async () => {
    answers = (path) => (path.endsWith("/resolve") ? json(403, REFUSED) : undefined);
    const r = await answerCard(now(), { answers: { "Which one?": "A" } } as never);
    expect(r).toMatchObject({ ok: false });
    expect(now()).toMatchObject({ created_at: card.created_at, terminal_only: true, answer_in: "orca", bot: { id: "b1", blocked: true } });
    expect(await answerCard(now(), { answers: { "Which one?": "A" } } as never)).toMatchObject({ ok: false });
    expect(sent.filter((p) => p.endsWith("/resolve"))).toHaveLength(1);
    expect(shut("side")).toBe(true);
  });

  it("is no word on an earlier try that had no answer", async () => {
    const tries: (() => Promise<unknown>)[] = [() => Promise.reject(new TypeError("Failed to fetch")), () => Promise.reject(new ApiError(403, "no", { ...REFUSED }))];
    const clock = { now: () => 0, wait: async () => {}, online: () => true };
    await expect(untilDelivered(() => tries.shift()!(), clock)).rejects.toMatchObject({ code: "bot_blocked", body: { delivered: "unknown" } });
    await expect(untilDelivered(() => Promise.reject(new ApiError(403, "no", { ...REFUSED })), clock)).rejects.toMatchObject({ body: { delivered: "none" } });
  });
});

describe("a message that was on its way", () => {
  const message = { id: "00000000-0000-4000-8000-000000000001", text: "Water the plants", images: [], at: Date.now() };
  const key = outboxKey("m1", "side");
  beforeEach(() => { answers = (path) => (path.endsWith("/messages") ? json(403, REFUSED) : undefined); });

  it("refused at once ends there, with its words", () => {
    keepFailed("m1", "side", message, new ApiError(403, "no", { ...REFUSED }));
    expect(outboxEntry("m1", "side", message.id)).toMatchObject({ state: "failed", newId: true, inDoubt: false, text: message.text });
  });

  it("tried before without an answer keeps its id, and nobody says it was not sent", async () => {
    setOutbox(key, [{ ...message, state: "failed", error: "No connection", newId: false }] as never);
    const { id, sent: done } = retryOutboxEntry("m1", "side", message.id);
    await done;
    expect(id).toBe(message.id);
    const kept = outboxEntry("m1", "side", message.id)!;
    expect(kept).toMatchObject({ state: "failed", newId: false, inDoubt: true, text: message.text });
    expect(entryReason(kept)).not.toContain(REFUSED.error);
    expect(sent.filter((p) => p.endsWith("/messages"))).toHaveLength(1);
  });

  it("is not sent when the bot is open again", async () => {
    keepFailed("m1", "side", message, new ApiError(403, "no", { ...REFUSED }));
    botNews({ rows: [{ id: "bot_a:endpoint", bot: { botId: "b1", machineId: "m1", status: "idle", blocked: true } } as AgentSession] });
    botNews({ rows: [{ id: "bot_a:endpoint", bot: { botId: "b1", machineId: "m1", status: "idle", sessionId: "side" } } as AgentSession] });
    Socket.last.push({ type: "sessions", machine_id: "m1", sessions: [chat("home"), chat("side")] });
    await new Promise((r) => setTimeout(r, 30));
    expect(shut("side")).toBe(false);
    expect(sent).toEqual([]);
    expect(outboxEntry("m1", "side", message.id)?.state).toBe("failed");
  });
});

it("a new chat refused after a try nobody answered keeps its id", async () => {
  const target = { rowId: "bot_a:endpoint", machineId: "m1", botId: "b1" };
  answers = () => json(502, { error: "away", code: "bot_chat_unavailable" });
  await expect(createBotChat(target)).rejects.toBeInstanceOf(ApiError);
  answers = () => json(403, REFUSED);
  await expect(createBotChat(target)).rejects.toMatchObject({ code: "bot_blocked" });
  expect(unconfirmedBotChat(target)).toBe(true);
});
