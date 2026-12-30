import { useSyncExternalStore } from "react";
import { storePreference, subscribePreference } from "./labs";
import type { WebUIPlacementEntryID } from "./ui-placements-registry";
import type { UIPlacementFormFactor } from "./ui-placements-projection";
import type { UIPlacementVisibility } from "./ui-placements-wire";
import { NARROW, useMedia } from "./viewport";

export const extensionConversationPlacement = {
  id: "core/navigation.extension-conversation" satisfies WebUIPlacementEntryID,
  defaults: { regular: "hidden", compact: "hidden" } satisfies Record<UIPlacementFormFactor, UIPlacementVisibility>,
} as const;

const key = "persona.labs.extension_conversation";
const listeners = new Set<() => void>();

export function discussionEnabled() {
  try { return localStorage.getItem(key) === "1"; } catch { return false; }
}

export function subscribeDiscussion(listener: () => void) {
  return subscribePreference(key, listeners, () => listener());
}

export function setDiscussionEnabled(enabled: boolean) {
  return storePreference(key, enabled ? "1" : null, listeners);
}

export function useDiscussionPlacement() {
  const enabled = useSyncExternalStore(subscribeDiscussion, discussionEnabled, () => false);
  const scope = useMedia(NARROW) ? "compact" : "regular";
  return enabled ? "pinned" : extensionConversationPlacement.defaults[scope];
}
