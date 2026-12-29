// The live screen's bar (`ScreenView.tsx`). That page runs before the app and its store, so it reads the layout itself,
// once, and takes the resolved Web entry from the answer. Types only from the placement code: the page stays light.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { FixedPlacementBinding } from "../../lib/ui-placements-fixed";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";

export const screenSharingPlacementBinding = {
  region: "core/devices.screen-sharing-toolbar",
  entries: {
    "core/devices.screen-share-mode": { defaultVisibility: "hidden", shipped: "pinned" },
  },
} as const satisfies FixedPlacementBinding;

/** Whether the View only / Take control switch is drawn: always, until a layout hides it. */
export function screenShareModeShown(placements: Pick<PublicPlacements, "effective"> | undefined, formFactor: UIPlacementFormFactor): boolean {
  const { region, entries } = screenSharingPlacementBinding;
  const bucket = placements?.effective?.find((item) => item.scope === `web:${formFactor}` && item.region_id === region);
  return !bucket?.entries?.some((entry) => entry.id in entries && entry.binding?.hosts.includes("web") && entry.visibility === "hidden");
}
