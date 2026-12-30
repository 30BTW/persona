// @vitest-environment jsdom
// A bot's chats over the real REST client (#50239): whose answers count, and that one press makes at most one chat
// whatever becomes of the request.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import { setToken } from "./api";
import type { AgentSession } from "./agents";
import type * as BotChats from "./bot-chats";
import cases from "../../../spec/fixtures/agent-bots/chats.json";

const answer = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const row = (bot: Partial<NonNullable<AgentSession["bot"]>> = {}, id = "bot_orca-1:endpoint"): AgentSession => ({
  id, source: "bot_orca-1", sessionKey: "endpoint", provider: "bot", title: "Helper", canSend: true, unreadCount: 0, rankTimeMs: 1,
  bot: { botId: "b-1", machineId: "m1", sessionId: "home1", status: "idle", chatsAvailable: true, ...bot },
});
const made = { machineId: "m1", botId: "b-1", chatId: "c9", sessionId: "s9" };
let lib: typeof BotChats;
let sent: { url: string; body?: Record<string, string> }[];
let respond: (n: number) => Response | Promise<Response>;

/** The page again after a reload: the module's memory is gone, the browser's storage is not. */
const reload = async () => {
  vi.resetModules();
  await (await import("../i18n")).initI18n("en");
  lib = await import("./bot-chats");
};
const ids = () => sent.map((x) => x.body?.clientId);

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken("example-token");
  sent = [];
  respond = () => answer(made);
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    sent.push({ url: new URL(url, "https://example.invalid").pathname, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    return respond(sent.length);
  });
  await reload();
});
afterEach(() => vi.unstubAllGlobals());

describe("which bot a request is for", () => {
  it("asks only for a bot whose row says its chats can be listed", () => {
    expect(lib.botChatTarget(row())).toEqual({ rowId: "bot_orca-1:endpoint", machineId: "m1", botId: "b-1" });
    for (const old of [{ chatsAvailable: undefined }, { chatsAvailable: false }, { botId: undefined }, { machineId: "" }]) expect(lib.botChatTarget(row(old))).toBeUndefined();
    expect(lib.botChatTarget(undefined)).toBeUndefined();
  });

  it.each(cases)("reads what the hub answers: $name", async ({ response }) => {
    respond = () => answer(response);
    expect(await lib.fetchBotChats({ rowId: "r", machineId: response.machineId, botId: response.botId })).toEqual(response);
  });

  it("refuses a list for another bot or computer, and keeps the hub's order in each group", async () => {
    const target = lib.botChatTarget(row())!;
    for (const wrong of [{ machineId: "m2", botId: "b-1" }, { machineId: "m1", botId: "b-2" }, {}]) {
      respond = () => answer({ ...wrong, canCreate: true, chats: [] });
      await expect(lib.fetchBotChats(target)).rejects.toBeInstanceOf(lib.BotChatMismatch);
    }
    const chats = [{ chatId: "h", home: true, sessionId: "home1" }, { chatId: "b", lastActiveMs: 1 }, { chatId: "a", lastActiveMs: 9 }, { chatId: "r", automatic: true }, { chatId: "x", automatic: true, closed: true }, { chatId: "a" }, { title: "no id" }];
    respond = () => answer({ machineId: "m1", botId: "b-1", chats });
    const list = await lib.fetchBotChats(target);
    expect(sent.at(-1)!.url).toBe("/api/v1/agents/sessions/bot_orca-1%3Aendpoint/chats");
    expect(list.canCreate).toBe(false); // only when the hub says so
    const groups = lib.groupBotChats(list.chats);
    expect([groups.home?.chatId, groups.open.map((c) => c.chatId), groups.automatic.map((c) => c.chatId), groups.closed.map((c) => c.chatId)]).toEqual(["h", ["b", "a"], ["r"], ["x"]]);
  });

  it("opens a closed chat once at a time, and only the one that was asked for", async () => {
    const target = lib.botChatTarget(row())!;
    respond = () => answer({ ...made, chatId: "c4" });
    const [a, b] = await Promise.all([lib.openBotChat(target, "c4"), lib.openBotChat(target, "c4")]);
    expect([a, b]).toEqual([{ ...made, chatId: "c4" }, { ...made, chatId: "c4" }]);
    expect(sent).toEqual([{ url: "/api/v1/agents/sessions/bot_orca-1%3Aendpoint/chats/open", body: { machineId: "m1", botId: "b-1", chatId: "c4" } }]);
    await expect(lib.openBotChat(target, "c5")).rejects.toBeInstanceOf(lib.BotChatMismatch);
  });
});

describe("starting a chat", () => {
  it("sends one request for a double press, and a new id once the first is confirmed", async () => {
    const target = lib.botChatTarget(row())!;
    const [a, b] = await Promise.all([lib.createBotChat(target), lib.createBotChat(target)]);
    expect([a, b, sent.length, lib.unconfirmedBotChat(target)]).toEqual([made, made, 1, false]);
    expect(sent[0].body).toEqual({ machineId: "m1", botId: "b-1", clientId: expect.stringMatching(/^[0-9a-f-]{36}$/) });
    await lib.createBotChat(target);
    expect(new Set(ids()).size).toBe(2);
  });

  it.each([
    ["a lost answer", () => Promise.reject(new TypeError("Failed to fetch"))],
    ["a computer that did not answer", () => answer({ error: "unavailable", code: "bot_chat_unavailable" }, 502)],
    ["the hub's own failure", () => answer({ error: "x", code: "internal" }, 500)],
    ["a gateway's page in front of the hub", () => new Response("<h1>Not found</h1>", { status: 404 })],
    ["an answer for another bot", () => answer({ ...made, botId: "b-2" })],
  ])("asks for the same chat again after %s, also after a reload", async (_, fail) => {
    const target = lib.botChatTarget(row())!;
    respond = fail;
    await expect(lib.createBotChat(target)).rejects.toBeTruthy();
    expect(lib.unconfirmedBotChat(target)).toBe(true);
    await reload();
    expect(lib.unconfirmedBotChat(target)).toBe(true);
    await expect(lib.createBotChat(target)).rejects.toBeTruthy();
    respond = () => answer(made);
    // words sent to the chat meanwhile change nothing: the id is still the first press's
    expect(await lib.createBotChat(target)).toEqual(made);
    expect(new Set(ids()).size).toBe(1);
    expect([sent.length, lib.unconfirmedBotChat(target)]).toEqual([3, false]);
  });

  it.each([
    ["400", { error: "bad", code: "bad_request" }, 400],
    ["a device that may not", { error: "no", code: "forbidden" }, 403],
    ["a computer that cannot", { error: "no", code: "bot_chat_unsupported" }, 404],
    ["an id the hub knows for another bot", { error: "conflict", code: "bot_chat_conflict" }, 409],
    ["an outcome the hub cannot tell", { error: "unresolved", code: "bot_chat_unresolved" }, 409],
  ])("lets go of the id after %s, and starts nothing by itself", async (_, body, status) => {
    const target = lib.botChatTarget(row())!;
    respond = () => answer(body, status);
    const failed = await lib.createBotChat(target).catch((e: unknown) => e);
    expect(lib.unresolvedBotChat(failed)).toBe((body as { code: string }).code === "bot_chat_unresolved");
    expect([sent.length, lib.unconfirmedBotChat(target)]).toEqual([1, false]);
    respond = () => answer(made);
    await lib.createBotChat(target);
    expect(new Set(ids()).size).toBe(2);
  });

  // its computer went offline, or this device lost its access, after a first try that nobody answered: the chat may be there
  it.each([
    ["400", { error: "bad", code: "bad_request" }, 400],
    ["a device that may not now", { error: "no", code: "forbidden" }, 403],
    ["a computer that cannot now", { error: "no", code: "bot_chat_unsupported" }, 404],
  ])("keeps an unanswered request's id through %s, and asks again only when told to", async (_, body, status) => {
    const target = lib.botChatTarget(row())!, other = lib.botChatTarget(row({ machineId: "m2" }))!;
    respond = () => Promise.reject(new TypeError("Failed to fetch"));
    await lib.createBotChat(target).catch(() => {});
    respond = () => answer(body, status);
    await expect(lib.createBotChat(target)).rejects.toMatchObject({ status });
    expect([sent.length, lib.unconfirmedBotChat(target), lib.unconfirmedBotChat(other)]).toEqual([2, true, false]);
    await reload();
    await expect(lib.createBotChat(target)).rejects.toMatchObject({ status }); // still refused: still the same request
    respond = () => answer(made);
    expect(await lib.createBotChat(target)).toEqual(made);
    expect([sent.length, new Set(ids()).size, lib.unconfirmedBotChat(target)]).toEqual([4, 1, false]);
  });

  it("ends an unanswered request when the hub cannot tell what became of it", async () => {
    const target = lib.botChatTarget(row())!;
    respond = () => answer({ error: "x", code: "bot_chat_unavailable" }, 502);
    await lib.createBotChat(target).catch(() => {});
    respond = () => answer({ error: "unresolved", code: "bot_chat_unresolved" }, 409);
    expect(lib.unresolvedBotChat(await lib.createBotChat(target).catch((e: unknown) => e))).toBe(true);
    expect([sent.length, new Set(ids()).size, lib.unconfirmedBotChat(target)]).toEqual([2, 1, false]);
  });

  it("waits for the hub's own answer, then gives up with the id kept", async () => {
    vi.useFakeTimers();
    try {
      const target = lib.botChatTarget(row())!;
      vi.stubGlobal("fetch", (url: string, init?: RequestInit) => {
        sent.push({ url, body: JSON.parse(String(init!.body)) });
        return new Promise((_, no) => init!.signal!.addEventListener("abort", () => no(new DOMException("aborted", "AbortError"))));
      });
      let ended: unknown;
      void lib.createBotChat(target).catch((e: unknown) => { ended = e; });
      await vi.advanceTimersByTimeAsync(50_000); // the longest the hub takes
      expect(ended).toBeUndefined();
      await vi.advanceTimersByTimeAsync(10_000);
      expect(ended).toBeInstanceOf(Error);
      expect(lib.unconfirmedBotChat(target)).toBe(true);
      void lib.createBotChat(target).catch(() => {});
      await vi.advanceTimersByTimeAsync(0);
      expect(new Set(ids()).size).toBe(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps each bot's unconfirmed chat its own, on each computer", async () => {
    const one = lib.botChatTarget(row())!, two = lib.botChatTarget(row({ machineId: "m2" }))!;
    respond = () => answer({ error: "x" }, 502);
    await lib.createBotChat(one).catch(() => {});
    expect([lib.unconfirmedBotChat(one), lib.unconfirmedBotChat(two)]).toEqual([true, false]);
    await lib.createBotChat(two).catch(() => {});
    expect(new Set(ids()).size).toBe(2);
  });

  it("opens nothing for an answer that comes after another sign-in", async () => {
    const target = lib.botChatTarget(row())!;
    let release!: (r: Response) => void;
    respond = () => new Promise((r) => { release = r; });
    const late = lib.createBotChat(target);
    const refused = expect(late).rejects.toBeTruthy();
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    (await import("./api")).setToken("another-token");
    release(answer(made));
    await refused;
  });
});
