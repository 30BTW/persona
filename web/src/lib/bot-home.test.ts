// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest";
import type { AgentBot, AgentSession } from "./agents";
import { answerHome, newBotHome, noteBotHome, resetBotHomesForTests } from "./bot-home";

const chat = (sid: string, home: boolean, id = "b-1") => ({ machine_id: "m1", session_id: sid, bot: { id, name: "Helper", home } });
const row = (sessionId?: string, botId: string | undefined = "b-1"): Pick<AgentSession, "id" | "title" | "bot"> => ({ id: "r", title: "Helper", bot: { botId, machineId: "m1", sessionId, status: "idle" } });

describe("a bot's former Home Chat (#50239)", () => {
  beforeEach(() => { sessionStorage.clear(); resetBotHomesForTests(); });

  it("names the new one only for a chat this tab showed as the Home Chat", () => {
    expect(newBotHome(chat("old", false), [row("new")], [])).toBeUndefined(); // a side chat, for all this page knows
    noteBotHome(chat("old", true));
    expect(newBotHome(chat("old", true), [row("new")], [])).toBeUndefined(); // still the Home Chat: the row is behind
    expect(newBotHome(chat("old", false), [row("new")], [])).toBe("new");
    expect(newBotHome(chat("old", false), [row(undefined)], [])).toBeUndefined(); // between two Home Chats
    expect(newBotHome(chat("old", false), [row("old")], [])).toBeUndefined();
    resetBotHomesForTests(); // a reload keeps what the tab saw
    expect(newBotHome(chat("old", false), [row("new")], [])).toBe("new");
  });

  it("goes by the computer's own chats first, and never by another bot's or computer's", () => {
    noteBotHome(chat("old", true));
    expect(newBotHome(chat("old", false), [row("stale")], [chat("other", true, "b-2"), { ...chat("far", true), machine_id: "m2" }, chat("new", true)])).toBe("new");
    expect(newBotHome(chat("old", false), [row("new", "b-2")], [chat("other", true, "b-2")])).toBeUndefined();
  });

  it("works from an older hub's row, which has no bot id", () => {
    noteBotHome(chat("old", true));
    expect(newBotHome(chat("old", false), [row("new", undefined)], [])).toBe("new");
  });
});

describe("where the answer to a question of a closed chat goes (#50239)", () => {
  const closed = { ...chat("old", false), status: "offline" };
  const orca = (version?: string) => ({ engines: [{ id: "orca", name: "Orca", available: true, version }] });
  const bots = (over: Partial<AgentBot> = {}) => [{ ...row("home"), bot: { ...row("home").bot!, status: "needs_you", ...over } }];
  const waiting = (closed: boolean) => ({ waiting: [{ id: "q", sessionId: "old", closed }] });

  it("is the bot's Home Chat, whatever the bot's row and the fold say of the chat", () => {
    expect(answerHome(closed, bots(), orca("1.4.327"))).toBe("home");
    expect(answerHome(closed, bots(waiting(true)), orca("1.4.272"))).toBe("home");
    expect(answerHome(closed, bots(waiting(false)), orca("1.10.0"))).toBe("home"); // the bot's row is behind
    expect(answerHome({ ...closed, folded_under: "home", folded_as: "side" } as typeof closed, bots(), orca("1.4.327"))).toBe("home");
  });

  it.each([
    ["the chat is open, though the bot's row still calls it closed", { ...closed, status: "done" }, bots(waiting(true)), orca("1.4.327")],
    ["the chat is open and still folded", { ...closed, status: "idle", folded_under: "home", folded_as: "side" } as typeof closed, bots(waiting(true)), orca("1.4.327")],
    ["the row has no status", { ...closed, status: undefined as unknown as string }, bots(waiting(true)), orca("1.4.327")],
    ["it is the Home Chat itself", { ...closed, ...chat("old", true) }, bots(), orca("1.4.327")],
    ["no list has the new Home Chat yet", closed, bots({ sessionId: undefined }), orca("1.4.327")],
    ["the bot's row still names this chat its Home Chat", closed, bots({ sessionId: "old" }), orca("1.4.327")],
    ["the bot is another's, on another computer", closed, [{ ...bots()[0], bot: { ...bots()[0].bot, machineId: "m2" } }], orca("1.4.327")],
    ["the computer is out of reach", closed, bots({ status: "unavailable" }), orca("1.4.327")],
    ["an older Orca decides itself", closed, bots(), orca("1.4.271")],
    ["the Orca is not known", closed, bots(), orca()],
  ])("is not said when %s", (_, s, rows, machine) => {
    expect(answerHome(s, rows, machine)).toBeUndefined();
  });
});
