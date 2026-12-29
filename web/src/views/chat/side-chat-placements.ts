// Side questions (`SideQuestionPanel.tsx`) and the work derived from a conversation (`DerivedChatsPopover.tsx`).
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { releasedFixedSpec, type FixedPlacementBinding } from "../../lib/ui-placements-fixed";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID } from "../../lib/ui-placements-registry";
import { resolveRegionPlacements } from "../../lib/ui-placements-resolve";

export const DERIVED_CHAT_SEARCH = "core/conversation.derived-chat-search" satisfies WebUIPlacementEntryID;
export const DERIVED_CHAT_FILTER = "core/conversation.derived-chat-filter" satisfies WebUIPlacementEntryID;

export const sideChatActionsPlacementBinding = {
  region: "core/conversation.side-chat-actions",
  entries: {
    "core/conversation.side-chat-new": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/conversation.side-chat-history": { defaultVisibility: "hidden", shipped: "pinned" },
    [DERIVED_CHAT_SEARCH]: { defaultVisibility: "hidden", shipped: "pinned" },
    [DERIVED_CHAT_FILTER]: { defaultVisibility: "hidden", shipped: "pinned" },
  },
} as const satisfies FixedPlacementBinding;

/** What the derived work popover draws above its list. */
export function projectDerivedChats(placements: PublicPlacements | undefined, formFactor: UIPlacementFormFactor) {
  const applied = resolveRegionPlacements(placements, formFactor, releasedFixedSpec(sideChatActionsPlacementBinding));
  const visibility = new Map(Object.entries(applied.visibility));
  return {
    showSearch: visibility.get(DERIVED_CHAT_SEARCH) !== "hidden",
    showFilter: visibility.get(DERIVED_CHAT_FILTER) !== "hidden",
  };
}
