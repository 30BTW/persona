// A bot among the personal Agents (a row with `bot`, lib/agents.ts): the page its row opens, and where its Home Chat is
// listed. Nothing here works out a state or a count. What its row says is in lib/bot-rows.ts, off the first screen.
import { personalAgentDraftKey, type AgentSession, type AgentSourceStatus } from "./agents";
import { sessionRowKey } from "./child-sessions";
import { conversationKeyDeleted } from "./conversation-deleted";
import { sendLinkText, storedPageDraft, storePageDraft } from "./drafts";
import type { Route } from "./router";
import type { Session } from "./types";

/** Where a personal Agent's row leads. A bot whose chat the hub names: that chat on its computer, the ordinary Agent chat
 *  with its questions, approvals, Stop and pictures. Everything else, a bot whose chat no list has included: its own
 *  conversation page. The line of a bot's waiting question: the chat that asked it, in its conversation view, as a
 *  question must not open behind a terminal this browser remembers for the chat (`noRoute`: while the hub cannot open it). */
export function agentRoute({ id, bot, question }: Pick<AgentSession, "id" | "bot" | "question">): Route {
  if (question?.sessionId && bot) return { name: "session", mid: bot.machineId, sid: question.sessionId, view: "chat" };
  return bot?.machineId && bot.sessionId ? { name: "session", mid: bot.machineId, sid: bot.sessionId } : { name: "agents", id };
}

/** The line of a question whose chat the hub cannot open. It leads nowhere: never to the Home Chat in its place. */
export const noRoute = (s: Pick<AgentSession, "question">) => Boolean(s.question && !s.question.sessionId);

/** Whether the open page is this row's (`activeKey`, lib/persona-nav.ts sidebarActiveKey): its conversation page, or the
 *  chat its row opens. */
export function agentRowOpen(s: Pick<AgentSession, "id" | "bot" | "question">, activeKey: string): boolean {
  // a question asked in the Home Chat leaves the mark to the bot's own row
  if (s.question && (noRoute(s) || s.question.sessionId === s.bot?.sessionId)) return false;
  const to = agentRoute(s);
  return activeKey === `a:${s.id}` || (to.name === "session" && activeKey === sessionRowKey(to.mid, to.sid));
}

/** Words typed and left on a bot's conversation page go along to the chat that opens in its place, under what waits in
 *  that chat's own box; that page is not coming back to show them. A chat deleted here keeps no words: they wait for the
 *  bot's next one. */
export function takeDraftAlong(id: string, to: Route) {
  if (to.name !== "session") return;
  const chat = `${to.mid}/${to.sid}`;
  const words = storedPageDraft(personalAgentDraftKey(id));
  if (!words.trim() || conversationKeyDeleted(chat)) return;
  sendLinkText(chat, words);
  storePageDraft(personalAgentDraftKey(id), "");
}

const EMPTY_KEYS: ReadonlySet<string> = new Set();

/** The personal-Agent sources that are set up. One that is not hides only itself (#50239). */
export const readySources = (sources: readonly AgentSourceStatus[] | null | undefined) =>
  sources?.filter((s) => s.enabled && !["missing", "disabled", "no_accounts"].includes(s.setup ?? "") && s.accounts?.length !== 0);
/** Whether any is, so the sidebar's Bots section can be shown. */
export const botSourcesReady = (sources: readonly AgentSourceStatus[] | null | undefined) => Boolean(readySources(sources)?.length);

/** Chat row keys (`s:<mid>/<sid>`) represented by `rows` (excluding `going`). */
export function botRowKeys(
  rows: readonly Pick<AgentSession, "id" | "bot">[],
  going?: ReadonlySet<string>,
): ReadonlySet<string> {
  let keys: Set<string> | undefined;
  let anyRow = false;
  for (const r of rows) {
    if (going?.has(r.id)) continue;
    anyRow = true;
    const mid = r.bot?.machineId;
    const sid = r.bot?.sessionId;
    if (mid && sid) {
      keys ??= new Set();
      keys.add(sessionRowKey(mid, sid));
    }
  }
  return anyRow && keys ? keys : EMPTY_KEYS;
}

export interface ListedBotHomesInput {
  layoutShown: boolean;
  loaded: boolean;
  sources: readonly AgentSourceStatus[] | null | undefined;
  rows: readonly Pick<AgentSession, "id" | "bot">[];
  going?: ReadonlySet<string>;
}

/** Pure rule for which bot Home Chat keys currently have a row in the shown Bots section (#42034). */
export function listedBotHomeKeys({ layoutShown, loaded, sources, rows, going }: ListedBotHomesInput): ReadonlySet<string> {
  if (!layoutShown || !loaded || !botSourcesReady(sources)) return EMPTY_KEYS;
  return botRowKeys(rows, going);
}

/** Whether `s` is a bot Home Chat already represented in the shown Bots section (#42034). */
export function isOmittedBotHome(
  s: Pick<Session, "machine_id" | "session_id" | "bot">,
  botHomeKeys: ReadonlySet<string>,
): boolean {
  return Boolean(s.bot?.home) && botHomeKeys.size > 0 && botHomeKeys.has(sessionRowKey(s.machine_id, s.session_id));
}

/** Omit bot Home Chats represented in the shown Bots section, keeping the original array when nothing changes (#42034). */
export function omitListedBotHomes<S extends Pick<Session, "machine_id" | "session_id" | "bot">>(
  sessions: readonly S[],
  botHomeKeys: ReadonlySet<string>,
): S[] {
  if (!botHomeKeys.size) return sessions as S[];
  const kept = sessions.filter((s) => !isOmittedBotHome(s, botHomeKeys));
  return kept.length === sessions.length ? (sessions as S[]) : kept;
}

// Active local search/filter in the sidebar's Bots section so omitted bot Home Chats stay strictly in sync with drawn rows.
export interface PersonalAgentsFilterState {
  query: string;
  ids: ReadonlySet<string> | null;
}

let personalFilter: PersonalAgentsFilterState = { query: "", ids: null };
const filterListeners = new Set<() => void>();
const notifyFilter = () => filterListeners.forEach((l) => l());

export function getPersonalAgentsFilter(): PersonalAgentsFilterState {
  return personalFilter;
}

export function subscribePersonalAgentsFilter(listener: () => void): () => void {
  filterListeners.add(listener);
  return () => { filterListeners.delete(listener); };
}

export function setPersonalAgentsQuery(query: string) {
  if (personalFilter.query === query) return;
  personalFilter = { ...personalFilter, query };
  notifyFilter();
}

export function setPersonalAgentsFilteredIds(ids: ReadonlySet<string> | null) {
  if (personalFilter.ids === ids) return;
  if (personalFilter.ids && ids && personalFilter.ids.size === ids.size) {
    let same = true;
    for (const id of ids) if (!personalFilter.ids.has(id)) { same = false; break; }
    if (same) return;
  }
  personalFilter = { ...personalFilter, ids };
  notifyFilter();
}

export function resetPersonalAgentsFilter() {
  if (!personalFilter.query && personalFilter.ids === null) return;
  personalFilter = { query: "", ids: null };
  notifyFilter();
}
