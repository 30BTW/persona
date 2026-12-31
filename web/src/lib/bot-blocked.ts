// The bots their owner keeps to Orca (docs/web/web.md "Bots kept to Orca"): the folder of such a bot is blocked on its
// computer, and Persona neither reads nor sends for it. The hub says so, and nothing else does: `bot.blocked` on the bot's
// row, on a chat's row or on a card, and the refusal `bot_blocked`. An empty list, a computer that is away, a bot without a
// chat and a hub that never heard of the mark say nothing. A bot is its id on its computer, never its name.
//
// What was said stays, over a reload too, until the hub says otherwise. A bot's row without the mark opens the bot again.
// A chat waits for more: a row of its own that came after, or its bot's row naming it.
import { onCredentialChange } from "./api";
import { bots, hearBotNews, restoreShut, shut, shutChanged, shutKey, type BotNews } from "./bot-shut";
import { removeStoredValue, storeValue } from "./compatibility";
import { changeInteraction, interactionByID } from "./store";
import type { Interaction } from "./types";

/** Shut chats a list had again, without the mark, while their bot's row still had it: they open with the bot. */
const back = new Set<string>();
/** The bot each listed chat is of: its row is gone by the time the bot's own row says it is blocked. */
const botOf = new Map<string, string>();
// a row says something once, when it comes: the lists keep one that did not change and hand it out again
let seen = new WeakSet<object>();
const KEPT = 200;
const keyOf = (a: string, b: string) => `${a}/${b}`;

/** Closes a chat or a row for `bot`, or opens it without one; whether that changed anything. */
function mark(what: string, bot?: string): boolean {
  back.delete(what);
  if (bot === undefined) return shut.delete(what);
  if (shut.has(what)) return false;
  shut.set(what, bot);
  return true;
}

function noteRows(rows: Extract<BotNews, { rows: unknown }>["rows"]) {
  let changed = false;
  for (const row of rows) {
    const { id, bot } = row;
    if (!bot || seen.has(row)) continue;
    seen.add(row);
    // a bot with no id is its own row and nothing else, whatever it is called
    const key = bot.botId ? keyOf(bot.machineId, bot.botId) : "", was = bots.has(key);
    changed = mark(id, bot.blocked ? key : undefined) || changed;
    if (bot.blocked) {
      if (!key || was) continue;
      bots.add(key);
      changed = true;
      for (const [chat, of] of botOf) if (of === key) mark(chat, key);
      continue;
    }
    if (bots.delete(key)) {
      changed = true;
      for (const chat of [...back]) if (shut.get(chat) === key) mark(chat);
    }
    if (bot.sessionId) changed = mark(keyOf(bot.machineId, bot.sessionId)) || changed;
  }
  return changed;
}

function noteChats(rows: Extract<BotNews, { chats: unknown }>["chats"]) {
  let changed = false;
  for (const row of rows) {
    const { machine_id: mid, session_id: sid, bot } = row;
    if ((!bot && !shut.size) || seen.has(row)) continue;
    seen.add(row);
    const chat = keyOf(mid, sid), of = bot ? keyOf(mid, bot.id) : "";
    if (bot) botOf.set(chat, of);
    changed = mark(chat, bot?.blocked || bots.has(of) ? of : undefined) || changed;
    if (!bot?.blocked && bots.has(of)) back.add(chat);
  }
  return changed;
}

const closeChat = (mid: string, sid: string, bot = "") => mark(keyOf(mid, sid), botOf.get(keyOf(mid, sid)) ?? (bot && keyOf(mid, bot)));
const noteCards = (cards: readonly Interaction[]) =>
  cards.reduce((changed, { bot, machine_id, session_id }) => (Boolean(bot?.blocked) && closeChat(machine_id, session_id, bot!.id)) || changed, false);

function noteRefused(path: string) {
  const [, kind, first, second] = /^\/(sessions|agents\/sessions|interactions)\/([^/?]+)\/?([^/?]*)/.exec(path) ?? [];
  if (!kind) return false;
  const id = decodeURIComponent(first);
  if (kind === "agents/sessions") return mark(id, "");
  if (kind === "sessions") return closeChat(id, decodeURIComponent(second));
  // a refused answer turns its card into one to read, as the hub's own next copy of it does: that copy opens it again
  const ix = interactionByID(id);
  if (!ix) return false;
  const card: Interaction = { ...ix, terminal_only: true, answer_in: "orca", bot: { id: "", ...ix.bot, blocked: true } };
  changeInteraction(id, card);
  return noteCards([card]);
}

function save() {
  try {
    if (bots.size + shut.size) storeValue(shutKey(), JSON.stringify([[...bots].slice(-KEPT), [...shut].slice(-KEPT)]));
    else removeStoredValue(shutKey());
  } catch {
    // a full or private storage: this page's memory has it
  }
  shutChanged();
}

function start() {
  back.clear();
  botOf.clear();
  seen = new WeakSet();
}
/** Forgets everything but what is stored, as a new page has it. */
export const resetBotBlockedForTests = () => { start(); restoreShut(); };

// the sign-in can have changed since the page read what was kept
restoreShut();
hearBotNews((news) => {
  if ("rows" in news ? noteRows(news.rows) : "chats" in news ? noteChats(news.chats) : "cards" in news ? noteCards(news.cards) : noteRefused(news.refused)) save();
});
onCredentialChange(() => { start(); restoreShut(); shutChanged(); });
