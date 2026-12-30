// Typed placement projection for cross-machine link routing. The selector is an optional, hidden-by-default entry;
// the projection is the single positive gate the governed controls read.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  projectUIPlacements,
  webUIPlacementScope,
  type UIPlacementFormFactor,
} from "../../lib/ui-placements-projection";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const LINK_ROUTING_REGION = "core/link-routing";
export const LINK_ROUTING_CHOOSE_MACHINE = "core/link-routing.choose-machine";
export const LINK_ROUTING_REMEMBER_RULE = "core/link-routing.remember-rule";

const ENTRY_IDS = [LINK_ROUTING_CHOOSE_MACHINE, LINK_ROUTING_REMEMBER_RULE] as const;

export const linkRoutingPlacementBinding = {
  region: LINK_ROUTING_REGION,
  entries: {
    [LINK_ROUTING_CHOOSE_MACHINE]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [LINK_ROUTING_REMEMBER_RULE]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface LinkRoutingProjection {
  showChooseMachine: boolean;
  showRememberRule: boolean;
}

const HIDDEN = "hidden" as UIPlacementVisibility;

export function projectLinkRouting(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor = "regular",
): LinkRoutingProjection {
  const visibility = new Map<string, UIPlacementVisibility>(
    ENTRY_IDS.map((id) => [id, HIDDEN]),
  );
  if (placements) {
    const scope = webUIPlacementScope(formFactor);
    const bucket = projectUIPlacements(placements.layout, placements.recommendation, scope)
      .find((item) => item.region_id === LINK_ROUTING_REGION);
    for (const entry of bucket?.entries ?? []) {
      if (ENTRY_IDS.includes(entry.id as (typeof ENTRY_IDS)[number]) && entry.visibility) {
        visibility.set(entry.id, entry.visibility as UIPlacementVisibility);
      }
    }
  }
  return {
    showChooseMachine: visibility.get(LINK_ROUTING_CHOOSE_MACHINE) !== "hidden",
    showRememberRule: visibility.get(LINK_ROUTING_REMEMBER_RULE) !== "hidden",
  };
}
