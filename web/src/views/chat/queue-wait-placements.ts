// Projection for the "View output" action on a waiting background task row in the queue panel (#45619).
// The adjacent copy-command button is an atomic copy operation and is not governed here. The entry ships
// hidden; without a layout feed (older hub or unadopted layout) the action keeps its shipped position.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const QUEUE_WAIT_REGION = "core/conversation.queue-wait" satisfies WebUIPlacementRegionID;
export const QUEUE_VIEW_OUTPUT = "core/conversation.queue-view-output" satisfies WebUIPlacementEntryID;

export const queueWaitPlacementBinding = {
  region: QUEUE_WAIT_REGION,
  entries: {
    [QUEUE_VIEW_OUTPUT]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedQueueWait {
  showViewOutput: boolean;
}

// No placement feed: preserve the shipped task-output action.
const LEGACY_QUEUE_WAIT: ProjectedQueueWait = { showViewOutput: true };

/** Resolve the View-output visibility for the active Web form factor. */
export function projectQueueWait(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedQueueWait {
  if (!placements) return LEGACY_QUEUE_WAIT;
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === QUEUE_WAIT_REGION);
  if (!bucket) return LEGACY_QUEUE_WAIT;
  const visibility = new Map<string, UIPlacementVisibility>();
  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    visibility.set(entry.id, entry.visibility);
  }
  return {
    showViewOutput: visibility.get(QUEUE_VIEW_OUTPUT) !== "hidden",
  };
}
