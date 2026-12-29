// Controls that never move: a saved layout only shows or hides them, in the place the host draws them.
// `shipped` is where Web has always drawn the control. It stays there on an older hub, without layout data, and while
// nobody has made a choice about this entry, whatever they chose for its neighbours.
import { usePublicUIPlacements, type PublicPlacements } from "./ui-placements-client";
import type { UIPlacementFormFactor } from "./ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "./ui-placements-registry";
import { resolveRegionPlacements, type ReleasedRegionSpec } from "./ui-placements-resolve";
import { NARROW, useMedia } from "./viewport";

export interface FixedPlacementBinding {
  readonly region: WebUIPlacementRegionID;
  readonly entries: Partial<Record<WebUIPlacementEntryID, { readonly defaultVisibility: "hidden"; readonly shipped: "pinned" | "more" }>>;
}
type EntryOf<B extends FixedPlacementBinding> = keyof B["entries"] & WebUIPlacementEntryID;

export function releasedFixedSpec<B extends FixedPlacementBinding>(binding: B): ReleasedRegionSpec<EntryOf<B>> {
  return {
    regionId: binding.region,
    countRule: "none",
    entries: (Object.keys(binding.entries) as EntryOf<B>[]).map((id) => ({ id, visibility: binding.entries[id]!.shipped })),
  };
}

/** Whether each control of the region is drawn. */
export function projectFixedPlacements<B extends FixedPlacementBinding>(
  binding: B, placements: PublicPlacements | undefined, formFactor: UIPlacementFormFactor,
): Readonly<Record<EntryOf<B>, boolean>> {
  const { visibility } = resolveRegionPlacements(placements, formFactor, releasedFixedSpec(binding));
  return Object.fromEntries(Object.entries(visibility).map(([id, value]) => [id, value !== "hidden"])) as Record<EntryOf<B>, boolean>;
}

export function useFixedPlacements<B extends FixedPlacementBinding>(binding: B) {
  return projectFixedPlacements(binding, usePublicUIPlacements(), useMedia(NARROW) ? "compact" : "regular");
}
