// @vitest-environment jsdom
import { beforeAll, describe, expect, it } from "vitest";
import { initI18n, t } from "../i18n";
import type { AgentSession, BotWaiting } from "./agents";
import { agentRoute, agentRowOpen, noRoute } from "./agent-bot";
import { askedIn, botRowOf, hasTwin, personalLines } from "./bot-rows";

const row = (bot: Partial<NonNullable<AgentSession["bot"]>> = {}, id = "bot_orca-1:endpoint", title = "Helper"): AgentSession => ({
  id, source: "bot_orca-1", sessionKey: "endpoint", provider: "bot", title, canSend: true, unreadCount: 0, rankTimeMs: 1,
  bot: { botId: "b-1", machineId: "m1", sessionId: "home1", status: "idle", ...bot },
});

beforeAll(() => initI18n("en"));

describe("a bot's lines and chats (#50239)", () => {
  it("gives each waiting question a line and a way to the chat that asked, and never the Home Chat for a missing one", () => {
    const waiting: BotWaiting[] = [{ id: "a", sessionId: "side", chatTitle: "Paint" }, { id: "b", sessionId: "home1" }, { id: "c", chatTitle: "Paint", closed: true }, { id: "d", sessionId: "x", closed: true, terminalOnly: true }];
    const s = row({ waiting });
    const lines = personalLines(s);
    expect(lines.map((l) => [l.id, l.question?.id])).toEqual([[s.id, undefined], ...waiting.map((w) => [`${s.id}?${w.id}`, w.id])]);
    expect(personalLines(s)).toBe(lines); // the same lines for the same row
    expect(personalLines({ ...s, bot: undefined })).toHaveLength(1);
    expect(lines.map((l) => (noRoute(l) ? undefined : agentRoute(l)))).toEqual([
      { name: "session", mid: "m1", sid: "home1" }, ...["side", "home1", undefined, "x"].map((sid) => sid && { name: "session", mid: "m1", sid, view: "chat" }),
    ]);
    // the open chat is marked once: the Home Chat by the bot's own row
    expect(["s:m1/home1", "s:m1/side"].map((key) => lines.map((l) => agentRowOpen(l, key)))).toEqual([[true, false, false, false, false], [false, true, false, false, false]]);
    expect(waiting.map((w) => askedIn(s.bot!, w))).toEqual([
      t("bot-chats.asked_in", { chat: "Paint" }), t("bot-chats.asked_in_home"),
      `${t("bot-chats.asked_in_closed", { chat: "Paint" })} · ${t("bot-chats.open_in_app", { app: "Orca" })}`, `${t("bot-chats.asked_in_closed_untitled")} · ${t("bot-chats.answer_in_app", { app: "Orca" })}`,
    ]);
  });

  it("tells bots of one name apart only across computers", () => {
    const rows = [row({}, "1", "Helper"), row({ machineId: "m2" }, "2", " helper"), row({}, "3", "Alone"), row({}, "4", "Same place"), row({}, "5", "Same place"), { ...row({}, "6", "Alone"), bot: undefined }];
    expect(rows.map((r) => hasTwin(rows, r))).toEqual([true, true, false, false, false, false]);
  });

  it("finds the bot of a chat by the bot's id on that computer, and by an unshared name on an older hub", () => {
    const chat = { machine_id: "m1", session_id: "side1", bot: { id: "b-1", name: "Helper", home: false } };
    const there = row({ machineId: "m2" }, "elsewhere"), here = row();
    expect(botRowOf([there, here], chat)).toBe(here);
    expect(botRowOf([there], chat)).toBeUndefined();
    const old = row({ botId: undefined }, "old");
    expect(botRowOf([old], chat)).toBe(old);
    expect(botRowOf([old, row({ botId: undefined }, "twin")], chat)).toBeUndefined();
    expect(botRowOf([old], { ...chat, bot: undefined })).toBeUndefined();
  });
});
