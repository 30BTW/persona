// Which bots and chats stay closed here, because their owner keeps the bot to Orca. Only what the first screen needs: the
// answer, as it was kept over the reload, and a line for the news that lib/bot-blocked.ts works out, which loads right
// after the first render (views/after-paint.tsx). What comes before it waits here, in order.
import { useSyncExternalStore } from "react";
import type { AgentSession } from "./agents";
import { storedValue } from "./compatibility";
import { feedCacheScope, scopedKey } from "./feed-cache";
import type { Interaction, Session, SessionBot } from "./types";

/** What the hub says that can be about such a bot: rows of the personal Agents' lists, of the sessions (as it sent them,
 *  never a copy made here), cards, and the path of a request it refused for it. `change`: all that changed in the list. */
export type BotNews = { rows: readonly (Pick<AgentSession, "id" | "bot"> & { title?: string })[]; change?: true } | { chats: readonly Pick<Session, "machine_id" | "session_id" | "bot">[]; change?: true } | { cards: readonly Interaction[] } | { refused: string };

/** A blocked bot, by `<computer>/<bot>`. */
export const bots = new Set<string>();
/** What stays closed, a chat (`<computer>/<session>`) or a bot's row (its id), and the bot it is of (lib/bot-blocked.ts botIn). */
export const shut = new Map<string, string>();
/** The shut chats of a bot that is open again: each waits for a row of its own (views/chat/BlockedBot.tsx asks for it). */
export const again = new Set<string>();

let hear: ((news: BotNews) => void) | undefined;
let waiting: BotNews[] = [];
export const botNews = (news: BotNews) => {
  if (hear) hear(news);
  else if (waiting.push(news) > 300) waiting.shift(); // a page that never gets that file does not grow with every push
};
export function hearBotNews(by: typeof hear) {
  hear = by;
  if (by) waiting.splice(0).forEach(by);
}

export const shutKey = () => scopedKey(feedCacheScope(), "bots-blocked") ?? "";
export function restoreShut() {
  bots.clear();
  shut.clear();
  again.clear();
  try {
    const [was, closed, waits = []] = JSON.parse(storedValue(shutKey())!) as [string[], [string, string][], string[]?];
    for (const bot of was) bots.add(bot);
    for (const [what, bot] of closed) shut.set(what, bot);
    for (const chat of waits) again.add(chat);
  } catch {
    // nothing was kept
  }
}
restoreShut();

// what the hub still sends of such a card, whatever its kind (docs/web/web.md "Bots kept to Orca")
const KEPT_OF_CARD = "id bot created_at expires_at seen_at machine_id session_id manager private mirror_of delegating agent agent_label folded_under folded_under_machine_id folded_as folded_side".split(" ") as (keyof Interaction)[];
/** What a card may say of the bot of its chat, by the chat: an older hub's card has none of it, and the chat's row goes first. */
export const saidOf = new Map<string, SessionBot>();
/** The waiting cards that something else than the hub's own copy of them closed: their bot's row, a refusal, or their chat, which is
 *  shut. What such a card asks is read again once that is over (lib/bot-blocked.ts reopenCards). */
export const closedCards = new Set<string>();
/** The cards whose open copy waits for the row of their chat: for how many changes of the list yet, 0 once that is over (lib/bot-blocked.ts settle). */
export const waits = new Map<string, number>();
export const chatOfCard = (ix: Interaction) => `${ix.machine_id}/${ix.session_id}`;
export const keptBot = (ix: Interaction): SessionBot => ({ id: "", ...saidOf.get(chatOfCard(ix)), ...(ix.bot?.id && ix.bot), blocked: true });
/** A card as this page keeps it. Of one whose bot is kept to Orca: that something waits, whose it is and where it counts, never what
 *  it asks, whatever the hub sent. An older hub's card says nothing of a bot: that its chat is shut here says it, over a reload too. */
export const toldCard = (ix: Interaction): Interaction => {
  if (!ix.bot?.blocked && (waits.get(ix.id) || (!ix.bot && shut.has(chatOfCard(ix))))) {
    closedCards.add(ix.id);
    ix = { ...ix, bot: keptBot(ix) };
  }
  return ix.bot?.blocked ? { ...(Object.fromEntries(KEPT_OF_CARD.map((k) => [k, ix[k]])) as unknown as Interaction), kind: "question", terminal_only: true, answer_in: "orca" } : ix;
};

const listeners = new Set<() => void>();
export const shutChanged = () => listeners.forEach((l) => l());
const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => { listeners.delete(l); };
};
export const useShut = <T,>(read: () => T) => useSyncExternalStore(subscribe, read, read);
/** Whether nothing of a bot may be shown or sent on its page, by the id of its row. */
export const useBotRowShut = (id: string) => useShut(() => shut.has(id));
/** The same of one chat. */
export const useBotChatShut = (mid: string, sid: string) => useBotRowShut(`${mid}/${sid}`);
