// The lazy forward dialog uses the same conversation order as the sidebar.
// Keep its target headings and overflow calculation with the dialog.
import { t } from "../../i18n";
import type { TargetGroup } from "../../lib/forward-targets";
import type { Session } from "../../lib/types";
import type { PersonaChatOrder, PersonaChatSectionVisibility } from "../sidebar-persona-order";
import {
  DEFAULT_SIDEBAR_CONVERSATIONS,
  NAV_CONVERSATION_PINNED_SECTION,
  NAV_CONVERSATION_RECENT_SECTION,
  NAV_CONVERSATION_TAG_GROUPS,
  NAV_CONVERSATION_WAITING_SECTION,
  type ProjectedSidebarConversations,
} from "../sidebar-placements";

type PersonaChatSectionPlacement = PersonaChatSectionVisibility & Pick<ProjectedSidebarConversations, "sectionOrder">;

/** Forward to's Persona groups (lib/forward-targets.ts): the block's, top to bottom, under the sidebar's own headings
 *  (Recent's only where the sidebar gives it one), honoring `core/navigation.sidebar-conversations` section order and
 *  visibility; and the chats it does not show. A direction outside Persona is an Agent's and is listed with the Agents. */
export function personaTargetGroups(
  order: PersonaChatOrder,
  placement: PersonaChatSectionPlacement = DEFAULT_SIDEBAR_CONVERSATIONS,
): { groups: TargetGroup[]; rest: Session[] } {
  const groups: TargetGroup[] = [];
  const hiddenChats: Session[] = [];
  const hasVisibleSubgroups =
    (placement.showPinnedSection && order.directions.length > 0) ||
    (placement.showTagGroups && order.tagGroups.length > 0) ||
    (placement.showWaitingSection && order.plan.waiting.length > 0);

  for (const sectionId of placement.sectionOrder) {
    if (sectionId === NAV_CONVERSATION_PINNED_SECTION) {
      const directionSessions = order.directions.flatMap((d) => d.conversation ?? []);
      if (placement.showPinnedSection) {
        groups.push({ id: "directions", title: t("sidebar.directions"), sessions: directionSessions });
      } else {
        hiddenChats.push(...directionSessions);
      }
      continue;
    }
    if (sectionId === NAV_CONVERSATION_TAG_GROUPS) {
      if (placement.showTagGroups) {
        for (const g of order.tagGroups) {
          groups.push({ id: `tag:${g.tag}`, title: g.tag, sessions: g.items });
        }
      } else {
        for (const g of order.tagGroups) hiddenChats.push(...g.items);
      }
      continue;
    }
    if (sectionId === NAV_CONVERSATION_WAITING_SECTION) {
      if (placement.showWaitingSection) {
        groups.push({ id: "waiting", title: t("sidebar.waiting_chats"), sessions: order.plan.waiting });
      } else {
        hiddenChats.push(...order.plan.waiting);
      }
      continue;
    }
    if (sectionId === NAV_CONVERSATION_RECENT_SECTION) {
      if (placement.showRecentSection) {
        groups.push({ id: "recent", title: hasVisibleSubgroups ? t("sidebar.recent_chats") : "", sessions: order.plan.recent });
      } else {
        hiddenChats.push(...order.plan.recent);
      }
    }
  }

  // Only the forward picker needs the chats outside the visible sidebar.
  const shown = new Set([...order.plan.waiting, ...order.plan.recent]);
  for (const chat of order.ungrouped) {
    if (!shown.has(chat)) hiddenChats.push(chat);
  }
  return { groups, rest: hiddenChats };
}
