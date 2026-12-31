// @vitest-environment jsdom
// What says that a bot is kept to Orca, what does not, and what opens it and its chats again (docs/web/web.md "Bots kept to Orca"). The rows are made here as the hub sends them: a new object for each.
import { afterEach, beforeEach, expect, describe, it, vi } from "vitest";
import type { AgentBot, AgentSession } from "./agents";
import { api, setToken } from "./api";
import type { Interaction, Session } from "./types";

import { hearBotNews } from "./bot-shut";

type Mod = typeof import("./bot-shut");
let mod: Mod;
let shut: (key: string) => boolean;
const row = (over: Partial<AgentBot> = {}, id = "bot_a:endpoint") => ({ id, title: "Helper", bot: { botId: "b1", machineId: "m1", status: "idle", ...over } }) as AgentSession;
const chat = (sid: string, over: object = {}, mid = "m1", id = "b1") => ({ machine_id: mid, session_id: sid, bot: { id, name: "Helper", ...over } }) as Session;

/** A page of its own, and what its views read (useBotRowShut, useBotChatShut). */
async function load() {
  vi.resetModules();
  mod = await import("./bot-shut");
  await import("./bot-blocked");
  shut = (key) => mod.shut.has(key);
}
beforeEach(async () => {
  localStorage.clear();
  setToken("t1");
  await load();
});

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

// docs/web/web.md "Bots kept to Orca": one that is about a chat never speaks for its bot, nor the other way round.
describe("what each word is about", () => {
  const card = (sid: string, over: object = {}) => ({ id: `i-${sid}`, machine_id: "m1", session_id: sid, bot: { id: "b1", name: "Helper", blocked: true }, ...over }) as Interaction;
  const all = ["bot_a:endpoint", "m1/home", "m1/side"];

  it("a card and a refusal are about their own chat, and a row of the bot without the mark opens neither", () => {
    mod.botNews({ chats: [chat("home"), chat("side")] });
    mod.botNews({ rows: [row({ sessionId: "home" })] });
    mod.botNews({ cards: [card("side")] });
    expect(all.map(shut)).toEqual([false, false, true]);
    mod.botNews({ rows: [row({ sessionId: "home" })] });
    expect(all.map(shut)).toEqual([false, false, true]);
    mod.botNews({ refused: "/sessions/m1/home/items" });
    mod.botNews({ rows: [row({ sessionId: "home" })] }); // it names the chat, and no list has it
    expect(all.map(shut)).toEqual([false, true, true]);
    mod.botNews({ chats: [chat("home")] });
    expect(all.map(shut)).toEqual([false, false, true]);
  });

  it("a chat that is closed by itself stays so when its bot is blocked and opened, in any order", () => {
    for (const first of ["bot", "chat"]) {
      mod.botNews({ chats: [chat("home"), chat("side")] });
      const bot = () => mod.botNews({ rows: [row({ blocked: true })] }), own = () => mod.botNews({ refused: "/sessions/m1/side/items" });
      if (first === "bot") { bot(); own(); } else { own(); bot(); }
      expect(all.map(shut)).toEqual([true, true, true]);
      mod.botNews({ rows: [row({ sessionId: "home" })] });
      expect(all.map(shut)).toEqual([false, false, true]);
      mod.botNews({ chats: [chat("side")] });
      expect(shut("m1/side")).toBe(false);
    }
  });

  it("a list that has the chat ends what closed that chat, not what closed its bot", () => {
    mod.botNews({ chats: [chat("home"), chat("side")] });
    mod.botNews({ cards: [card("side")] });
    mod.botNews({ rows: [row({ blocked: true })] });
    mod.botNews({ chats: [chat("side")] });
    expect(all.map(shut)).toEqual([true, true, true]);
    mod.botNews({ rows: [row()] });
    expect(all.map(shut)).toEqual([false, true, false]); // home waits for a list that has it
  });

  it("a row with the mark and no bot's id is about itself, also after it named the bot, and the bot's own row does not open it", () => {
    mod.botNews({ chats: [chat("home"), chat("side")] });
    mod.botNews({ rows: [row({ blocked: true }), row({ blocked: true }, "bot_hand:endpoint")] });
    // the bot's folder is open again, the folder of the chat that is registered by hand is not
    mod.botNews({ rows: [row({ botId: undefined, blocked: true }, "bot_hand:endpoint"), row({ sessionId: "home" })] });
    expect(["bot_a:endpoint", "bot_hand:endpoint", "m1/home"].map(shut)).toEqual([false, true, false]);
    mod.botNews({ rows: [{ id: "bot_hand:endpoint", title: "My helper" } as AgentSession] });
    expect(shut("bot_hand:endpoint")).toBe(false);
  });

  it("keeps the two apart over a reload", async () => {
    mod.botNews({ chats: [chat("home"), chat("side")] });
    mod.botNews({ refused: "/sessions/m1/side/items" });
    mod.botNews({ rows: [row({ blocked: true })] });
    await load();
    mod.botNews({ rows: [row({ sessionId: "side" })] });
    expect(all.map(shut)).toEqual([false, true, true]);
    expect([...mod.again].sort()).toEqual(["m1/home", "m1/side"]); // each is asked for once
  });
});

describe("a row registered by hand", () => {
  // while nothing is blocked it says nothing of its bot
  const plain = (id = "bot_hand:endpoint") => ({ id, title: "My helper" }) as AgentSession;

  it("closes the bot's chat and opens it without a word on the bot, by its id", () => {
    mod.botNews({ chats: [chat("home"), chat("home", {}, "m2")] });
    mod.botNews({ rows: [plain()] });
    mod.botNews({ rows: [row({ blocked: true }, "bot_hand:endpoint")] });
    expect(["bot_hand:endpoint", "m1/home", "m2/home"].map(shut)).toEqual([true, true, false]);
    mod.botNews({ rows: [plain("bot_other:endpoint")] });
    mod.botNews({ chats: [chat("home")] }); // the list is ahead of the row
    expect(["bot_hand:endpoint", "m1/home"].map(shut)).toEqual([true, true]);
    mod.botNews({ rows: [plain()] });
    expect(["bot_hand:endpoint", "m1/home"].map(shut)).toEqual([false, false]);
  });

  it("keeps the chat closed until the chat has a row of its own again", () => {
    mod.botNews({ chats: [chat("home")] });
    mod.botNews({ rows: [row({ blocked: true }, "bot_hand:endpoint")] });
    mod.botNews({ rows: [plain()] });
    expect(["bot_hand:endpoint", "m1/home"].map(shut)).toEqual([false, true]);
    mod.botNews({ chats: [chat("home")] });
    expect(shut("m1/home")).toBe(false);
  });

  it("is told of a restarted server without the bot's id first, and is known by its id over a reload", async () => {
    mod.botNews({ chats: [chat("home")] });
    mod.botNews({ rows: [row({ botId: undefined, blocked: true }, "bot_hand:endpoint")] });
    expect(["bot_hand:endpoint", "m1/home"].map(shut)).toEqual([true, false]); // whose it is, nobody knows
    mod.botNews({ rows: [row({ blocked: true }, "bot_hand:endpoint")] });
    expect(shut("m1/home")).toBe(true);
    mod.botNews({ rows: [row({ botId: undefined, blocked: true }, "bot_hand:endpoint")] });
    await load();
    expect(["bot_hand:endpoint", "m1/home"].map(shut)).toEqual([true, true]);
    mod.botNews({ rows: [plain()] });
    mod.botNews({ chats: [chat("home")] });
    expect(["bot_hand:endpoint", "m1/home"].map(shut)).toEqual([false, false]);
  });

  it("is opened by no old copy that a list hands out again", () => {
    const old = plain();
    mod.botNews({ chats: [chat("home")] });
    mod.botNews({ rows: [old] });
    mod.botNews({ rows: [row({ blocked: true }, "bot_hand:endpoint")] });
    mod.botNews({ rows: [old] });
    expect(["bot_hand:endpoint", "m1/home"].map(shut)).toEqual([true, true]);
  });
});

describe("a list that starts anew", () => {
  const json = (body: object, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  const plain = { id: "bot_a:endpoint", title: "My helper" };
  afterEach(() => vi.unstubAllGlobals());

  /** Its first page has one other bot, and the changes since then have run out. `rows` answers a row that is read by its id. */
  async function list(rows: (id: string) => Response | Promise<Response>) {
    const asked: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      const { pathname, searchParams } = new URL(url, "http://hub"), id = decodeURIComponent(pathname.split("/agents/sessions/")[1] ?? "");
      if (id) { asked.push(id); return Promise.race([rows(id), new Promise<never>((_, no) => init?.signal?.addEventListener("abort", () => no(new DOMException("", "AbortError"))))]); }
      if (searchParams.has("since")) return json({ code: "revision_expired", error: "expired" }, 409);
      return json({ sessions: [row({ botId: "b2" }, "bot_b:endpoint")], remove: [], added: [], has_more: false, total: 9, revision: "r1", machine: {}, project: {}, state: {}, group: {} });
    }));
    const { changedListeners, personalSessions } = await import("./agents"), { listenSession } = await import("./store");
    return { asked, listen: (sid: string) => listenSession("m1", sid, {}), name: (...ids: string[]) => changedListeners.forEach((l) => l(ids)), load: async () => { await personalSessions.load(); await new Promise((r) => setTimeout(r, 20)); } };
  }

  it("has a named row that it lacks read by its id, for a bot with a chat open here", async () => {
    const l = await list((id) => json({ session: row({ blocked: true }, id) }));
    mod.botNews({ chats: [chat("home"), chat("other", {}, "m1", "b2")], });
    mod.botNews({ rows: [row({ botId: "b3" }, "bot_c:endpoint")] });
    await l.load();
    l.name("bot_a:endpoint");
    await l.load();
    expect(l.asked).toEqual([]); // no chat of a bot is open: the next request says it
    l.listen("home");
    l.name("bot_a:endpoint", "bot_b:endpoint", "bot_c:endpoint");
    await l.load();
    expect(l.asked).toEqual(["bot_a:endpoint"]); // not the listed one, nor one of a bot that is not open
    expect(["m1/home", "m1/other"].map(shut)).toEqual([true, false]);
  });

  it("takes nothing but the mark for a block, and nothing but the row for its end", async () => {
    let answer: () => Response = () => json({ session: plain });
    const l = await list(() => answer());
    mod.botNews({ chats: [chat("home")] });
    l.listen("home");
    await l.load();
    const read = async (next: typeof answer) => { answer = next; l.name("bot_a:endpoint"); await l.load(); return [shut("bot_a:endpoint"), shut("m1/home")]; };
    const nothing = [() => json({ code: "not_found" }, 404), () => json({ code: "node_unreachable" }, 502), () => json({ session: row({ botId: undefined, blocked: true, machineId: "m1" }, "bot_z:endpoint") })];
    for (const next of [...nothing, () => json({ session: plain }), () => json({ session: row({ status: "unavailable" }) }), () => json({ session: row({ blocked: true, machineId: "m2" }) })]) expect((await read(next))[1]).toBe(false);
    mod.botNews({ rows: [row({ blocked: true })] });
    for (const next of [...nothing, () => json({ session: row({ botId: undefined, blocked: true }) })]) expect(await read(next)).toEqual([true, true]);
    expect(await read(() => json({ session: plain }))).toEqual([false, true]);
    expect(l.asked.length).toBe(11);
  });

  it("asks again for what was blocked before a reload, and hears no answer that is older than the row", async () => {
    mod.botNews({ chats: [chat("home")] });
    mod.botNews({ rows: [row({ blocked: true })] });
    await load();
    let done = (_: Response) => {};
    const l = await list(() => new Promise<Response>((r) => { done = r; }));
    await l.load();
    expect(l.asked).toEqual(["bot_a:endpoint"]);
    mod.botNews({ rows: [row({ blocked: true })] });
    done(json({ session: plain })); // from before
    await new Promise((r) => setTimeout(r, 20));
    expect(["bot_a:endpoint", "m1/home"].map(shut)).toEqual([true, true]);
  });

  it("has it read for an open chat that nobody knows the bot of yet, as after a reload, and closes that chat once its own row says it", async () => {
    const l = await list((id) => json({ session: row({ blocked: true }, id) }));
    await l.load();
    const { applyCompleteSessions } = await import("./store");
    applyCompleteSessions([{ machine_id: "m1", session_id: "plain", title: "No bot's", cwd: "/w" } as Session]);
    l.listen("plain");
    l.name("bot_a:endpoint");
    await l.load();
    expect(l.asked).toEqual([]); // the open chat is no bot's, as its row says
    l.listen("home");
    l.name("bot_a:endpoint");
    await l.load();
    expect(l.asked).toEqual(["bot_a:endpoint"]);
    expect(shut("m1/home")).toBe(false); // whose chat it is, nobody has said
    mod.botNews({ chats: [chat("home"), chat("home", {}, "m2")] });
    expect(["m1/home", "m2/home", "m1/plain"].map(shut)).toEqual([true, false, false]);
  });

  it("forgets what was named once the whole list was read, not when that failed", async () => {
    const l = await list((id) => json({ session: row({}, id) })), { refreshAgentSessions } = await import("./agents");
    mod.botNews({ chats: [chat("home")] });
    l.listen("home");
    const paged = globalThis.fetch;
    let status = 502;
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => (/\/agents\/sessions$/.test(new URL(url, "http://hub").pathname) && !url.includes("limit=") ? json({ sessions: [], error: "away" }, status) : paged(url, init))));
    l.name("bot_a:endpoint");
    await refreshAgentSessions(false);
    status = 200;
    l.name("bot_b:endpoint", "bot_c:endpoint");
    await refreshAgentSessions(false); // an older hub: every row at once
    vi.stubGlobal("fetch", paged);
    await l.load(); // the same hub, with pages now
    expect(l.asked).toEqual([]);
    l.name("bot_a:endpoint");
    vi.stubGlobal("fetch", vi.fn(async () => json({ error: "away" }, 502)));
    await refreshAgentSessions(false);
    vi.stubGlobal("fetch", paged);
    await l.load();
    expect(l.asked).toEqual(["bot_a:endpoint"]); // that read told nothing
  });
});
