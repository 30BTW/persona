// The sidebar's Persona chats, top to bottom, as one function (#28723): the pinned chats (常驻), the tag groups, 等你回复
// and Recent, and the chats past Recent's count that only All chats lists. Sidebar.tsx draws its block from it, and
// Forward to (lib/forward-targets.ts) lists Persona's chats from it, so the two keep one order when the sidebar changes.
// No DOM, no hooks: what it reads (the count, the mutes, the tags just written) comes in as arguments.
import { t } from "../i18n";
import { awaitsReply, type AgentMutes } from "../lib/agent-groups";
import { isBackgroundSupervisor } from "../lib/background-supervisor";
import { conversationGroups, groupConversations, withPendingTags, type ConversationTagGroup } from "../lib/conversation-groups";
import { recentConversations } from "../lib/conversation-origins";
import { directionExternal } from "../lib/direction-names";
import { activityOf } from "../lib/format";
import type { TargetGroup } from "../lib/forward-targets";
import { ALWAYS_SHOWN_CAP, planRecent, type AlwaysKind, type RecentPlan } from "../lib/sidebar-recent";
import type { AssistantInfo, ConversationGroup, Session } from "../lib/types";
import { resolveSidebarDirections, type SidebarDirectionEntry } from "./SidebarDirections";
import { unreadShown } from "./SidebarRows";

// Recent's chats that take none of its count's places (#28535), by kind: 等你回复, a question or an approval waiting on
// you (Needs you) or a reply that asked you something you have not answered (Awaiting your reply), which is what needs a
// hand and so gets a subgroup of its own above Recent; one at work (its row's arc); one holding a reply nobody has read
// (its row's Unread dot). Just finished's plain dot stays an ordinary chat. The rows are the store's, which the seen
// outbox already holds seen (lib/store.ts).
export const alwaysKind = (c: Session, mutes: AgentMutes): AlwaysKind | undefined => {
  const st = activityOf(c);
  if (st === "needs_you" || awaitsReply(c, mutes)) return "waiting";
  if (st === "working") return "running";
  if (unreadShown(c)) return "unread";
};

const NO_SESSIONS: Session[] = [];
export const NO_PLAN: RecentPlan<Session> = { waiting: NO_SESSIONS, recent: NO_SESSIONS, folded: { waiting: 0, running: 0, unread: 0 }, foldAt: null };

/** The leaders the sidebar lists as 常驻 (#4331): never the main chat or the built-in background supervisor. */
export function sidebarLeaders(assistant: Pick<AssistantInfo, "leaders" | "main" | "background_supervisor"> | null | undefined): string[] {
  return (assistant?.leaders ?? []).filter((id) => id !== assistant?.main && !isBackgroundSupervisor(assistant, id));
}

export interface PersonaChatOrder {
  /** 常驻, in the hub's order; an external one stands for an Agent and has no conversation. */
  directions: SidebarDirectionEntry[];
  /** The user's other chats, in their order (Recent's list before its count): a press and hold moves them in it. */
  own: Session[];
  /** `own` with the tags just written drawn in. */
  chats: readonly Session[];
  groupList: ConversationGroup[];
  /** The pinned tag groups, each with its chats. */
  tagGroups: ConversationTagGroup<Session>[];
  /** The chats in no tag group: 等你回复's, Recent's and the ones past its count. */
  ungrouped: Session[];
  plan: RecentPlan<Session>;
  /** Whether Recent has a heading of its own: something is listed above it (常驻, a tag group, 等你回复). */
  subgroups: boolean;
  /** The chats the block does not show (past Recent's count, past the cap while it is folded), in the list's order. */
  rest: Session[];
}

/** The Persona chats block. `conversations`: the sidebar's (SidebarDirections.tsx sidebarConversations); `pendingTags`:
 *  the tags this page just wrote (lib/conversation-groups.ts); `recentCount`: Recent's count with its Show more's;
 *  `alwaysOpen`: the cap's fold opened; `codeProjects`: the chats are under their projects in the Agents block. */
export function personaChatOrder(o: {
  assistant: AssistantInfo | null | undefined;
  conversations: readonly Session[];
  pendingTags: ReadonlyMap<string, string[]>;
  recentCount: number;
  mutes: AgentMutes;
  alwaysOpen?: boolean;
  codeProjects?: boolean;
}): PersonaChatOrder {
  const a = o.assistant;
  const leaders = sidebarLeaders(a);
  const directions = resolveSidebarDirections({
    leaders,
    main: a?.main,
    backgroundSupervisor: a?.background_supervisor,
    conversations: o.conversations,
    externalOf: directionExternal,
  });
  const own = recentConversations(o.conversations, a?.main, leaders, a?.background_supervisor, a?.recent_task_chats === true, a?.conversation_order);
  const chats = withPendingTags(own, o.pendingTags);
  const groupList = conversationGroups(a);
  const { groups: tagGroups, ungrouped } = groupConversations(chats, groupList);
  const plan = o.codeProjects ? NO_PLAN : planRecent(ungrouped, o.recentCount, ALWAYS_SHOWN_CAP, (c) => alwaysKind(c, o.mutes), o.alwaysOpen ?? false);
  const shown = new Set([...plan.waiting, ...plan.recent]);
  return {
    directions,
    own,
    chats,
    groupList,
    tagGroups,
    ungrouped,
    plan,
    subgroups: directions.length > 0 || tagGroups.length > 0 || plan.waiting.length > 0,
    rest: ungrouped.filter((c) => !shown.has(c)),
  };
}

/** Forward to's Persona groups (lib/forward-targets.ts): the block's, top to bottom, under the sidebar's own headings
 *  (Recent's only where the sidebar gives it one); and the chats it does not show. A direction outside Persona is an
 *  Agent's and is listed with the Agents. */
export function personaTargetGroups(order: PersonaChatOrder): { groups: TargetGroup[]; rest: Session[] } {
  return {
    groups: [
      { id: "directions", title: t("sidebar.directions"), sessions: order.directions.flatMap((d) => d.conversation ?? []) },
      ...order.tagGroups.map((g) => ({ id: `tag:${g.tag}`, title: g.tag, sessions: g.items })),
      { id: "waiting", title: t("sidebar.waiting_chats"), sessions: order.plan.waiting },
      { id: "recent", title: order.subgroups ? t("sidebar.recent_chats") : "", sessions: order.plan.recent },
    ],
    rest: order.rest,
  };
}
