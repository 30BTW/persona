// Runtime projection for `core/composer.quota-ring` (#43874). The ring is mounted inside the lazy
// ComposerQuotaRing chunk (the first-screen model pill only renders its dynamic import), so the
// visibility lookup stays here and never adds placement metadata to the app-first composer layout.
// The server catalog keeps the base released entry hidden behind the fixed mount marker; the Web
// released mount default is pinned, matching module/voice/call in composer-layout/resolve.ts.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import { resolveRegionPlacements } from "../../lib/ui-placements-resolve";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const COMPOSER_QUOTA_RING_REGION =
  "core/composer.trailing-actions" satisfies WebUIPlacementRegionID;

export const COMPOSER_QUOTA_RING =
  "core/composer.quota-ring" satisfies WebUIPlacementEntryID;

// Static binding consumed by the governance parity snapshot. The released visibility stays hidden
// (the catalog's base value); the `fixed` mount marker is resolved to pinned in generated runtime
// constants and `releasedComposerQuotaRingSpec()` below.
export const composerQuotaRingPlacementBinding = {
  region: COMPOSER_QUOTA_RING_REGION,
  shipped: "pinned" as const,
  entries: {
    [COMPOSER_QUOTA_RING]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export function releasedComposerQuotaRingSpec() {
  return {
    regionId: COMPOSER_QUOTA_RING_REGION,
    countRule: "none" as const,
    entries: [{ id: COMPOSER_QUOTA_RING, visibility: "pinned" as UIPlacementVisibility }],
  };
}

export interface ProjectedComposerQuotaRing {
  showRing: boolean;
}

export function projectComposerQuotaRing(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedComposerQuotaRing {
  const resolved = resolveRegionPlacements(
    placements,
    formFactor,
    releasedComposerQuotaRingSpec(),
    { entriesPreFiltered: false },
  );
  const visibility = new Map(Object.entries(resolved.visibility));
  return { showRing: visibility.get(COMPOSER_QUOTA_RING) !== "hidden" };
}
