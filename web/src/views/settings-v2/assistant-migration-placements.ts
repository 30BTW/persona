// Runtime projection for the experimental assistant-computer migration entry. It stays hidden before placement data
// arrives, on an older hub without this catalog entry, and until the owner explicitly enables it.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const ASSISTANT_MIGRATION_REGION = "core/settings.assistant-migration" satisfies WebUIPlacementRegionID;
export const ASSISTANT_MIGRATION_ENTRY = "core/assistant-migration" satisfies WebUIPlacementEntryID;

export const assistantMigrationPlacementBinding = {
  region: ASSISTANT_MIGRATION_REGION,
  entries: {
    [ASSISTANT_MIGRATION_ENTRY]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export function projectAssistantMigration(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): { shown: boolean } {
  let visibility: UIPlacementVisibility = "hidden";
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === ASSISTANT_MIGRATION_REGION);
  for (const entry of bucket?.entries ?? []) {
    if (entry.id === ASSISTANT_MIGRATION_ENTRY && entry.visibility && entry.binding?.hosts.includes("web")) {
      visibility = entry.visibility;
    }
  }
  return { shown: visibility !== "hidden" };
}
