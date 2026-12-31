// What a bot's row says (#41197), and which chat of a bot a row, a question or a page is about (#50239). It is the hub's
// own answer (lib/agents.ts AgentBot) put into words: no state and no count is worked out here. Off the first screen;
// lib/agent-bot.ts has what that needs. lib/bot-chats.ts lists and starts the chats.
import { t } from "../i18n";
import type { AgentBot, AgentSession, BotWaiting } from "./agents";
import { bots, useShut } from "./bot-shut";
import { engineName } from "./engine-names";
import type { Route } from "./router";
import { phaseName, stateName } from "./state-labels";
import type { Session } from "./types";

type BotRowFacts = Pick<AgentSession, "id" | "title" | "bot">;

export type BotState = "needs_you" | "working" | "paused" | "unavailable" | "idle";

/** A bot's state in the words of the agents' states; one whose computer is out of reach is offline like it. */
export function botStateName(state: BotState): string {
  return state === "unavailable" ? t("sidebar.offline") : state === "idle" ? phaseName(state) : stateName(state);
}

/** The line under a bot's name: the question it asks, else that it needs you, works, is paused or cannot be reached; at
 *  rest its newest words, and before it has said anything what it is for. A state this page does not know reads as at
 *  rest. `kept` (useBotKept): never its words. */
export function botLine(s: Pick<AgentSession, "bot" | "previewText">, kept = Boolean(s.bot?.blocked)): { state: BotState; text: string } {
  const bot = s.bot;
  switch (bot?.status) {
    case "needs_you":
      return { state: bot.status, text: (!kept && bot.ask?.trim()) || botStateName(bot.status) };
    case "working":
    case "paused":
    case "unavailable":
      return { state: bot.status, text: botStateName(bot.status) };
    default:
      return { state: "idle", text: kept ? t("bot-chats.open_in_app", { app: botApp() }) : s.previewText?.trim() || bot?.purpose?.trim() || "" };
  }
}

/** A chat of a bot on its computer. Straight to the conversation: a question must not open behind a terminal that this
 *  browser remembers for the session. */
export const botChatRoute = (machineId: string, sessionId: string): Extract<Route, { name: "session" }> => ({ name: "session", mid: machineId, sid: sessionId, view: "chat" });

/** The app the bots live in, which keeps what this page cannot do for them. */
export const botApp = () => engineName("orca");

/** What every way into a blocked bot says (lib/bot-blocked.ts). */
export const handledInApp = () => t("bot-chats.blocked_title", { app: botApp() });

/** Whether a row's bot is known as kept to Orca. A list can still have a copy of the row from before that, or of another row of the
 *  same bot: only the bot's id on its computer joins them, and what is told of one row or one chat alone does not count here. */
export const useBotKept = (bot?: Pick<AgentBot, "machineId" | "botId" | "blocked">) => useShut(() => Boolean(bot && (bot.blocked || bots.has(`${bot.machineId}/${bot.botId}`))));

/** Which of the bot's chats asked, and what to know before opening it, in words. */
export function askedIn(bot: Pick<AgentBot, "sessionId">, w: BotWaiting): string {
  const chat = w.chatTitle?.trim();
  const place = w.sessionId && w.sessionId === bot.sessionId ? t("bot-chats.asked_in_home")
    : chat ? t(w.closed ? "bot-chats.asked_in_closed" : "bot-chats.asked_in", { chat })
    : t(w.closed ? "bot-chats.asked_in_closed_untitled" : "bot-chats.asked_in_untitled");
  return [place, w.sessionId ? w.terminalOnly && t("bot-chats.answer_in_app", { app: botApp() }) : t("bot-chats.open_in_app", { app: botApp() })].filter(Boolean).join(" · ");
}

const lines = new WeakMap<AgentSession, readonly AgentSession[]>();
/** The lines a bot has in a list: its own row, which opens its Home Chat, then one for each question that waits, which
 *  opens the chat that asked it (lib/agent-bot.ts agentRoute). Any other personal Agent, and a bot of an older hub, is
 *  just its row. The same objects for the same row, so a line is drawn again only when its row changed. */
export function personalLines(s: AgentSession): readonly AgentSession[] {
  let own = lines.get(s);
  if (!own) lines.set(s, own = [s, ...(s.bot?.waiting ?? []).map((question) => ({ ...s, id: `${s.id}?${question.id}`, question }))]);
  return own;
}

const nameKey = (title: string) => title.trim().toLowerCase();

/** Whether another computer has a bot of this one's name: only then a row says which computer it is on. */
export const hasTwin = (rows: readonly Pick<AgentSession, "title" | "bot">[], s: Pick<AgentSession, "title" | "bot">) =>
  Boolean(s.bot) && rows.some((r) => r.bot && r.bot.machineId !== s.bot?.machineId && nameKey(r.title) === nameKey(s.title));

/** The row of the bot this session is a chat of. By the bot's id on that computer; from an older hub by its Home Chat, or
 *  by its name while only one bot of that computer has it. */
export function botRowOf<R extends BotRowFacts>(rows: readonly R[], s: Pick<Session, "machine_id" | "session_id" | "bot"> | undefined): R | undefined {
  const bot = s?.bot;
  if (!s || !bot) return undefined;
  const here = rows.filter((r) => r.bot?.machineId === s.machine_id);
  const own = here.find((r) => r.bot?.botId === bot.id) ?? here.find((r) => !r.bot?.botId && r.bot?.sessionId === s.session_id);
  if (own) return own;
  // a blocked bot with no id is known by nothing: a name joins nobody to it
  const named = here.filter((r) => !r.bot?.botId && !r.bot?.blocked && nameKey(r.title) === nameKey(bot.name ?? ""));
  return named.length === 1 ? named[0] : undefined;
}
