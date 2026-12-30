// One bot's chats (#50239, docs/protocol/protocol.md): its Home Chat, its other chats, the runs it starts by itself and the
// closed ones, opening one and starting a new one. Only for a bot whose row says the hub can list them. Every answer
// must name the bot it was asked for, so a late or misdirected one never opens a chat of another bot.
import type { AgentSession } from "./agents";
import { api, ApiError, credentialOwner, enc } from "./api";
import { removeStoredValue, storedValue, storeValue } from "./compatibility";
import { feedCacheScope, scopedKey } from "./feed-cache";
import { uuid } from "./format";

export interface BotChat {
  chatId: string;
  /** Persona's session of the chat, when it can be opened as it is, closed chats included. */
  sessionId?: string;
  title?: string;
  home?: boolean;
  /** A run the bot started by itself. */
  automatic?: boolean;
  closed?: boolean;
  /** A chat without `sessionId` that `openBotChat` can bring back. */
  canOpen?: boolean;
  lastActiveMs?: number;
}

export interface BotChats {
  machineId: string;
  botId: string;
  canCreate: boolean;
  chats: BotChat[];
}

/** The most chats the hub lists: the Home Chat, then the newest. */
export const BOT_CHATS_MAX = 200;

/** The bot a request is for: its row's id, and the bot on its computer that the answer has to name. */
export interface BotChatTarget {
  rowId: string;
  machineId: string;
  botId: string;
}

export interface OpenedBotChat {
  machineId: string;
  botId: string;
  chatId: string;
  sessionId: string;
}

/** The answer was for another bot or chat, or for an earlier sign-in: nothing opens. */
export class BotChatMismatch extends Error {}

/** How long starting or opening a chat may take before its outcome counts as unknown. The hub answers within 50 seconds
 *  whatever becomes of the chat, and goes on with a start that takes longer: asking again then joins it. */
const WRITE_TIMEOUT_MS = 60_000;

/** What to ask the hub with for this row's bot; undefined on an older hub, or while its computer cannot list chats. */
export function botChatTarget(row: Pick<AgentSession, "id" | "bot"> | undefined): BotChatTarget | undefined {
  const bot = row?.bot;
  return row && bot?.chatsAvailable === true && bot.botId && bot.machineId ? { rowId: row.id, machineId: bot.machineId, botId: bot.botId } : undefined;
}

export const botTargetKey = (x: BotChatTarget) => JSON.stringify([x.machineId, x.botId, x.rowId]);
const path = (x: BotChatTarget) => `/agents/sessions/${enc(x.rowId)}/chats`;
const names = (x: BotChatTarget, answer: { machineId?: unknown; botId?: unknown } | null | undefined) => answer?.machineId === x.machineId && answer.botId === x.botId;

export async function fetchBotChats(target: BotChatTarget, signal?: AbortSignal): Promise<BotChats> {
  const asked = ++reads;
  const answer = await api<Partial<BotChats>>(path(target), { signal, dedupe: false });
  if (!names(target, answer)) throw new BotChatMismatch();
  const seen = new Set<string>();
  const chats = (Array.isArray(answer.chats) ? answer.chats : []).filter((c) => typeof c?.chatId === "string" && c.chatId && !seen.has(c.chatId) && seen.add(c.chatId));
  // the dialog and the line over a closed chat's card can both ask: an answer that a later read has overtaken changes nothing
  const bot = `${target.machineId}/${target.botId}`;
  if (asked > (words.get(bot)?.asked ?? 0)) words.set(bot, { asked, titles: new Map(chats.map((c) => [c.sessionId, c.title?.trim()])) });
  return { machineId: target.machineId, botId: target.botId, canCreate: answer.canCreate === true, chats };
}

let reads = 0;
const words = new Map<string, { asked: number; titles: ReadonlyMap<string | undefined, string | undefined> }>();
/** What the last list of its bot's chats calls a chat, for one nobody has named: the last words asked in it. */
export const listedChatTitle = (mid: string, botId: string, sid: string): string => words.get(`${mid}/${botId}`)?.titles.get(sid) ?? "";

export interface GroupedBotChats {
  home?: BotChat;
  open: BotChat[];
  automatic: BotChat[];
  closed: BotChat[];
}

/** The Home Chat, the other chats, the bot's own runs and the closed chats, each in the hub's order (the newest first). A
 *  closed run is a closed chat. */
export function groupBotChats(chats: readonly BotChat[]): GroupedBotChats {
  const home = chats.find((c) => c.home);
  const rest = chats.filter((c) => c !== home);
  return { home, open: rest.filter((c) => !c.closed && !c.automatic), automatic: rest.filter((c) => !c.closed && c.automatic), closed: rest.filter((c) => c.closed) };
}

const inFlight = new Map<string, Promise<OpenedBotChat>>();

/** One request per key at a time, checked against the bot (and chat) it was for before anything opens it. */
function once(key: string, target: BotChatTarget, send: () => Promise<Partial<OpenedBotChat>>, chatId?: string): Promise<OpenedBotChat> {
  const owner = credentialOwner();
  const flight = `${owner}\n${key}`;
  const running = inFlight.get(flight);
  if (running) return running;
  const run = send().then((answer) => {
    if (owner !== credentialOwner() || !names(target, answer) || !answer.chatId || !answer.sessionId || (chatId !== undefined && answer.chatId !== chatId)) throw new BotChatMismatch();
    return answer as OpenedBotChat;
  }).finally(() => inFlight.delete(flight));
  inFlight.set(flight, run);
  return run;
}

/** Brings back a closed chat that has no session here yet. */
export function openBotChat(target: BotChatTarget, chatId: string): Promise<OpenedBotChat> {
  return once(`open\n${botTargetKey(target)}\n${chatId}`, target, () => api<Partial<OpenedBotChat>>(`${path(target)}/open`, {
    method: "POST", json: { machineId: target.machineId, botId: target.botId, chatId }, timeout: WRITE_TIMEOUT_MS,
  }), chatId);
}

// The id of a new chat whose outcome this browser does not know yet, by the bot it was for. It is written before the
// request goes out and stays through a failure, a lost answer and a reload, so asking again is the same request to the
// hub and never a second chat. Without storage (a private window) it lives as long as the page.
const unsaved = new Map<string, string>();
const createKey = (target: BotChatTarget) => {
  const name = `bot-chat-create-v1:${encodeURIComponent(botTargetKey(target))}`;
  return { stored: scopedKey(feedCacheScope(), name), memory: `${credentialOwner()}\n${name}` };
};
type CreateKey = ReturnType<typeof createKey>;
const createId = (key: CreateKey) => (key.stored && storedValue(key.stored)) || unsaved.get(key.memory) || "";
function forgetCreate(key: CreateKey, id: string) {
  if (createId(key) !== id) return; // another tab has asked for its own since
  unsaved.delete(key.memory);
  if (key.stored) removeStoredValue(key.stored);
}

/** Whether a new chat for this bot was asked for and never confirmed: asking again finishes that one. */
export const unconfirmedBotChat = (target: BotChatTarget) => createId(createKey(target)) !== "";

/** The hub cannot tell whether the first try made a chat, and asking again would not tell either: the list may have it. */
export const unresolvedBotChat = (e: unknown) => e instanceof ApiError && e.code === "bot_chat_unresolved";
/** The hub is done with this id. A 409 can never be settled by asking again. Any other refusal says that nothing was
 *  made only when it answers the first request: with an earlier one unanswered (`again`) the chat may be there, and its
 *  computer be out of reach or this device not allowed for now. A lost connection, the time running out and any 5xx
 *  leave the outcome open, as does an answer from something in front of the hub: then the id stays. */
const settled = (e: unknown, again: boolean) => e instanceof ApiError && e.isJson && (e.status === 409 || (!again && [400, 403, 404].includes(e.status)));

/** Starts a new chat with the bot. A repeat before the hub has confirmed one is that same request. */
export function createBotChat(target: BotChatTarget): Promise<OpenedBotChat> {
  const key = createKey(target);
  const earlier = createId(key); // kept only while its outcome is not known
  const clientId = earlier || uuid();
  return once(`create\n${botTargetKey(target)}`, target, async () => {
    unsaved.set(key.memory, clientId);
    try {
      if (key.stored) storeValue(key.stored, clientId);
    } catch {
      // a full or private storage: the page's own memory has it
    }
    try {
      return await api<Partial<OpenedBotChat>>(path(target), { method: "POST", json: { machineId: target.machineId, botId: target.botId, clientId }, timeout: WRITE_TIMEOUT_MS });
    } catch (e) {
      if (settled(e, earlier !== "")) forgetCreate(key, clientId);
      throw e;
    }
  }).then((opened) => {
    forgetCreate(key, clientId);
    return opened;
  });
}
