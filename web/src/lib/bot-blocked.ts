// The bots their owner keeps to Orca (docs/web/web.md "Bots kept to Orca"): the folder of such a bot is blocked on its
// computer, and Persona neither reads nor sends for it. The hub says so, and nothing else does: `bot.blocked` on the bot's
// row, on a chat's row or on a card, and the refusal `bot_blocked`. An empty list, a computer that is away, a bot without a
// chat and a hub that never heard of the mark say nothing. A bot is its id on its computer, never its name.
//
// What was said stays, over a reload too, until the hub says otherwise. A bot's row without the mark opens the bot again: the
// row that had it, by its id, as one that its owner registered by hand has no `bot` at all while nothing is blocked.
// A chat waits for more: a row of its own that came after, or its bot's row naming it.
import { changedListeners, personalSessions, type AgentSession } from "./agents";
import { api, enc, onCredentialChange } from "./api";
import { again, botNews, bots, hearBotNews, restoreShut, shut, shutChanged, shutKey, type BotNews } from "./bot-shut";
import { removeStoredValue, storeValue } from "./compatibility";
import { changeInteraction, getSession, getState, interactionByID, listenedChats, refresh } from "./store";
import type { Interaction, SessionBot } from "./types";

/** Shut chats a list had again, without the mark, while their bot's row still had it: they open with the bot. */
const back = new Set<string>();
/** The bot each listed chat is of: its row is gone by the time the bot's own row says it is blocked. */
const botOf = new Map<string, string>();
/** The bot a chat is of, "" for one of no bot; undefined while this page has no row of it, as right after a reload. */
function whose(chat: string): string | undefined {
  const at = chat.indexOf("/"), row = getSession(chat.slice(0, at), chat.slice(at + 1));
  return botOf.get(chat) ?? (row && (row.bot ? keyOf(row.machine_id, row.bot.id) : ""));
}
/** What a card may say of the bot of its chat, by the chat: an older hub's card has none of it, and the chat's row goes first. */
const saidOf = new Map<string, SessionBot>();
/** The bot each row is of, by the row's id. One registered by hand says so only while its bot is blocked. */
const rowOf = new Map<string, string>();
// a row says something once, when it comes: the lists keep one that did not change and hand it out again
let seen = new WeakSet<object>();
const KEPT = 200;
const keyOf = (a: string, b: string) => `${a}/${b}`;
/** Whether what is shut is a bot's row, not a chat: no id of such a row has a slash in it. */
export const isRow = (what: string) => !what.includes("/");

/** The rows that are read by their id (readRows), each with what ends that. */
const asks = new Map<string, AbortController>();
function drop(id: string) {
  asks.get(id)?.abort();
  asks.delete(id);
}

/** Before the bot in `shut`: what is shut was told of itself alone, a chat by its card or a refusal, a row by a refusal or by the mark
 *  without the bot's id. Its bot can be open, and the end of its bot's block does not open it. */
const OWN = "!";
const isOwn = (of?: string) => Boolean(of?.startsWith(OWN));
/** The bot that is told of there, "" for none. */
export const botIn = (of = "") => (isOwn(of) ? of.slice(1) : of);

/** Each says whether that changed anything. */
function open(what: string): boolean {
  back.delete(what);
  again.delete(what);
  return shut.delete(what);
}
function close(what: string, bot: string, own = false): boolean {
  const was = shut.get(what), waited = again.delete(what);
  back.delete(what);
  // which bot it is can come later. What was told of a chat itself outlasts what is told of its bot; a row says the one or the other
  const of = (own || (isOwn(was) && !isRow(what)) ? OWN : "") + (bot || botIn(was));
  if (of === was) return waited;
  shut.set(what, of);
  return true;
}

const chatOfCard = (ix: Interaction) => keyOf(ix.machine_id, ix.session_id);
const botOfCard = (ix: Interaction) => (ix.bot?.id ? keyOf(ix.machine_id, ix.bot.id) : botOf.get(chatOfCard(ix)) ?? "");
const keptBot = (ix: Interaction): SessionBot => ({ id: "", ...saidOf.get(chatOfCard(ix)), ...ix.bot, blocked: true });
/** The waiting cards that something else than the hub's own copy of them closed: their bot's row, or a refusal of their chat. */
const closedCards = new Set<string>();
/** Those cards say no more what they ask (lib/bot-shut.ts toldCard), as the hub's next copy of each does. */
function closeCards(of: (ix: Interaction) => boolean) {
  for (const ix of getState().interactions) {
    if (ix.bot?.blocked || !of(ix)) continue;
    closedCards.add(ix.id);
    changeInteraction(ix.id, { ...ix, bot: keptBot(ix) });
  }
}
/** What such a card asks is gone from this page. Once its bot and its chat are open again and the hub has not told the card anew,
 *  the waiting cards are read. */
function reopenCards() {
  let read = false;
  for (const id of closedCards) {
    const ix = interactionByID(id), still = ix?.bot?.blocked;
    if (still && (shut.has(chatOfCard(ix)) || bots.has(botOfCard(ix)))) continue;
    closedCards.delete(id);
    read ||= Boolean(still);
  }
  if (read) void refresh();
}

/** The bot is open again: its rows, and the chats that a list had before that. Its other chats wait for a list that has them. */
function reopen(bot: string): boolean {
  if (!bots.delete(bot)) return false;
  for (const [what, of] of [...shut]) {
    if (botIn(of) !== bot) continue;
    if (!isRow(what) && !back.has(what)) again.add(what);
    else if (!isOwn(of)) open(what);
  }
  return true;
}

function noteRows(rows: Extract<BotNews, { rows: unknown }>["rows"]) {
  let changed = false;
  for (const row of rows) {
    const { id, bot } = row;
    if (seen.has(row)) continue;
    seen.add(row);
    drop(id); // newer than what was asked before it came
    if (!bot) {
      const of = shut.get(id); // the row that said a bot is blocked: it is not any more
      if (of === undefined) continue;
      changed = reopen(botIn(of)) || changed;
      changed = open(id) || changed;
      continue;
    }
    // a bot with no id is its own row and nothing else, whatever it is called
    const key = bot.botId ? keyOf(bot.machineId, bot.botId) : "", was = bots.has(key);
    if (key) rowOf.set(id, key);
    if (bot.blocked) {
      changed = close(id, key, !key) || changed;
      if (!key) continue;
      closeCards((ix) => botOfCard(ix) === key);
      if (was) continue;
      bots.add(key);
      changed = true;
      for (const chat of [...again]) if (botIn(shut.get(chat)) === key) again.delete(chat);
      for (const [chat, of] of botOf) if (of === key) close(chat, key);
      continue;
    }
    changed = open(id) || changed;
    changed = reopen(key) || changed;
    if (!bot.sessionId) continue;
    const chat = keyOf(bot.machineId, bot.sessionId);
    if (key) botOf.set(chat, key);
    // a chat that was told of itself opens with a list that has it: this only has the list asked for it
    if (!isOwn(shut.get(chat))) changed = open(chat) || changed;
    else if (!again.has(chat)) changed = Boolean(again.add(chat));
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
    if (bot) {
      botOf.set(chat, of);
      saidOf.set(chat, { id: bot.id, name: bot.name, home: bot.home });
    }
    if (bot?.blocked) changed = close(chat, of, true) || changed;
    else {
      // a list that has the chat ends what was told of it alone; its bot can be blocked all the same
      const was = shut.get(chat), waited = again.has(chat);
      open(chat);
      if (bots.has(of)) {
        shut.set(chat, of);
        back.add(chat);
      }
      changed ||= waited || was !== shut.get(chat);
    }
  }
  return changed;
}

const closeChat = (mid: string, sid: string, bot = "") => close(keyOf(mid, sid), botOf.get(keyOf(mid, sid)) ?? (bot && keyOf(mid, bot)), true);
const noteCards = (cards: readonly Interaction[]) =>
  cards.reduce((changed, { bot, machine_id, session_id }) => (Boolean(bot?.blocked) && closeChat(machine_id, session_id, bot!.id)) || changed, false);

function noteRefused(path: string) {
  const [, kind, first, second] = /^\/(sessions|agents\/sessions|interactions)\/([^/?]+)\/?([^/?]*)/.exec(path) ?? [];
  if (!kind) return false;
  const id = decodeURIComponent(first);
  if (kind === "agents/sessions") return close(id, "", true);
  if (kind === "sessions") {
    const chat = keyOf(id, decodeURIComponent(second));
    closeCards((ix) => chatOfCard(ix) === chat);
    return closeChat(id, decodeURIComponent(second));
  }
  // a refused answer turns its card into one to read, as the hub's own next copy of it does: that copy opens it again
  const ix = interactionByID(id);
  if (!ix) return false;
  const card: Interaction = { ...ix, terminal_only: true, answer_in: "orca", bot: keptBot(ix) };
  closedCards.add(id);
  changeInteraction(id, card);
  return noteCards([card]);
}

// The hub names each row that changed (`agents`), and the changes of the list bring it, on a loaded page or not. When they have
// run out (409 `revision_expired`), or the list was out of reach, a first page is read anew instead. A row that was named, and
// one that is known here as blocked, is then read by its id if that page does not have it: it says itself which bot it is of.
/** The rows named since the list was read last, each with how many of the list's answers it waits for: the one that was on its way
 *  when the row was named can be from before that. */
const named = new Map<string, number>();
changedListeners.add((ids) => {
  for (const id of ids) named.set(id, personalSessions.getSnapshot().loading ? 2 : 1);
});
/** The list has answered, with all that changed or with a page of its own. */
function told() {
  for (const [id, answers] of named) if (answers > 1) named.set(id, answers - 1); else named.delete(id);
}
async function readRows(page: readonly { id: string }[]) {
  const listed = new Set(page.map((row) => row.id)), open = new Set(listenedChats().map(whose)), mine = seen;
  // a named row matters when its bot has a chat open here, or can have one: nobody knows yet which bot the row, or the chat, is of
  const ids = new Set([...named.keys()].filter((id) => open.has(undefined) || (rowOf.has(id) ? open.has(rowOf.get(id)) : [...open].some(Boolean))));
  for (const what of shut.keys()) if (isRow(what)) ids.add(what);
  told();
  for (const id of ids) {
    if (listed.has(id)) continue;
    if (mine !== seen) return; // somebody else signed in
    drop(id);
    const ask = new AbortController();
    asks.set(id, ask);
    try {
      const { session } = await api<{ session: AgentSession }>(`/agents/sessions/${enc(id)}`, { signal: ask.signal, dedupe: false });
      if (!ask.signal.aborted && session.id === id) botNews({ rows: [session] });
    } catch {
      // gone, refused or out of reach: that says nothing
    }
    if (asks.get(id) === ask) asks.delete(id);
  }
}
personalSessions.setBaselineListener((rows) => void readRows(rows));

function save() {
  try {
    if (bots.size + shut.size) storeValue(shutKey(), JSON.stringify([[...bots].slice(-KEPT), [...shut].slice(-KEPT), [...again].slice(-KEPT)]));
    else removeStoredValue(shutKey());
  } catch {
    // a full or private storage: this page's memory has it
  }
  shutChanged();
}

function start() {
  for (const id of [...asks.keys()]) drop(id);
  named.clear();
  rowOf.clear();
  back.clear();
  closedCards.clear();
  botOf.clear();
  saidOf.clear();
  seen = new WeakSet();
}
/** Forgets everything but what is stored, as a new page has it. */
export const resetBotBlockedForTests = () => { start(); restoreShut(); };

// the sign-in can have changed since the page read what was kept
restoreShut();
hearBotNews((news) => {
  if ("rows" in news ? noteRows(news.rows) : "chats" in news ? noteChats(news.chats) : "cards" in news ? noteCards(news.cards) : noteRefused(news.refused)) save();
  if ("change" in news && news.change) told();
  reopenCards();
});
// the list can have been read before this file was here
if (personalSessions.getSnapshot().loaded) void readRows(personalSessions.getSnapshot().rows);
onCredentialChange(() => { start(); restoreShut(); shutChanged(); });
