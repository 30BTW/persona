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
import { again, botNews, bots, chatOfCard, closedCards, hearBotNews, keptBot, restoreShut, saidOf, shut, shutChanged, shutKey, waits, type BotNews } from "./bot-shut";
import { removeStoredValue, storeValue } from "./compatibility";
import { SESSIONS_LOOKUP_FEATURE } from "./runtime-list";
import { SESSIONS_LIST_FEATURE } from "./session-list";
import { changeInteraction, getSession, getState, interactionByID, listenedChats, readCardRow, refresh } from "./store";
import type { Interaction, Session } from "./types";

/** Shut chats a list had again, without the mark, while their bot's row still had it: they open with the bot. */
const back = new Set<string>();
/** The bot each listed chat is of: its row is gone by the time the bot's own row says it is blocked. */
const botOf = new Map<string, string>();
/** The bot a chat is of, "" for one of no bot; undefined while this page has no row of it, as right after a reload. */
function whose(chat: string): string | undefined {
  const at = chat.indexOf("/"), row = getSession(chat.slice(0, at), chat.slice(at + 1));
  return botOf.get(chat) ?? (row && (row.bot ? keyOf(row.machine_id, row.bot.id) : ""));
}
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

/** The bot a card is of. An older hub's card does not say it: the row of its chat did, before a reload too. */
const botOfCard = (ix: Interaction) => (ix.bot?.id ? keyOf(ix.machine_id, ix.bot.id) : botOf.get(chatOfCard(ix)) ?? botIn(shut.get(chatOfCard(ix))));
/** The cards that something else than the hub's own copy of them closes say no more what they ask (lib/bot-shut.ts toldCard), as the
 *  hub's next copy of each does. One that was closed before anybody said what its bot is called gets that. */
function closeCards(of: (ix: Interaction) => boolean) {
  for (const ix of getState().interactions) {
    if ((ix.bot?.blocked && (ix.bot.name || !closedCards.has(ix.id) || !saidOf.has(chatOfCard(ix)))) || !of(ix)) continue;
    closedCards.add(ix.id);
    waits.delete(ix.id);
    changeInteraction(ix.id, { ...ix, bot: keptBot(ix) });
  }
}
/** Whether the hub answers for the row of one chat, beside a list with pages. */
const answersForOne = () => [SESSIONS_LIST_FEATURE, SESSIONS_LOOKUP_FEATURE].every((feature) => getState().features.includes(feature));
/** The chats whose own row is to be read for a card here, by one of its cards; those that are out, each with its turn; and the rows that
 *  came. One read at a time for a chat, however many cards it has, and as many at once as lib/store.ts has. What came is told with the
 *  last of them. */
const toRead = new Map<string, Interaction>();
const out = new Map<string, object>();
let came: Session[] = [];
const AT_ONCE = 4;
function readChat(ix?: Interaction) {
  if (ix) toRead.set(chatOfCard(ix), ix);
  for (const [chat, card] of toRead) {
    if (out.size >= AT_ONCE) return;
    if (out.has(chat)) continue; // what is out can be too early to have the row: once more after it, unless it has
    const turn = {};
    toRead.delete(chat);
    out.set(chat, turn);
    void readCardRow(card.machine_id, card.session_id).then((row) => {
      if (out.get(chat) !== turn) return; // void since (dropRead), or somebody else signed in
      out.delete(chat);
      if (row) {
        toRead.delete(chat);
        came.push(row);
      }
      readChat();
      if (!out.size && came.length) botNews({ chats: [] });
    });
  }
}
/** A chat is blocked: what is read of it, or came and is not told yet, is from before. The end of this block asks anew, and at once. */
function dropRead(chat: string) {
  toRead.delete(chat);
  out.delete(chat);
  came = came.filter((row) => keyOf(row.machine_id, row.session_id) !== chat);
}
/** The rows that came, once no read is out. */
function takeRows(): boolean {
  if (out.size || !came.length) return false;
  const rows = came, chats = new Set(rows.map((row) => keyOf(row.machine_id, row.session_id)));
  came = [];
  for (const ix of getState().interactions) if (waits.get(ix.id) && chats.has(chatOfCard(ix))) waits.set(ix.id, 0);
  return noteChats(rows.filter((row) => again.has(keyOf(row.machine_id, row.session_id))));
}
/** The chats whose row was asked for, as a card of theirs is closed here and their bot is open again: such a chat waits for a row of its
 *  own. No page of the list may have it, and where it is not open nobody else asks (BlockedBot). */
const asked = new Set<string>();
/** An older hub's card whose chat is shut here, whatever shut it and whichever came first. */
const closeKept = () => shut.size > 0 && closeCards((ix) => !ix.bot && shut.has(chatOfCard(ix)));
const stillShut = (ix: Interaction) => shut.has(chatOfCard(ix)) || bots.has(botOfCard(ix));
/** What such a card asks is gone from this page. Once its bot and its chat are open again and the hub has not told the card anew,
 *  the waiting cards are read. So they are when a card has waited for its chat's row (waitForRow). */
function reopenCards() {
  let read = false;
  for (const chat of asked) if (!again.has(chat)) asked.delete(chat);
  for (const id of closedCards) {
    const ix = interactionByID(id), still = ix?.bot?.blocked;
    if (still && waits.get(id) !== 0 && stillShut(ix)) {
      const chat = chatOfCard(ix);
      if (!again.has(chat) || asked.has(chat) || !answersForOne()) continue;
      asked.add(chat);
      readChat(ix);
      continue;
    }
    closedCards.delete(id);
    if (ix && waits.has(id)) waits.set(id, 0);
    read ||= Boolean(still);
  }
  // over, and its card is open or gone. One that a list lacks while it waits can be back: it goes with the changes of the list
  for (const [id, left] of waits) if (!left && !interactionByID(id)?.bot?.blocked) waits.delete(id);
  if (read) void refresh();
}
/** For so many changes of the list at most: then it goes by the row there is, as any card. */
const CHANGES = 3;
/** The hub's open copy of a closed card comes before any list has its chat again. What this page has of that chat is from the block,
 *  whose rule can have it say hidden (lib/store.ts cardSessionRow), or have no row at all: only the next one says whether a rule hides
 *  the folder as well. Until then the card stays as it is, counted and without a word: opened at once it would leave the lists and come
 *  back, or show what is hidden. The hub has no row for the first moment, so none is no answer: it is read again when the card comes
 *  once more, and with each change of the list. Then the cards are read, not taken from what came before: that can be a copy from
 *  before the block, in an answer that was late. */
function waitForRow(ix: Interaction) {
  const { id, machine_id: mid, session_id: sid } = ix;
  if (!waits.has(id) && interactionByID(id)?.bot?.blocked && answersForOne() && !getState().sessionSummaries.some((s) => s.session_id === sid && s.machine_id === mid)) waits.set(id, CHANGES);
  if (waits.get(id)) readChat(ix);
}
/** The list of chats changed, and says nothing of those that still wait. */
function listChanged() {
  for (const [id, left] of waits) {
    const ix = interactionByID(id);
    if (!left || (ix && !stillShut(ix))) continue;
    waits.set(id, left - 1);
    if (ix && left > 1) readChat(ix);
  }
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
    const { id, bot, title } = row;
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
      for (const [what, of] of shut) if (title && !isRow(what) && botIn(of) === key && !saidOf.has(what)) saidOf.set(what, { id: bot.botId!, name: title });
      closeCards((ix) => botOfCard(ix) === key);
      if (was) continue;
      bots.add(key);
      changed = true;
      for (const chat of [...again]) if (botIn(shut.get(chat)) === key) {
        again.delete(chat);
        dropRead(chat);
      }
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
function noteCards(cards: readonly Interaction[]) {
  let changed = false;
  for (const ix of cards) {
    if (ix.bot?.blocked) {
      waits.delete(ix.id);
      dropRead(chatOfCard(ix));
      changed = closeChat(ix.machine_id, ix.session_id, ix.bot.id) || changed;
    } else if (ix.bot) waitForRow(ix);
  }
  return changed || (shut.size > KEPT && cards.some((ix) => shut.has(chatOfCard(ix)))); // which of them are kept can be another matter now
}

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

/** `cards`: those that are only on their way into the page. */
function save(cards: readonly Interaction[] = []) {
  try {
    // where there are more than are kept, a chat with a waiting card is: an older hub's card has nothing else to go by
    const waiting = new Set([...getState().interactions, ...cards].map(chatOfCard)), kept = [...shut].sort(([a], [b]) => Number(waiting.has(a)) - Number(waiting.has(b)));
    if (bots.size + shut.size) storeValue(shutKey(), JSON.stringify([[...bots].slice(-KEPT), kept.slice(-KEPT), [...again].slice(-KEPT)]));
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
  waits.clear();
  asked.clear();
  toRead.clear();
  out.clear();
  came = [];
  botOf.clear();
  saidOf.clear();
  seen = new WeakSet();
}
/** Forgets everything but what is stored, as a new page has it. */
export const resetBotBlockedForTests = () => { start(); restoreShut(); };

// the sign-in can have changed since the page read what was kept
restoreShut();
hearBotNews((news) => {
  if ("rows" in news ? noteRows(news.rows) : "chats" in news ? noteChats(news.chats) : "cards" in news ? noteCards(news.cards) : noteRefused(news.refused)) save("cards" in news ? news.cards : []);
  if ("rows" in news && news.change) told();
  if ("cards" in news) asked.clear(); // an answer that did not come is asked for again
  readChat(); // a read that is void left its place to the next chat, or was the last that others waited for
  if (takeRows()) save();
  if ("chats" in news && news.change) listChanged();
  closeKept();
  reopenCards();
});
closeKept();
// the list can have been read before this file was here
if (personalSessions.getSnapshot().loaded) void readRows(personalSessions.getSnapshot().rows);
onCredentialChange(() => { start(); restoreShut(); shutChanged(); });
