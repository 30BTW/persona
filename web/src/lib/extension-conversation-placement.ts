import { useShownManager } from "./manager-choice";
import { useUILab } from "./ui-lab-preferences";
import type { WebUIPlacementEntryID } from "./ui-placements-registry";
import type { UIPlacementFormFactor } from "./ui-placements-projection";
import type { UIPlacementVisibility } from "./ui-placements-wire";
import { NARROW, useMedia } from "./viewport";

export const extensionConversationPlacement = {
  id: "core/navigation.extension-conversation" satisfies WebUIPlacementEntryID,
  defaults: { regular: "hidden", compact: "hidden" } satisfies Record<UIPlacementFormFactor, UIPlacementVisibility>,
} as const;

export function useDiscussionPlacement() {
  const enabled = useUILab("extension_conversation", useShownManager());
  const scope = useMedia(NARROW) ? "compact" : "regular";
  return enabled ? "pinned" : extensionConversationPlacement.defaults[scope];
}
