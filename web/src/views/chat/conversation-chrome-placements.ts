// Pure runtime projection for `core/conversation.chrome` (#28869 Phase 8-2).
// Unadopted entries default to `pinned` (shown) so upgrades have zero unexpected UI change.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const CONVERSATION_CHROME_REGION = "core/conversation.chrome" satisfies WebUIPlacementRegionID;

export const CONVERSATION_NAV_RAIL = "core/conversation.nav-rail" satisfies WebUIPlacementEntryID;
export const CONVERSATION_RELATION_BAR = "core/conversation.relation-bar" satisfies WebUIPlacementEntryID;
export const CONVERSATION_TOPICS_BAR = "core/conversation.topics-bar" satisfies WebUIPlacementEntryID;
export const CONVERSATION_PINNED_ANCHOR_BAR = "core/conversation.pinned-anchor-bar" satisfies WebUIPlacementEntryID;
export const CONVERSATION_GOAL_BAR = "core/conversation.goal-bar" satisfies WebUIPlacementEntryID;
export const CONVERSATION_RUNNING_STATUS_BAR = "core/conversation.running-status-bar" satisfies WebUIPlacementEntryID;
export const CONVERSATION_QUEUE_STRIP = "core/conversation.queue-strip" satisfies WebUIPlacementEntryID;

export const conversationChromePlacementBinding = {
  region: CONVERSATION_CHROME_REGION,
  entries: {
    [CONVERSATION_NAV_RAIL]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [CONVERSATION_RELATION_BAR]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [CONVERSATION_TOPICS_BAR]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [CONVERSATION_PINNED_ANCHOR_BAR]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [CONVERSATION_GOAL_BAR]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [CONVERSATION_RUNNING_STATUS_BAR]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [CONVERSATION_QUEUE_STRIP]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type ConversationChromeEntryID = keyof typeof conversationChromePlacementBinding.entries;

export interface ProjectedConversationChrome {
  showNavRail: boolean;
  showRelationBar: boolean;
  showTopicsBar: boolean;
  showPinnedAnchorBar: boolean;
  showGoalBar: boolean;
  showRunningStatusBar: boolean;
  showQueueStrip: boolean;
}

export const DEFAULT_CONVERSATION_CHROME: ProjectedConversationChrome = {
  showNavRail: true,
  showRelationBar: true,
  showTopicsBar: true,
  showPinnedAnchorBar: true,
  showGoalBar: true,
  showRunningStatusBar: true,
  showQueueStrip: true,
};

export function projectConversationChrome(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedConversationChrome {
  if (!placements) return DEFAULT_CONVERSATION_CHROME;
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor)).find((item) => item.region_id === CONVERSATION_CHROME_REGION);
  if (!bucket?.entries?.length) return DEFAULT_CONVERSATION_CHROME;

  const hidden = new Set<string>();
  for (const entry of bucket.entries) {
    if (entry.binding?.hosts.includes("web") && entry.visibility === "hidden") {
      hidden.add(entry.id);
    }
  }
  if (!hidden.size) return DEFAULT_CONVERSATION_CHROME;

  return {
    showNavRail: !hidden.has(CONVERSATION_NAV_RAIL),
    showRelationBar: !hidden.has(CONVERSATION_RELATION_BAR),
    showTopicsBar: !hidden.has(CONVERSATION_TOPICS_BAR),
    showPinnedAnchorBar: !hidden.has(CONVERSATION_PINNED_ANCHOR_BAR),
    showGoalBar: !hidden.has(CONVERSATION_GOAL_BAR),
    showRunningStatusBar: !hidden.has(CONVERSATION_RUNNING_STATUS_BAR),
    showQueueStrip: !hidden.has(CONVERSATION_QUEUE_STRIP),
  };
}
