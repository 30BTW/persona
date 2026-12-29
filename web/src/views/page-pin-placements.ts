// Pure runtime projection for `core/navigation.page-pin` (#49286): the header pin button that pins or unpins
// a built-in page directly in the sidebar navigation list.
// Recommended visibility is `pinned` within the standalone-low-density budget (web:compact=1, web:regular=1);
// the immutable released fallback remains `hidden` until adopted or explicitly overridden, preserving existing
// layouts on upgrade while new installations and adopted layouts show the button by default.
import type { PublicPlacements } from "../lib/ui-placements-client";
import { effectiveUIPlacements } from "../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../lib/ui-placements-wire";

export const NAVIGATION_PAGE_PIN_REGION = "core/navigation.page-pin" satisfies WebUIPlacementRegionID;
export const NAVIGATION_PIN_TO_SIDEBAR = "core/navigation.pin-to-sidebar" satisfies WebUIPlacementEntryID;

export const pagePinPlacementBinding = {
  region: NAVIGATION_PAGE_PIN_REGION,
  entries: {
    [NAVIGATION_PIN_TO_SIDEBAR]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedPagePin {
  /** Whether the header PinPageButton is shown. */
  showPin: boolean;
}

export function projectPagePin(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedPagePin {
  const entries = pagePinPlacementBinding.entries;
  const vis = new Map<string, UIPlacementVisibility>([
    [NAVIGATION_PIN_TO_SIDEBAR, entries[NAVIGATION_PIN_TO_SIDEBAR].defaultVisibility],
  ]);
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === NAVIGATION_PAGE_PIN_REGION);
  for (const entry of bucket?.entries ?? []) {
    if (vis.has(entry.id) && entry.visibility && entry.binding?.hosts.includes("web")) {
      vis.set(entry.id, entry.visibility);
    }
  }
  return {
    showPin: vis.get(NAVIGATION_PIN_TO_SIDEBAR) !== "hidden",
  };
}
