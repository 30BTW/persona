// @vitest-environment jsdom
// A bot kept to Orca as the page hears of it: over the socket, and by the refusal of what this page asks, sends or answers.
// Nothing is sent again by itself, and an outcome nobody knows is never told as "not sent".
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { createElement } from "react";
import { interactionCanAnswer, cardToRead } from "./answer-target";
import { api, ApiError, setToken } from "./api";
import { resetBotBlockedForTests } from "./bot-blocked";
import { botNews, useBotChatShut, useBotRowShut, waits } from "./bot-shut";
import { answerCard } from "./card-answer";
import { createBotChat, unconfirmedBotChat } from "./bot-chats";
import { untilDelivered } from "./ops";
import { entryReason, keepFailed, outboxEntry, outboxKey, retryOutboxEntry } from "./outbox";
import { connect, getState, refresh, reset, setOutbox } from "./store";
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

// An older hub's card says nothing of a bot: whose it is, the row of its chat says.
describe("a card that comes without a bot", () => {
  const { bot: _, ...bare } = { ...card, id: "ix 2", session_title: "Login page", task_title: "Login page", cwd: "/w/login", summary: "Which one?" } as Interaction;
  const seen = () => getState().interactions.find((x) => x.id === "ix 2")!;
  const push = (value: object) => Socket.last.push(value);

  it("keeps the bot's name when something else closes it, though its chat has left the list, and nothing of the chat", () => {
    for (const close of [() => botNews({ rows: [{ id: "bot_a:endpoint", bot: { botId: "b1", machineId: "m1", blocked: true } } as AgentSession] }), () => botNews({ refused: "/sessions/m1/side/items" })]) {
      push({ type: "sessions", machine_id: "m1", sessions: [chat("home"), chat("side")] });
      push({ type: "interaction", interaction: { ...bare } });
      push({ type: "sessions", machine_id: "m1", sessions: [] });
      close();
      expect(seen()).toMatchObject({ bot: { id: "b1", name: "Helper", blocked: true }, terminal_only: true, answer_in: "orca" });
      expect(JSON.stringify(seen())).not.toMatch(/Which one|Login|login|"A"/);
      reset();
      resetBotBlockedForTests();
      connect();
      Socket.last.onopen?.();
      push({ type: "hello", features: [] });
    }
  });

  it("goes by the chat on its own computer, and by nothing where that is not known", () => {
    push({ type: "sessions", machine_id: "m2", sessions: [{ ...chat("side"), machine_id: "m2", bot: { id: "b1", name: "The other helper" } }] });
    push({ type: "interaction", interaction: { ...bare, session_id: "gone" } });
    botNews({ refused: "/sessions/m1/gone/items" });
    expect(seen().bot).toEqual({ id: "", blocked: true });
    push({ type: "interaction", interaction: { ...bare, machine_id: "m2" } });
    botNews({ refused: "/sessions/m2/side/items" });
    expect(seen().bot).toMatchObject({ name: "The other helper" });
  });

  it("keeps the name when its answer is refused", async () => {
    push({ type: "interaction", interaction: { ...bare } });
    answers = (path) => (path.endsWith("/resolve") ? json(403, REFUSED) : undefined);
    await answerCard(seen(), { answers: { "Which one?": "A" } });
    expect(seen().bot).toMatchObject({ name: "Helper", blocked: true });
    expect(sent.filter((path) => path.endsWith("/resolve"))).toHaveLength(1);
  });
});

// What was kept of a chat has to be enough for such a card: the row of a chat that is blocked is in no list.
describe("a card without a bot after a reload", () => {
  const { bot: _, ...bare } = { ...card, id: "ix 2", session_title: "Login page", cwd: "/w/login", summary: "Which one?" } as Interaction;
  const hand = "bot_a:endpoint", row = (blocked: boolean) => [{ id: hand, title: "Helper", bot: { botId: "b1", machineId: "m1", status: "idle", ...(blocked && { blocked }) } } as AgentSession];
  const push = (value: object) => Socket.last.push(value);
  const seen = (id = "ix 2") => getState().interactions.find((x) => x.id === id)!;
  const says = (id?: string) => /Which one|Login|login|"A"/.test(JSON.stringify(seen(id)));
  /** The page as it starts anew: only what is stored is still there. */
  const reload = (features: string[] = []) => {
    reset();
    resetBotBlockedForTests();
    connect();
    Socket.last.onopen?.();
    push({ type: "hello", features });
  };
  const wait = () => new Promise((r) => setTimeout(r, 30));
  let exact: Session[], reads: string[], pending: Interaction[], away: boolean, held: undefined | (() => Promise<Response>);

  beforeEach(() => {
    [exact, reads, pending, away, held] = [[], [], [{ ...bare }], false, undefined];
    answers = (path) => (path === "/interactions" ? json(200, { interactions: pending }) : undefined);
    const other = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (url, init) => {
      const at = new URL(String(url), "http://demo"), sid = at.searchParams.get("session_id");
      if (!sid) return at.pathname.endsWith("/sessions") ? json(200, { sessions: [], remove: [], added: [], has_more: false, total: 0, revision: "s1" }) : other(url, init);
      reads.push(sid);
      if (away) return json(502, { error: "away" });
      if (held) return held();
      return json(200, { sessions: exact.filter((s) => s.session_id === sid && s.machine_id === at.searchParams.get("machine_id")), remove: [], has_more: false, total: 1, revision: "s1" });
    });
    push({ type: "interaction_resolved", id: card.id });
    push({ type: "interaction", interaction: { ...bare } });
    botNews({ rows: row(true) });
    push({ type: "sessions", machine_id: "m1", sessions: [] });
  });

  it("says nothing of what it asks before any list is there, nor when it comes once more", () => {
    push({ type: "interaction", interaction: { ...bare } });
    expect(seen()).toMatchObject({ bot: { id: "b1", name: "Helper", blocked: true } });
    expect(says()).toBe(false);
    reload();
    for (let i = 0; i < 2; i++) {
      push({ type: "interaction", interaction: { ...bare } });
      expect(seen()).toMatchObject({ bot: { id: "", blocked: true }, terminal_only: true, answer_in: "orca" });
      expect(says()).toBe(false);
    }
    // the bot's row says what it is called: by the id that was kept, not by a name
    botNews({ rows: [{ id: "bot_z:endpoint", title: "Helper", bot: { botId: "b2", machineId: "m1", status: "idle", blocked: true } } as AgentSession] });
    expect(seen().bot).toEqual({ id: "", blocked: true });
    botNews({ rows: row(true) });
    expect(seen().bot).toEqual({ id: "b1", name: "Helper", blocked: true });
    expect(says()).toBe(false);
  });

  it("is not taken for one by the chat's id on another computer, by a chat nobody knows, or under another sign-in", async () => {
    reload();
    push({ type: "interaction", interaction: { ...bare, id: "ix far", machine_id: "m2" } });
    push({ type: "interaction", interaction: { ...bare, id: "ix other", session_id: "elsewhere" } });
    botNews({ rows: row(true) });
    expect([says("ix far"), says("ix other"), seen("ix far").bot, seen("ix other").bot]).toEqual([true, true, undefined, undefined]);
    setToken("t2");
    push({ type: "interaction", interaction: { ...bare, id: "ix theirs" } });
    expect(says("ix theirs")).toBe(true);
  });

  it("goes by the hub once that says whose it is", () => {
    reload();
    push({ type: "interaction", interaction: { ...bare, bot } });
    expect(says()).toBe(true);
  });

  it("keeps no more in the browser than which are closed", () => {
    const kept = Object.entries(localStorage).filter(([key]) => key.endsWith(":bots-blocked"));
    expect(kept.map(([, value]) => JSON.parse(value))).toEqual([[["m1/b1"], expect.arrayContaining([[hand, "m1/b1"], ["m1/side", "m1/b1"]]), []]]);
  });

  it("is back with its words once its bot and its chat are open again, though no list has the chat", async () => {
    reload(["sessions_list", "sessions_lookup"]);
    await wait();
    expect([says(), reads]).toEqual([false, ["side"]]); // the lists ask for the row of every waiting card
    botNews({ rows: row(false) });
    await wait();
    expect(says()).toBe(false); // its bot is open, the chat has no row: a rule can be about that chat alone
    expect(reads.length).toBeGreaterThan(1);
    const asked = reads.length;
    botNews({ rows: row(false) });
    await wait();
    expect(reads).toHaveLength(asked); // not again and again
    exact = [chat("side")];
    push({ type: "interaction", interaction: { ...bare } });
    await wait();
    expect([says(), seen().bot, shut("side")]).toEqual([true, undefined, false]);
    expect(sent).toEqual([]);
  });

  it("is not opened by a row that was asked for before its bot was blocked once more", async () => {
    reload(["sessions_list", "sessions_lookup"]);
    await wait();
    const answer: ((rows: Session[]) => void)[] = [];
    held = () => new Promise((r) => answer.push((rows) => r(json(200, { sessions: rows, remove: [], has_more: false, total: 1, revision: "s1" }))));
    for (const blocked of [false, true, false]) botNews({ rows: row(blocked) });
    expect(answer.length).toBeGreaterThan(1);
    answer[0]([chat("side")]);
    await wait();
    expect([says(), shut("side")]).toEqual([false, true]);
    answer.at(-1)!([chat("side")]);
    await wait();
    expect([says(), shut("side")]).toEqual([true, false]);
  });

  it("is not opened by the row from before when the read of the new one fails", async () => {
    exact = [chat("side", { hidden_by_directory: true })];
    reload(["sessions_list", "sessions_lookup"]);
    await wait();
    const read = reads.length;
    away = true;
    botNews({ rows: row(false) });
    await wait();
    expect(reads.length).toBeGreaterThan(read);
    expect([says(), shut("side")]).toEqual([false, true]);
  });

  it("is still known by its chat when the bot has more chats than are kept", () => {
    reload();
    botNews({ rows: row(false) });
    push({ type: "sessions", machine_id: "m1", sessions: [chat("side"), ...Array.from({ length: 300 }, (_, i) => chat(`c${i}`))] });
    push({ type: "interaction", interaction: { ...bare } });
    expect(says()).toBe(true);
    botNews({ rows: row(true) });
    push({ type: "sessions", machine_id: "m1", sessions: [] });
    reload();
    push({ type: "interaction", interaction: { ...bare } });
    expect(says()).toBe(false);
  });

  it("is known over a reload also when it came to a shut chat later, among more than are kept", () => {
    push({ type: "interaction_resolved", id: "ix 2" });
    reload();
    botNews({ rows: row(false) });
    push({ type: "sessions", machine_id: "m1", sessions: [chat("side"), ...Array.from({ length: 300 }, (_, i) => chat(`c${i}`))] });
    botNews({ rows: row(true) });
    push({ type: "sessions", machine_id: "m1", sessions: [] });
    push({ type: "interaction", interaction: { ...bare, id: "ix late" } });
    expect(says("ix late")).toBe(false);
    reload();
    push({ type: "interaction", interaction: { ...bare, id: "ix late" } });
    expect(says("ix late")).toBe(false);
  });

  it("stays closed when a chat was told of alone, until a list has it", async () => {
    botNews({ refused: "/sessions/m1/side/items" });
    botNews({ rows: row(false) });
    exact = [chat("side")];
    reload(["sessions_list", "sessions_lookup"]);
    await wait();
    expect(says()).toBe(false);
    push({ type: "sessions", machine_id: "m1", sessions: [chat("side")] });
    await wait();
    expect(says()).toBe(true);
  });
});

// The same row as below, on a hub with pages: when the block ends the card comes without the mark first, and nobody has read since whether a rule hides its folder.
describe("the end of a block, with the row of the chat from before", () => {
  const push = (value: object) => Socket.last.push(value), old = () => chat("side", { hidden_by_directory: true }), wait = () => new Promise((r) => setTimeout(r, 30));
  const blocked = { ...card, terminal_only: true, answer_in: "orca", bot: { ...bot, blocked: true } } as Interaction;
  const listed = async () => (await import("./sessions")).directoryVisibleCards(getState().interactions).map((ix) => ix.id);
  const says = () => JSON.stringify(getState().interactions).includes("Which one?");
  let exact: (sid: string) => Promise<Response>, pending: Interaction[], reads: number, asks: number, list: Session[];
  const rowsOf = (...rows: Session[]) => json(200, { sessions: rows, remove: [], has_more: false, total: rows.length, revision: "s1" });

  beforeEach(async () => {
    [exact, pending, reads, list] = [async () => rowsOf(old()), [blocked], 0, []];
    answers = (path) => { if (path !== "/interactions") return undefined; asks++; return json(200, { interactions: pending }); };
    const other = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (url, init) => {
      const at = new URL(String(url), "http://demo");
      if (at.searchParams.has("session_id")) { reads++; return exact(at.searchParams.get("session_id")!); }
      return at.pathname.endsWith("/sessions") ? json(200, { sessions: list, remove: [], added: [], has_more: false, total: list.length, revision: `s${list.length}` }) : other(url, init);
    });
    reset();
    resetBotBlockedForTests();
    connect();
    Socket.last.onopen?.();
    push({ type: "hello", features: ["sessions_list", "sessions_lookup"] });
    push({ type: "interaction", interaction: blocked });
    await wait();
    expect(await listed()).toEqual([card.id]);
    reads = asks = 0;
    pending = [card];
  });
  /** The card comes without the mark, twice as the hub does it: it is still counted, and says nothing yet. */
  const lift = async () => {
    for (let i = 0; i < 2; i++) push({ type: "interaction", interaction: card });
    expect([await listed(), says()]).toEqual([[card.id], false]);
  };

  it("counts the card on, and opens it with the row that is read then", async () => {
    exact = async () => rowsOf(chat("side"));
    await lift();
    await wait();
    expect([await listed(), says(), reads, asks]).toEqual([[card.id], true, 1, 1]);
    expect(now()).toMatchObject({ questions: card.questions, bot });
    expect(sent).toEqual([]);
  });

  it("takes it away when a rule still hides the folder, without a word before that", async () => {
    let answer = () => {};
    exact = () => new Promise((r) => { answer = () => r(rowsOf(old())); });
    await lift();
    await wait();
    expect([await listed(), says()]).toEqual([[card.id], false]);
    answer();
    await wait();
    expect([await listed(), reads]).toEqual([[], 1]);
  });

  // the server has no row for the first moment after it says that the card is open
  for (const [what, none] of [["there is no row yet", () => rowsOf()], ["the read fails", () => json(502, { error: "away" })]] as const) it(`takes it for no answer when ${what}, and reads again when the card or a change of the list comes`, async () => {
    exact = async () => none();
    await lift();
    await wait();
    expect([await listed(), says()]).toEqual([[card.id], false]);
    if (what === "the read fails") return;
    exact = async () => rowsOf(chat("side"));
    push({ type: "interaction", interaction: card });
    await wait();
    expect([await listed(), says()]).toEqual([[card.id], true]);
  });

  it("reads the row of a chat once for all its cards, and the waiting cards once", async () => {
    const cards = await many(1, 5);
    exact = async (sid) => rowsOf(chat(sid));
    cards.open();
    expect(cards.words()).toBe(0);
    await wait();
    expect([cards.words(), reads, asks]).toEqual([5, 1, 1]);
  });

  it("has four such reads out at most, and reads the waiting cards once for all of them", async () => {
    const cards = await many(9, 1), answer: (() => void)[] = [];
    let most = 0;
    exact = (sid) => new Promise((r) => { most = Math.max(most, answer.push(() => r(rowsOf(chat(sid))))); });
    cards.open();
    while (answer.length) {
      expect(asks).toBe(0);
      answer.shift()!();
      await wait();
      botNews({ chats: [] }); // anything else that the hub says meanwhile
    }
    expect([cards.words(), reads, most, asks]).toEqual([9, 9, 4, 1]);
  });

  it("reads the waiting cards once when several give up together", async () => {
    const cards = await many(1, 4);
    cards.open();
    await wait();
    for (let i = 0; i < 3; i++) { expect(asks).toBe(0); botNews({ chats: [], change: true }); await wait(); }
    expect(asks).toBe(1);
  });

  /** Many waiting cards, blocked and open again: `chats` of them, `each` with as many cards. */
  const many = async (chats: number, each: number) => {
    const open = Array.from({ length: chats * each }, (_, i) => ({ ...card, id: `ix m${i}`, session_id: `m${i % chats}` })), shut = open.map((ix) => ({ ...blocked, id: ix.id, session_id: ix.session_id }) as Interaction);
    exact = async () => rowsOf();
    for (const interaction of shut) push({ type: "interaction", interaction });
    await wait();
    return { open: () => { [pending, reads, asks] = [[blocked, ...open], 0, 0]; for (const interaction of open) push({ type: "interaction", interaction }); }, words: () => open.filter((ix) => JSON.stringify(getState().interactions.find((x) => x.id === ix.id)).includes("Which one?")).length };
  };

  /** The reads of a row, answered by hand: `[chat, answer]` in the order they were asked. */
  const byHand = () => {
    const asked: [string, (row?: Session) => void][] = [];
    exact = (sid) => new Promise((r) => { asked.push([sid, (row) => r(rowsOf(...(row ? [row] : [])))]); });
    return asked;
  };
  const far = { ...card, id: "ix 3", session_id: "far" } as Interaction, farBlocked = { ...blocked, id: "ix 3", session_id: "far" } as Interaction;

  // blocked again, and open again while the row for the first end is still out: a rule hides the folder by then
  for (const late of [true, false]) it(`takes no row from before a second block for its end, when that comes ${late ? "first" : "last"}`, async () => {
    const read = byHand();
    push({ type: "interaction", interaction: card });
    push({ type: "interaction", interaction: blocked });
    push({ type: "interaction", interaction: card });
    expect(read).toHaveLength(2); // asked anew at once
    const answers = [() => read[0][1](chat("side")), () => read[1][1](old())];
    for (const answer of late ? answers : answers.reverse()) {
      answer();
      await wait();
      expect(says() && (await listed()).length > 0).toBe(false); // never open and in the lists
    }
    expect(await listed()).toEqual([]);
  });

  it("nor one that came, and waits for other reads to be told", async () => {
    push({ type: "interaction", interaction: farBlocked });
    await wait();
    const read = byHand();
    pending = [card, far];
    for (const interaction of [card, far]) push({ type: "interaction", interaction });
    read[0][1](chat("side"));
    await wait();
    for (const interaction of [blocked, card]) push({ type: "interaction", interaction });
    expect(read.map(([sid]) => sid)).toEqual(["side", "far", "side"]);
    read[1][1](chat("far"));
    read[2][1](); // the hub has no row yet: that ends no wait, and neither does the one from before
    await wait();
    expect([(await listed()).sort(), now().questions]).toEqual([[card.id, far.id], undefined]);
    push({ type: "interaction", interaction: card });
    read[3][1](old());
    await wait();
    expect([await listed(), says()]).toEqual([[far.id], true]);
  });

  it("tells what came when the last read that is out is void", async () => {
    push({ type: "interaction", interaction: farBlocked });
    await wait();
    const read = byHand();
    for (const interaction of [card, far]) push({ type: "interaction", interaction });
    read[0][1](chat("side"));
    await wait();
    pending = [card, farBlocked];
    push({ type: "interaction", interaction: farBlocked });
    await wait();
    expect([now().questions, now().bot?.blocked]).toEqual([card.questions, undefined]);
    expect((await listed()).sort()).toEqual([card.id, far.id]);
  });

  it("reads on for the other chats when those that are read are blocked again", async () => {
    const cards = await many(6, 1), read = byHand();
    cards.open();
    expect(read.map(([sid]) => sid)).toEqual(["m0", "m1", "m2", "m3"]);
    for (const n of [0, 1, 2, 3]) push({ type: "interaction", interaction: { ...blocked, id: `ix m${n}`, session_id: `m${n}` } });
    expect(read.slice(4).map(([sid]) => sid)).toEqual(["m4", "m5"]);
  });

  // Ends and new blocks of one folder in any order with the answers for its row, each as the hub had it when it was asked. What the
  // hub said last is what counts: it never has the words of a card in the lists that is blocked, or that a rule hides.
  it("goes by the last end in any order of blocks, ends and late answers, and asks no more than once for each end and copy", async () => {
    const step = () => new Promise((r) => setTimeout(r, 0));
    for (let seed = 1; seed <= 120; seed++) {
      let state = seed * 7919, blockedNow = true, hides = false, early = false, copies = 0;
      const next = (n: number) => (state = (state * 48271) % 2147483647) % n, open: (() => void)[] = [], trace: string[] = [];
      const row = () => (early ? undefined : chat("side", hides || blockedNow ? { hidden_by_directory: true } : {}));
      exact = () => { const now = row(); return new Promise((r) => { open.push(() => r(rowsOf(...(now ? [now] : [])))); }); };
      const say = (interaction: Interaction) => { pending = [interaction]; copies++; push({ type: "interaction", interaction }); };
      const holds = async () => {
        const wordsListed = says() && (await listed()).length > 0;
        if (wordsListed && (blockedNow || hides)) expect.fail(`seed ${seed}: ${trace.join(", ")}`);
      };
      say(blocked);
      while (open.length) { open.shift()!(); await step(); }
      reads = copies = 0;
      for (let i = 0; i < 16; i++) {
        const does = next(5);
        if (does === 0) { blockedNow = true; trace.push("block"); say(blocked); }
        else if (does === 1 && blockedNow) { blockedNow = false; hides = next(2) === 0; early = next(3) === 0; trace.push(`end${hides ? ", hides" : ""}${early ? ", no row yet" : ""}`); say(card); }
        else if (does === 2 && !blockedNow) { early = false; trace.push("copy"); say(card); }
        else if (open.length) { const at = next(open.length); trace.push(`answer ${at}`); open.splice(at, 1)[0](); await step(); }
        await holds();
      }
      expect(reads, trace.join(", ")).toBeLessThanOrEqual(copies);
      early = false;
      say(blockedNow ? blocked : card);
      for (let i = 0; i < 8 && open.length; i++) { open.pop()!(); await step(); await holds(); }
      await step();
      expect([says(), (await listed()).length], `seed ${seed}: ${trace.join(", ")}`).toEqual([!blockedNow, hides && !blockedNow ? 0 : 1]);
      botNews({ chats: [] });
      expect(waits.size).toBe(0);
    }
  });

  it("reads nothing in a block, also when a second read was due", async () => {
    const read = byHand();
    for (const interaction of [card, card, blocked]) push({ type: "interaction", interaction });
    read[0][1](chat("side"));
    await wait();
    expect([read.length, says(), await listed()]).toEqual([1, false, [card.id]]);
  });

  it("shares one read among the copies of a card that come with one end", async () => {
    const read = byHand();
    await lift();
    push({ type: "interaction", interaction: card });
    expect(read).toHaveLength(1);
    read[0][1](chat("side"));
    await wait();
    expect([await listed(), says(), reads, asks]).toEqual([[card.id], true, 1, 1]);
  });

  it("forgets what waited when its card is open or gone, and takes a card that a list lacks for a moment for neither", async () => {
    exact = async () => rowsOf(chat("side"));
    for (let i = 0; i < 20; i++) {
      const ix = { ...card, id: `ix g${i}` } as Interaction;
      push({ type: "interaction", interaction: { ...blocked, id: ix.id } });
      pending = [blocked, ix];
      push({ type: "interaction", interaction: ix });
      await wait();
      if (i % 2) push({ type: "interaction_resolved", id: ix.id });
    }
    botNews({ chats: [] });
    expect(waits.size).toBe(0);
    // no row yet, and an answer without the card
    exact = async () => rowsOf();
    pending = [];
    push({ type: "interaction", interaction: card });
    await refresh();
    botNews({ chats: [] });
    expect(getState().interactions.some((ix) => ix.id === card.id)).toBe(false);
    push({ type: "interaction", interaction: card });
    expect([await listed(), now().questions]).toEqual([expect.arrayContaining([card.id]), undefined]);
    // one that does not come back goes with the changes of the list
    push({ type: "interaction_resolved", id: card.id });
    for (let i = 0; i < 4; i++) { botNews({ chats: [], change: true }); await wait(); }
    expect(waits.size).toBe(0);
  });

  it("waits for three changes of the list at most, and goes by the row it has then", async () => {
    exact = async () => rowsOf();
    await lift();
    await wait();
    for (let left = 3; left > 0; left--) {
      expect([await listed(), says()], `${left} left`).toEqual([[card.id], false]);
      botNews({ chats: [], change: true });
      await wait();
    }
    expect(await listed()).toEqual([]);
    reads = 0;
    push({ type: "interaction", interaction: card });
    botNews({ chats: [], change: true });
    await wait();
    expect([await listed(), reads]).toEqual([[], 0]);
  });

  // what the server said of the chat in the block was that it has no such row: that is no word on a rule that hides either
  it("takes it away without a word also when the block left no row of its chat", async () => {
    exact = async () => rowsOf();
    push({ type: "interaction", interaction: { ...blocked, id: "ix 3", session_id: "far" } });
    await wait();
    const far = { ...card, id: "ix 3", session_id: "far" };
    pending = [blocked, far];
    exact = async () => rowsOf(chat("far", { hidden_by_directory: true }));
    push({ type: "interaction", interaction: far });
    expect(JSON.stringify(getState().interactions)).not.toContain("Which one?");
    await wait();
    expect(await listed()).toEqual([card.id]);
  });

  it("hears no copy of the card from before the block, in an answer that is late", async () => {
    pending = [blocked];
    exact = async () => rowsOf(old());
    botNews({ cards: [card] });
    await wait();
    expect([await listed(), says()]).toEqual([[card.id], false]);
  });

  it("opens at once, and asks for nothing, when a list has the chat already", async () => {
    list = [chat("side")];
    push({ type: "sessions_list" });
    await wait();
    reads = 0;
    push({ type: "interaction", interaction: card });
    expect([await listed(), says(), reads]).toEqual([[card.id], true, 0]);
  });

  it("opens with a list that has the chat", async () => {
    exact = async () => rowsOf();
    await lift();
    await wait();
    botNews({ chats: [chat("side")], change: true });
    await wait();
    expect(says()).toBe(true);
  });

  it("is blocked again when the hub says so meanwhile, and the next end asks again", async () => {
    let answer = () => {};
    exact = () => new Promise((r) => { answer = () => r(rowsOf(old())); });
    await lift();
    pending = [blocked];
    push({ type: "interaction", interaction: blocked });
    answer();
    await wait();
    expect([await listed(), says()]).toEqual([[card.id], false]);
    // and the next end of it waits for the row as the first did
    exact = async () => rowsOf(old());
    for (const end of [1, 2]) {
      pending = [blocked];
      push({ type: "interaction", interaction: blocked });
      expect(await listed()).toEqual([card.id]);
      [pending, reads] = [[card], 0];
      await lift();
      await wait();
      expect([await listed(), reads], `end ${end}`).toEqual([[], 1]);
    }
  });

  it("is gone when it was answered meanwhile, and never past what the owner hid", async () => {
    let answer = () => {};
    exact = () => new Promise((r) => { answer = () => r(rowsOf(chat("side"))); });
    await lift();
    pending = [];
    push({ type: "interaction_resolved", id: card.id });
    answer();
    await wait();
    expect(getState().interactions).toEqual([]);
    exact = async () => rowsOf(chat("side", { hidden_by_directory: true, session_hidden: true }));
    pending = [blocked];
    push({ type: "interaction", interaction: { ...blocked, id: "ix 3" } });
    await wait();
    expect(await listed()).toEqual([]);
  });
});

// The rule that blocks a folder has the last row of its chat say `hidden_by_directory`, when it is read just as the rule is set.
describe("which waiting cards are listed and counted", () => {
  const push = (id: string, sid: string, over: object = {}) => Socket.last.push({ type: "interaction", interaction: { ...card, id, session_id: sid, bot: undefined, ...over } });
  const blocked = { terminal_only: true, answer_in: "orca", bot: { ...bot, blocked: true } };
  const listed = async () => (await import("./sessions")).directoryVisibleCards(getState().interactions).map((ix) => ix.id).sort();
  /** The computer's chats as the hub has them now. */
  const rows = (chats: Record<string, object>, mid = "m1") => Socket.last.push({ type: "sessions", machine_id: mid, sessions: Object.entries(chats).map(([sid, over]) => ({ ...chat(sid, { bot: undefined, ...over }), machine_id: mid })) });

  beforeEach(() => Socket.last.push({ type: "interaction_resolved", id: card.id }));

  it("has five of five when one of them is of a blocked bot, whichever comes first", async () => {
    for (const sid of ["a", "b", "c", "d"]) push(`ix ${sid}`, sid);
    push("ix side", "side", { bot });
    expect(await listed()).toHaveLength(5);
    rows({ side: { bot, hidden_by_directory: true } });
    push("ix side", "side", blocked);
    expect(await listed()).toHaveLength(5);
    rows({ side: { bot, hidden_by_directory: true, last_text: "later" } });
    expect(await listed()).toHaveLength(5);
  });

  it("leaves out what a rule hides, what the owner hid, and the copy of a card", async () => {
    push("ix shown", "a");
    push("ix rule", "b");
    push("ix hidden", "c");
    push("ix copy", "a", { mirror_of: "ix shown" });
    rows({ a: {}, b: { hidden_by_directory: true }, c: { session_hidden: true } });
    expect(await listed()).toEqual(["ix shown"]);
  });

  it("goes by the mark for that chat on its computer alone, never past what the owner hid, and has one of a card and its copy", async () => {
    push("ix side", "side", blocked);
    push("ix copy", "side", { ...blocked, mirror_of: "ix side" });
    push("ix far", "side", { machine_id: "m2" });
    for (const mid of ["m1", "m2"]) rows({ side: { bot, hidden_by_directory: true } }, mid);
    expect(await listed()).toEqual(["ix side"]);
    rows({ side: { bot, hidden_by_directory: true, session_hidden: true } });
    expect(await listed()).toEqual([]);
  });

  it("goes by the row again once the block is over", async () => {
    push("ix side", "side", blocked);
    rows({ side: { bot, hidden_by_directory: true } });
    expect(await listed()).toEqual(["ix side"]);
    push("ix side", "side", { bot }); // a rule that hides is left
    expect(await listed()).toEqual([]);
    rows({ side: { bot } });
    expect(await listed()).toEqual(["ix side"]);
  });
});
