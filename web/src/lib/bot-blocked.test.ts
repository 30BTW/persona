// @vitest-environment jsdom
// What says that a bot is kept to Orca, what does not, and what opens it and its chats again (docs/web/web.md "Bots kept to Orca"). The rows are made here as the hub sends them: a new object for each.
import { afterEach, beforeEach, expect, describe, it, vi } from "vitest";
import type { AgentBot, AgentSession } from "./agents";
import { api, setToken } from "./api";
import type { Session } from "./types";

import { hearBotNews } from "./bot-shut";

type Mod = typeof import("./bot-shut");
let mod: Mod;
let shut: (key: string) => boolean;
const row = (over: Partial<AgentBot> = {}, id = "bot_a:endpoint") => ({ id, title: "Helper", bot: { botId: "b1", machineId: "m1", status: "idle", ...over } }) as AgentSession;
const chat = (sid: string, over: object = {}, mid = "m1", id = "b1") => ({ machine_id: mid, session_id: sid, bot: { id, name: "Helper", ...over } }) as Session;

/** Reads the state as the views do, without one: what the hooks return on the next draw. */
async function load() {
  vi.resetModules();
  const react = { useSyncExternalStore: (_: unknown, now: () => unknown) => now() };
  vi.doMock("react", async (original) => ({ ...(await original<object>()), ...react }));
  mod = await import("./bot-shut");
  await import("./bot-blocked");
  shut = (key) => mod.useBotRowShut(key);
}
beforeEach(async () => {
  localStorage.clear();
  setToken("t1");
  await load();
});
afterEach(() => { vi.doUnmock("react"); });

describe("a bot kept to Orca", () => {
  it("is what its row says, with every chat of it, on its computer only", () => {
    mod.botNews({ chats: [chat("home"), chat("side"), chat("home", {}, "m2"), chat("other", {}, "m1", "b2")] });
    expect(shut("m1/home")).toBe(false);
    mod.botNews({ rows: [row({ blocked: true }), row({ machineId: "m2" }, "bot_b:endpoint")] });
    expect(["bot_a:endpoint", "m1/home", "m1/side"].map(shut)).toEqual([true, true, true]);
    expect(["bot_b:endpoint", "m2/home", "m1/other"].map(shut)).toEqual([false, false, false]);
  });

  it("is not told by anything the row leaves out", () => {
    mod.botNews({ chats: [chat("home")] });
    mod.botNews({ rows: [row({ sessionId: undefined, chatsAvailable: undefined, status: "unavailable", waiting: [{ id: "q1", terminalOnly: true }] })] });
    expect(shut("bot_a:endpoint") || shut("m1/home")).toBe(false);
  });

  it("is told by a chat's row, and by a refusal of one chat for that chat alone", () => {
    mod.botNews({ chats: [chat("home"), chat("side", { blocked: true })] });
    expect(["m1/home", "m1/side"].map(shut)).toEqual([false, true]);
    mod.botNews({ refused: "/sessions/m1/home/items" });
    expect(shut("m1/home")).toBe(true);
    expect(shut("bot_a:endpoint")).toBe(false);
  });

  it("without an id is itself alone, whatever it is called", () => {
    mod.botNews({ chats: [chat("home")] });
    mod.botNews({ rows: [row({ botId: undefined, blocked: true }, "bot_hand:endpoint")] });
    expect(["bot_hand:endpoint", "bot_a:endpoint", "m1/home"].map(shut)).toEqual([true, false, false]);
  });

  it("opens with its row, and a chat of it only with a row of its own after that", () => {
    mod.botNews({ chats: [chat("home"), chat("side"), chat("late")] });
    mod.botNews({ rows: [row({ blocked: true })] });
    mod.botNews({ rows: [row({ sessionId: "home" })] });
    expect(shut("bot_a:endpoint")).toBe(false);
    expect(["m1/home", "m1/side", "m1/late"].map(shut)).toEqual([false, true, true]); // the row names the Home Chat
    expect([mod.shut.get("m1/side"), mod.bots.has("m1/b1")]).toEqual(["m1/b1", false]); // it only waits for its row
    mod.botNews({ chats: [chat("side")] });
    expect(["m1/side", "m1/late"].map(shut)).toEqual([false, true]);
    // refused in between: it waits for the next list
    mod.botNews({ refused: "/sessions/m1/side/items" });
    expect(shut("m1/side")).toBe(true);
  });

  it("opens a chat with the bot when the list had the chat back first", () => {
    mod.botNews({ chats: [chat("side")] });
    mod.botNews({ rows: [row({ blocked: true })] });
    mod.botNews({ chats: [chat("side")] });
    expect(shut("m1/side")).toBe(true); // its bot's row still has the mark
    mod.botNews({ rows: [row()] });
    expect(shut("m1/side")).toBe(false);
  });

  it("hears a row once: a list that hands out an old one again opens nothing", () => {
    const before = row();
    mod.botNews({ rows: [before] });
    mod.botNews({ rows: [row({ blocked: true })] });
    mod.botNews({ rows: [before] }); // the whole list, not read again yet
    expect(shut("bot_a:endpoint")).toBe(true);
  });

  it("stays over a reload with nothing to read, and goes with the sign-in", async () => {
    mod.botNews({ chats: [chat("home")] });
    mod.botNews({ rows: [row({ blocked: true })] });
    await load();
    expect(["bot_a:endpoint", "m1/home"].map(shut)).toEqual([true, true]);
    mod.botNews({ rows: [row({ sessionId: "home" })] });
    await load();
    expect(["bot_a:endpoint", "m1/home"].map(shut)).toEqual([false, false]);
    mod.botNews({ refused: "/sessions/m1/home/items" });
    localStorage.setItem("persona.token", "someone else");
    await load();
    expect(shut("m1/home")).toBe(false);
  });
});

describe("a refused request", () => {
  const answer = (status: number, body: object) => vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })));
  const REFUSED = { error: "This Bot is handled in Orca only.", code: "bot_blocked", retryable: false, delivered: "none" };
  afterEach(() => vi.unstubAllGlobals());

  it("is told with the path it was for, and by its code alone", async () => {
    const heard: string[] = [];
    hearBotNews((news) => { if ("refused" in news) heard.push(news.refused); });
    answer(403, REFUSED);
    await expect(api("/sessions/m1/home/items?turns=2")).rejects.toMatchObject({ code: "bot_blocked" });
    answer(403, { error: "forbidden", code: "forbidden" });
    await expect(api("/sessions/m1/side/items")).rejects.toMatchObject({ code: "forbidden" });
    answer(404, { error: "no such session", code: "session_gone" });
    await expect(api("/sessions/m1/side/items")).rejects.toBeTruthy();
    expect(heard).toEqual(["/sessions/m1/home/items?turns=2"]);
  });

  it("says nothing to the account that is signed in by the time it comes", async () => {
    const heard: string[] = [];
    hearBotNews((news) => { if ("refused" in news) heard.push(news.refused); });
    let done = (_: Response) => {};
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((r) => { done = r; })));
    const late = api("/sessions/m1/home/messages", { method: "POST", json: {} }).catch((e: { code?: string }) => e.code);
    setToken("t2");
    done(new Response(JSON.stringify(REFUSED), { status: 403, headers: { "Content-Type": "application/json" } }));
    expect(await late).toBe("bot_blocked");
    expect(heard).toEqual([]);
  });
});
