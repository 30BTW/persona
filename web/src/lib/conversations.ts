// A conversation's title and its place by time, which the first screen reads, with the days and the topic filter of its
// lists. The lists' other rules (search, tags, merging, arranging) are in lib/conversation-list.ts, which loads with the
// All chats page.
import type { Session } from "./types";
import { t } from "../i18n";

/** A conversation as `GET /api/v1/assistant?archived=1` lists it. */
export type Conversation = Session & { archived?: boolean };

/** What a row calls it: an untitled one (empty, or Claude Code's placeholder) is "New chat". */
/** The main conversation's title: it has none of its own (the hub refuses renaming it), whatever its first message was (#1313). */
export const MAIN_TITLE = "Persona";

export function conversationTitle(s: Pick<Session, "title">, isMain = false): string {
  if (isMain) return MAIN_TITLE;
  const title = readableTitle(s.title?.trim() ?? "");
  return !title || title === "Claude Code" || title === "assistant" ? t("assistant-conversations.untitled") : title;
}

/** A chat started from picked context is titled by its first message, a `<persona-context …>` tag (docs/protocol/protocol.md
 *  "Tags in messages"): what was typed after the tag, else the tag's own title, entities decoded; empty when it has
 *  neither. Any other title as it is. */
const CONTEXT_BLOCK = /^\s*<persona-context\b[^>]*>[\s\S]*?<\/persona-context>/;
const CONTEXT_OPEN = /^<persona-context\b([^>]*)/;
const decodeAttr = (s: string) => s.replace(/&quot;/g, '"').replace(/&#39;|&apos;/g, "'").replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&");

function readableTitle(title: string): string {
  const open = CONTEXT_OPEN.exec(title);
  if (!open) return title;
  let rest = title;
  for (let m = CONTEXT_BLOCK.exec(rest); m; m = CONTEXT_BLOCK.exec(rest)) rest = rest.slice(m[0].length);
  const typed = rest === title ? "" : rest.trim().split("\n")[0].trim();
  return typed || decodeAttr(/\btitle="([^"]*)"/.exec(open[1])?.[1] ?? "").trim();
}

/** Whether a conversation has a server-reported topic board with at least one topic still needing action.
 *  Conversations without a board or from older hubs omit `topic_summary` and never match. */
export function hasTopicsNeedsAction(s: Pick<Session, "topic_summary">): boolean {
  const count = s.topic_summary?.needs_action;
  return typeof count === "number" && Number.isFinite(count) && count > 0;
}

/** Only conversations with at least one topic needing action; false returns the whole list unchanged. */
export function withTopicsNeedsAction<T extends Conversation>(list: T[], on: boolean): T[] {
  if (!on) return list;
  return list.filter(hasTopicsNeedsAction);
}

function time(s: Session): number {
  const at = s.updated_at ? Date.parse(s.updated_at) : NaN;
  return Number.isFinite(at) && at > 86_400_000 ? at : 0;
}

/** Newest first, a fixed order for equal times. */
export function newestFirst<T extends Session>(list: T[]): T[] {
  return list.slice().sort((a, b) => time(b) - time(a) || a.session_id.localeCompare(b.session_id));
}

/** "Today" / "Yesterday" / "Last 7 days" / "Earlier" (and those without a time), newest first. */
export function groupByDay<T extends Session>(list: T[], now: Date): { title: string; items: T[] }[] {
  const today = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  const yesterday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1).getTime();
  const week = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 7).getTime();
  const out: { title: string; items: T[] }[] = [];
  for (const s of newestFirst(list)) {
    const at = time(s);
    const title = !at ? t("assistant-conversations.earlier") : at >= today ? t("assistant-conversations.today") : at >= yesterday ? t("assistant-conversations.yesterday") : at >= week ? t("assistant-conversations.last_7_days") : t("assistant-conversations.earlier");
    if (out.length && out[out.length - 1].title === title) out[out.length - 1].items.push(s);
    else out.push({ title, items: [s] });
  }
  return out;
}
