import { onTestFinished, vi } from "vitest";
import * as client from "../lib/ui-placements-client";
import { WEB_UI_PLACEMENTS_RELEASED } from "../lib/ui-placements-released.gen";
import {
  uIPlacementEntryVariantID, uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope, uIPlacementSlotID,
  type UIPlacementBucket, type UIPlacementVisibility,
} from "../lib/ui-placements-wire";

type Placed = UIPlacementVisibility | { visibility?: UIPlacementVisibility; slot?: string; variant?: string };

const regionOf = new Map(Object.entries(WEB_UI_PLACEMENTS_RELEASED).flatMap(([region, scopes]) =>
  Object.values(scopes).flatMap((released) => released.entries.map(({ id }) => [id, region] as [string, string]))));

/** A person who placed exactly these entries, on both widths. All others stay as released. */
export function placedEntries(placed: Readonly<Record<string, Placed>>): client.PublicPlacements {
  const effective = ["web:regular", "web:compact"].flatMap((scope) => {
    const buckets = new Map<string, UIPlacementBucket>();
    for (const [id, value] of Object.entries(placed)) {
      const region = regionOf.get(id);
      if (!region) throw new Error(`${id} is not a public placement`);
      const { visibility = "pinned", slot, variant } = typeof value === "string" ? { visibility: value } : value;
      const bucket = buckets.get(region) ?? { scope: uIPlacementScope(scope), region_id: uIPlacementRegionID(region), entries: [] };
      buckets.set(region, bucket);
      bucket.entries!.push({
        id: uIPlacementID(id), visibility, binding: { hosts: ["web"] },
        ...(slot ? { slot: uIPlacementSlotID(slot) } : {}),
        ...(variant ? { variant: uIPlacementEntryVariantID(variant) } : {}),
      });
    }
    return [...buckets.values()];
  });
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test-hub", manager_id: uIPlacementManagerID("assistant") },
      revision: uIPlacementRevision("placed"), baseline: [], overrides: [],
    },
    recommendation: { digest: "test", baseline: [] },
    effective,
  };
}

export function placeEntries(placed: Readonly<Record<string, Placed>>) {
  const reader = vi.spyOn(client, "usePublicUIPlacements").mockReturnValue(placedEntries(placed));
  onTestFinished(() => reader.mockRestore());
  return reader;
}

/** The whole status bar below the composer, which Standard leaves empty. */
export const FULL_STATUS_BAR: Readonly<Record<string, Placed>> = {
  "core/composer.status-workspace": { slot: "bottom-bar", variant: "workspace-branch" },
  "core/composer.context-meter": { slot: "bottom-bar", variant: "bar" },
  "core/composer.status-source": { slot: "bottom-bar", variant: "label" },
  "core/composer.status-quota": { slot: "bottom-bar", variant: "summary" },
};

/** Every group of the task tray. Standard leaves out Parked, Finished, Wrap-up and Summary. */
export const FULL_TASK_TRAY: Readonly<Record<string, Placed>> = Object.fromEntries(
  ["bar", "needs", "running", "verify", "parked", "review", "finished", "wrapup", "summary"]
    .map((group) => [`core/conversation.task-tray-${group}`, "pinned" as const]));

/** A sidebar with everything Standard leaves out: status counts, origin and direction marks, the pinned chip, History and
 *  the last activity in the hover card. While the layout is `readOnly`, this browser's own count and row settings hold. */
export function showFullSidebar(readOnly?: client.PublicPlacementReadOnlyReason) {
  placeEntries(Object.fromEntries([
    "conversation-status-counts", "conversation-row-origin", "conversation-row-direction-badge", "hover-activity",
    "sidebar-agents-pinned-chip", "sidebar-history",
  ].map((entry) => [`core/navigation.${entry}`, "pinned" as const])));
  const reason = vi.spyOn(client, "usePublicUIPlacementsReadOnly").mockReturnValue(readOnly);
  onTestFinished(() => reason.mockRestore());
}
