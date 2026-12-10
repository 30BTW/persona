// The sidebar's groups of Persona chats (#25940), drawn like a browser's tab groups. A group is a tag: a chat is in the
// group "planning" when it carries the tag "planning", and a chat carrying several group tags is in the first group in
// the list's order (the hub's convtags.GroupOf; rows carry no group of their own). The list, its order and its colors
// are the hub's `conversation_groups`; a hub without them leaves the sidebar with the filter entries as plain groups.
import { useSyncExternalStore } from "react";
import { activityOf, backgroundWaiting } from "./format";
import type { FoldedCounts } from "./folded-counts";
import type { AssistantInfo, ConversationGroup, ConversationGroupColor, Session } from "./types";

/** In the order the clients show them; the hub's assistantwire.ConversationGroupColors. */
export const GROUP_COLORS: readonly ConversationGroupColor[] = ["gray", "blue", "green", "amber", "orange", "pink", "purple", "teal"];

/** The most groups the hub keeps (convtags.GroupsMax). */
export const GROUPS_MAX = 20;

export interface ConversationTagGroup<T extends Pick<Session, "tags"> = Session> {
  tag: string;
  color: ConversationGroupColor;
  items: T[];
}

/** Whether the hub moves, renames and recolors groups (its answer carries `conversation_groups`, null included). */
export function groupsSupported(assistant: Pick<AssistantInfo, "conversation_groups"> | null | undefined): boolean {
  return assistant?.conversation_groups !== undefined;
}

/** The groups in effect: the hub's list, else (an older hub) the filter entries the sidebar grouped by, colored in order. */
export function conversationGroups(assistant: Pick<AssistantInfo, "conversation_groups" | "conversation_tag_filters"> | null | undefined): ConversationGroup[] {
  if (!assistant) return [];
  if (assistant.conversation_groups !== undefined) return assistant.conversation_groups ?? [];
  const out: ConversationGroup[] = [];
  for (const raw of assistant.conversation_tag_filters ?? []) {
    const tag = raw.trim();
    if (tag && !out.some((g) => g.tag === tag)) out.push({ tag, color: nextGroupColor(out) });
  }
  return out;
}

/** The color a new group takes: the first one no group has, from blue on and gray last (the hub's nextColor). */
export function nextGroupColor(groups: readonly Pick<ConversationGroup, "color">[]): ConversationGroupColor {
  for (let i = 0; i < GROUP_COLORS.length; i++) {
    const color = GROUP_COLORS[(i + 1) % GROUP_COLORS.length];
    if (!groups.some((g) => g.color === color)) return color;
  }
  return GROUP_COLORS[((groups.length % GROUP_COLORS.length) + 1) % GROUP_COLORS.length];
}

/** The group a chat with these tags is in: the first group in list order whose tag it carries; "" for none. */
export function groupOf(tags: readonly string[] | undefined, groups: readonly Pick<ConversationGroup, "tag">[]): string {
  return groups.find((g) => tags?.includes(g.tag))?.tag ?? "";
}

/**
 * Partitions conversations into the groups (in list order) and the ungrouped rest, keeping the input order (the user's
 * `conversation_order` or activity time). A chat carrying several group tags joins only the first, so no chat is drawn twice.
 */
export function groupConversations<T extends Pick<Session, "tags">>(
  conversations: readonly T[],
  groups: readonly ConversationGroup[],
): { groups: ConversationTagGroup<T>[]; ungrouped: T[] } {
  if (groups.length === 0) return { groups: [], ungrouped: conversations.slice() };
  const out: ConversationTagGroup<T>[] = groups.map((g) => ({ tag: g.tag, color: g.color, items: [] }));
  const ungrouped: T[] = [];
  for (const conv of conversations) {
    const tag = groupOf(conv.tags, groups);
    const group = tag ? out.find((g) => g.tag === tag) : undefined;
    if (group) group.items.push(conv);
    else ungrouped.push(conv);
  }
  return { groups: out, ungrouped };
}

/** A chat's tags after moving it into `group` ("" takes it out): every other group tag goes, the rest stay in order,
 *  and the group comes last unless it is there already (the hub's convtags.Moved). */
export function movedTags(tags: readonly string[] | undefined, groups: readonly Pick<ConversationGroup, "tag">[], group: string): string[] {
  const out = (tags ?? []).filter((t) => t === group || !groups.some((g) => g.tag === t));
  if (group && !out.includes(group)) out.push(group);
  return out;
}

/** Moves a group to `index` in the list (a drag), or by one step (the menu's Move up / Move down). */
export function moveGroupTo(groups: readonly ConversationGroup[], tag: string, index: number): ConversationGroup[] {
  const from = groups.findIndex((g) => g.tag === tag);
  if (from < 0 || index < 0 || index >= groups.length || index === from) return groups.slice();
  const next = groups.slice();
  next.splice(index, 0, ...next.splice(from, 1));
  return next;
}

/** Collision-free browser-local fold key for a group (`fold:tag-group:<encoded-tag>`). */
export function tagGroupFoldKey(tag: string): string {
  return `tag-group:${encodeURIComponent(tag)}`;
}

/** Folded heading state tally for a group, matching the sidebar's priority order. */
export function tagGroupFoldedCounts(
  items: readonly Session[],
  counts: ReadonlyMap<string, { needs_you: number; running?: boolean }>,
  isUnread: (s: Session) => boolean,
): FoldedCounts {
  const result: FoldedCounts = { needs_you: 0, working: 0, bg_waiting: 0, unread: 0 };
  for (const s of items) {
    const st = activityOf(s);
    const dc = counts.get(s.session_id);
    if (st === "needs_you" || (dc?.needs_you ?? 0) > 0) result.needs_you++;
    else if (backgroundWaiting(s)) result.bg_waiting++;
    else if (st === "working" || dc?.running) result.working++;
    else if (isUnread(s)) result.unread++;
  }
  return result;
}

// Tags this page wrote and the hub has not sent back yet (lib/conversation-groups-save.ts): the sidebar draws them at
// once, so a moved chat changes groups on the press, and drops them when the hub's list catches up or the write fails.
let pending: ReadonlyMap<string, string[]> = new Map();
const listeners = new Set<() => void>();

/** Draws `tags` for chat `id` until cleared; clearing with `only` leaves a newer write's tags alone. */
export function setPendingTags(id: string, tags: string[] | undefined, only?: string[]) {
  if (!tags && only && pending.get(id) !== only) return;
  const next = new Map(pending);
  if (tags) next.set(id, tags);
  else next.delete(id);
  pending = next;
  for (const fn of listeners) fn();
}

const subscribe = (fn: () => void) => {
  listeners.add(fn);
  return () => listeners.delete(fn);
};

/** The tags waiting for the hub now, read once (Forward to's order); a view follows them with usePendingTags. */
export const pendingTags = (): ReadonlyMap<string, string[]> => pending;

/** The tags waiting for the hub, by conversation id. */
export function usePendingTags(): ReadonlyMap<string, string[]> {
  return useSyncExternalStore(subscribe, () => pending, () => pending);
}

/** The list with the waiting tags drawn in; a row the hub already agrees with keeps its object (memoized rows). */
export function withPendingTags<T extends Pick<Session, "session_id" | "tags">>(list: readonly T[], waiting: ReadonlyMap<string, string[]>): readonly T[] {
  if (waiting.size === 0) return list;
  return list.map((c) => {
    const tags = waiting.get(c.session_id);
    return tags && !sameTags(c.tags, tags) ? { ...c, tags } : c;
  });
}

export function sameTags(a: readonly string[] | undefined, b: readonly string[] | undefined): boolean {
  const x = a ?? [], y = b ?? [];
  return x.length === y.length && x.every((t, i) => t === y[i]);
}
