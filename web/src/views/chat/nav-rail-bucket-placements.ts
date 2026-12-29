// Pure runtime projection for `core/conversation.nav-rail-bucket` (#39395): the merged-stretch preview card
// inside the chat navigation rail (views/chat/NavRail.tsx, Settings › Labs › Timeline highlights). Opening a turn
// from the card's rows and retrying a failed preview read are the two entries. Both show by default (timeline
// highlights itself is off by default); before placements are read, and on an older hub that does not publish the
// region yet, that default holds.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const NAV_RAIL_BUCKET_REGION = "core/conversation.nav-rail-bucket" satisfies WebUIPlacementRegionID;
export const NAV_RAIL_BUCKET_JUMP = "core/conversation.nav-rail-bucket-jump" satisfies WebUIPlacementEntryID;
export const NAV_RAIL_BUCKET_RETRY = "core/conversation.nav-rail-bucket-retry" satisfies WebUIPlacementEntryID;

export const navRailBucketPlacementBinding = {
  region: NAV_RAIL_BUCKET_REGION,
  entries: {
    [NAV_RAIL_BUCKET_JUMP]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_RAIL_BUCKET_RETRY]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedNavRailBucket {
  /** The merged dot's preview rows show and open their turns. */
  jump: boolean;
  /** Retry shows when reading a merged stretch's preview fails. */
  retry: boolean;
}

export function projectNavRailBucket(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedNavRailBucket {
  const entries = navRailBucketPlacementBinding.entries;
  const vis = new Map<string, UIPlacementVisibility>([
    [NAV_RAIL_BUCKET_JUMP, entries[NAV_RAIL_BUCKET_JUMP].defaultVisibility],
    [NAV_RAIL_BUCKET_RETRY, entries[NAV_RAIL_BUCKET_RETRY].defaultVisibility],
  ]);
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === NAV_RAIL_BUCKET_REGION);
  for (const entry of bucket?.entries ?? []) {
    if (vis.has(entry.id) && entry.visibility && entry.binding?.hosts.includes("web")) {
      vis.set(entry.id, entry.visibility);
    }
  }
  return {
    jump: vis.get(NAV_RAIL_BUCKET_JUMP) !== "hidden",
    retry: vis.get(NAV_RAIL_BUCKET_RETRY) !== "hidden",
  };
}
