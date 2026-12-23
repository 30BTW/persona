// "All chats" (docs/assistant/assistant.md "Managing its own conversations"): the assistant's conversations, the main one first, the rest newest first
// by day; search on the title and the last message; the archived ones apart. Pure functions, tested without a DOM.
import type { Session } from "./types";
import { byConversationOrder } from "./conversation-order";
import { conversationTitle, groupByDay, newestFirst, type Conversation } from "./conversations";
import { sameManager } from "./manager-choice";
import { t } from "../i18n";

/** The write rules the hub enforces (server's conversationTagMaxRunes / conversationTagsMax), mirrored so the editor
 *  refuses what the API would. */
export const TAG_MAX_LENGTH = 32;
export const TAGS_MAX = 10;

/** Trim, drop empties and de-duplicate to the first occurrence, exactly as the hub's normalization does. */
export function normalizeTags(input: string[]): string[] {
  const out: string[] = [];
  for (const raw of input) {
    const tag = raw.trim();
    if (tag && !out.includes(tag)) out.push(tag);
  }
  return out;
}

/** "1101 | fix | search box overlaps the top bar" (docs/assistant/assistant.md "Chat titles") → head "1101 | fix | " and topic; null for other titles. */
export function splitTitle(title: string): { head: string; topic: string } | null {
  const m = /^(\d{4}\s*\|\s*[^|]+?\s*\|\s*)(.+)$/.exec(title.trim());
  return m ? { head: m[1], topic: m[2] } : null;
}

const fold = (s: string) => s.normalize("NFKC").toLowerCase();

/** Matches the title or the last message, ignoring case and full / half width. */
export function filterConversations<T extends Conversation>(list: T[], query: string, main?: string): T[] {
  const q = fold(query.trim());
  if (!q) return list;
  return list.filter((s) => (s.session_id === main && fold(t("sidebar.main_chat")).includes(q)) || fold(conversationTitle(s)).includes(q) || fold(s.last_text ?? "").includes(q));
}

/** Every tag in use, each once and sorted: the filter chips' row (docs/assistant/assistant.md "Conversation tags"). */
export function inUseTags<T extends Conversation>(list: T[]): string[] {
  const seen = new Set<string>();
  for (const s of list) for (const tag of s.tags ?? []) seen.add(tag);
  return [...seen].sort((a, b) => a.localeCompare(b));
}

/** Only the conversations carrying this exact tag; an empty filter is the whole list. */
export function withTag<T extends Conversation>(list: T[], tag: string): T[] {
  if (!tag) return list;
  return list.filter((s) => s.tags?.includes(tag));
}

function newerTopicSummary(prev: Session["topic_summary"], next: Session["topic_summary"]): Session["topic_summary"] {
  if (!next) return prev;
  if (!prev) return next;
  return (next.version ?? 0) >= (prev.version ?? 0) ? next : prev;
}

/** One list from what was fetched with the archived ones (`fetched`), the store's list (newer conversations, without
 *  the archived ones) and the live sessions pushed since (state, title, last message, and the archive mark: the hub
 *  marks every assistant session it pushes, `archived` only when it is, so one without it was brought back since).
 *  Live sessions must belong to the selected manager and the main assistant space. */
export function mergeConversations(fetched: Conversation[], listed: Session[], live: Session[], manager?: string): Conversation[] {
  const by = new Map<string, Conversation>();
  for (const s of fetched) by.set(s.session_id, s);
  for (const s of listed) {
    const prev = by.get(s.session_id);
    const topic_summary = newerTopicSummary(prev?.topic_summary, s.topic_summary);
    by.set(s.session_id, { ...prev, ...s, ...(topic_summary ? { topic_summary } : {}) });
  }
  for (const s of live) {
    if (!s.assistant || s.space || !sameManager(s.manager, manager)) continue;
    const prev = by.get(s.session_id);
    const topic_summary = newerTopicSummary(prev?.topic_summary, s.topic_summary);
    by.set(s.session_id, { ...prev, ...s, archived: s.archived === true, ...(topic_summary ? { topic_summary } : {}) });
  }
  return [...by.values()];
}

/** The main conversation; the others (not archived), by day or the user's manual order; the archived ones separately. */
export function arrange(list: Conversation[], main: string | undefined, now: Date, order?: readonly string[]) {
  const mainConv = list.find((s) => s.session_id === main && !s.archived);
  const rest = list.filter((s) => s.session_id !== mainConv?.session_id);
  if (order?.length) {
    const ordered = byConversationOrder(newestFirst(rest), order);
    return {
      main: mainConv,
      days: [{ title: "", items: ordered.filter((s) => !s.archived) }],
      archived: ordered.filter((s) => s.archived),
    };
  }
  return {
    main: mainConv,
    days: groupByDay(rest.filter((s) => !s.archived), now),
    archived: newestFirst(rest.filter((s) => s.archived)),
  };
}
