// Which chats this tab showed as a bot's Home Chat, so that one the bot has since left says so (#50239). A bot has one
// Home Chat at a time and can start a new one from its computer; the page of the old one keeps working, on the old one.
import type { AgentSession } from "./agents";
import { botRowOf } from "./bot-rows";
import { messageDelivered, onMessageSend } from "./message-send";
import { outboxEntry, outboxWentIn } from "./outbox";
import { getSession, subscribe } from "./store";
import type { Machine, Session } from "./types";

const KEPT = 50;
const KEY = "persona.bot-homes";
const read = (): string[] => {
  try {
    const list: unknown = JSON.parse(sessionStorage.getItem(KEY) ?? "[]");
    return Array.isArray(list) ? list.filter((x): x is string => typeof x === "string") : [];
  } catch {
    return [];
  }
};
let homes = new Set(read());
export const resetBotHomesForTests = () => { homes = new Set(read()); sent.clear(); };

type BotSession = Pick<Session, "machine_id" | "session_id" | "bot">;
const keyOf = (s: BotSession) => `${s.machine_id}/${s.session_id}`;

export function noteBotHome(s: BotSession) {
  if (!s.bot?.home || homes.has(keyOf(s))) return;
  homes = new Set([...homes, keyOf(s)].slice(-KEPT));
  try {
    sessionStorage.setItem(KEY, JSON.stringify([...homes]));
  } catch {
    // a private window: this page's memory has it
  }
}

/** The bot's Home Chat now, when `s` was it on this page and no longer is; undefined while that is not known. */
export function newBotHome(s: BotSession, rows: readonly Pick<AgentSession, "id" | "title" | "bot">[], here: readonly BotSession[]): string | undefined {
  if (!s.bot || s.bot.home || !homes.has(keyOf(s))) return undefined;
  const id = s.bot.id;
  const now = here.find((x) => x.machine_id === s.machine_id && x.bot?.id === id && x.bot.home)?.session_id ?? botRowOf(rows, s)?.bot?.sessionId;
  return now && now !== s.session_id ? now : undefined;
}

/** Whether this Orca leaves it to the bot's computer where an answer goes: to the chat that asked while that one is open,
 *  else to the bot's Home Chat (docs/integrations/orca.md "How an answer reaches the bot"). An older one decides itself. */
function answersByChat(machine: Pick<Machine, "engines"> | undefined): boolean {
  const [, major, minor, patch] = /^(\d+)\.(\d+)\.(\d+)/.exec(machine?.engines?.find((e) => e.id === "orca")?.version ?? "") ?? [];
  return major !== undefined && (Number(major) - 1 || Number(minor) - 4 || Number(patch) - 272) >= 0;
}

/** The bot's Home Chat, when the answer to a question asked in `s` goes there and not to `s`: the bot's computer decides
 *  it by whether it last saw that chat open, and `status` of the chat's row is from the same look (docs/protocol/protocol.md
 *  "Who gets an answer"): `offline` is closed. `s` has to be that row as it is now. Neither the bot's `waiting[].closed`,
 *  which follows it, nor a fold says anything here. Undefined while any of it is not known: nothing is promised then. */
export function answerHome(s: BotSession & Pick<Session, "status">, rows: readonly Pick<AgentSession, "id" | "title" | "bot">[], machine: Pick<Machine, "engines"> | undefined): string | undefined {
  if (!s.bot || s.bot.home || s.status !== "offline" || !answersByChat(machine)) return undefined;
  const bot = botRowOf(rows, s)?.bot;
  return bot && bot.status !== "unavailable" && bot.sessionId !== s.session_id ? bot.sessionId : undefined;
}

// A message to a closed chat opens it again, and the chat's row says so only a while later. So from the moment this page
// sends one until its outcome is known, whether the chat is closed is not: it went in, or it was refused. A send in doubt,
// one nobody answered and one the hub holds for later stay open questions.
const sent = new Map<string, { mid: string; sid: string; ids: Set<string> }>();
const turns = new Map<string, number>(); // the messages sent to a chat, so what was learned before one never stands after it
const watchers = new Set<() => void>();
const chatKey = (mid: string, sid: string) => `${mid}/${sid}`;
function settle() {
  let any = false;
  for (const [key, { mid, sid, ids }] of sent) {
    for (const id of ids) {
      const e = outboxEntry(mid, sid, id);
      if (messageDelivered(mid, sid, id) || outboxWentIn(id) || (e?.state === "failed" && e.newId)) ids.delete(id);
    }
    if (ids.size) continue;
    sent.delete(key);
    any = true;
  }
  if (any) watchers.forEach((f) => f());
}
onMessageSend((mid, sid, id) => {
  if (!getSession(mid, sid)?.bot) return;
  const key = chatKey(mid, sid);
  sent.set(key, { mid, sid, ids: new Set(sent.get(key)?.ids).add(id) });
  turns.set(key, (turns.get(key) ?? 0) + 1);
  watchers.forEach((f) => f());
}, settle);
subscribe(settle);
export const watchBotSends = (f: () => void) => { watchers.add(f); return () => { watchers.delete(f); }; };
/** Names the time since this page last sent to the chat; undefined while the outcome of a message to it is not known. */
export const quietSince = (mid: string, sid: string): number | undefined => (sent.has(chatKey(mid, sid)) ? undefined : turns.get(chatKey(mid, sid)) ?? 0);
