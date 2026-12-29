// Sharing a block of the pinned message in the side reading panel (`PinnedMessagePanel.tsx`). Sharing selected text is
// `core/message.selection-share`.
import type { FixedPlacementBinding } from "../../lib/ui-placements-fixed";

export const pinnedMessagePlacementBinding = {
  region: "core/conversation.search-topics-and-pins",
  entries: {
    "core/conversation.pins-share": { defaultVisibility: "hidden", shipped: "pinned" },
  },
} as const satisfies FixedPlacementBinding;
