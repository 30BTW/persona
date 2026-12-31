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
import { changeInteraction, interactionByID, listenedChats } from "./store";
import type { Interaction } from "./types";

/** Shut chats a list had again, without the mark, while their bot's row still had it: they open with the bot. */
const back = new Set<string>();
/** The bot each listed chat is of: its row is gone by the time the bot's own row says it is blocked. */
const botOf = new Map<string, string>();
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

/** Closes a chat or a row for `bot`, or opens it without one; whether that changed anything. */
function mark(what: string, bot?: string): boolean {
  back.delete(what);
  const waited = again.delete(what);
  if (bot === undefined) return shut.delete(what);
  if (shut.has(what) && (shut.get(what) || !bot)) return waited; // which bot it is can come later
  shut.set(what, bot);
  return true;
}

/** The bot is open again: its rows, and the chats that a list had before that. Its other chats wait for a row of their own. */
function reopen(bot: string): boolean {
  if (!bots.delete(bot)) return false;
  for (const [what, of] of [...shut]) {
    if (of !== bot) continue;
    if (isRow(what) || back.has(what)) mark(what);
    else again.add(what);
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
      changed = reopen(of) || changed;
      changed = mark(id) || changed;
      continue;
    }
    // a bot with no id is its own row and nothing else, whatever it is called
    const key = bot.botId ? keyOf(bot.machineId, bot.botId) : "", was = bots.has(key);
    if (key) rowOf.set(id, key);
    changed = mark(id, bot.blocked ? key : undefined) || changed;
    if (bot.blocked) {
      if (!key || was) continue;
      bots.add(key);
      changed = true;
      for (const chat of [...again]) if (shut.get(chat) === key) again.delete(chat);
      for (const [chat, of] of botOf) if (of === key) mark(chat, key);
      continue;
    }
    changed = reopen(key) || changed;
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
  const listed = new Set(page.map((row) => row.id)), open = new Set(listenedChats().flatMap((chat) => botOf.get(chat) ?? [])), mine = seen;
  // a named row matters when its bot has a chat open here, or when nobody knows yet which bot it is of
  const ids = new Set([...named.keys()].filter((id) => open.has(rowOf.get(id) ?? "") || (open.size > 0 && !rowOf.has(id))));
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
  botOf.clear();
  seen = new WeakSet();
}
/** Forgets everything but what is stored, as a new page has it. */
export const resetBotBlockedForTests = () => { start(); restoreShut(); };

// the sign-in can have changed since the page read what was kept
restoreShut();
hearBotNews((news) => {
  if ("rows" in news ? noteRows(news.rows) : "chats" in news ? noteChats(news.chats) : "cards" in news ? noteCards(news.cards) : noteRefused(news.refused)) save();
  if ("change" in news) told();
});
// the list can have been read before this file was here
if (personalSessions.getSnapshot().loaded) void readRows(personalSessions.getSnapshot().rows);
onCredentialChange(() => { start(); restoreShut(); shutChanged(); });
