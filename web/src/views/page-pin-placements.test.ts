import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../lib/ui-placements-wire";
import {
  NAVIGATION_PAGE_PIN_REGION,
  NAVIGATION_PIN_TO_SIDEBAR,
  pagePinPlacementBinding,
  projectPagePin,
} from "./page-pin-placements";

function makePlacements(
  entries: Array<{ id: string; visibility: "pinned" | "hidden" | "more"; hosts?: ("web" | "ios")[] }>,
  scope = "web:regular",
): PublicPlacements {
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "default", manager_id: uIPlacementManagerID("assistant") },
      revision: uIPlacementRevision("r1"),
      baseline: [],
      overrides: [],
    },
    recommendation: { digest: "d1", baseline: [] },
    effective: [{
      scope: uIPlacementScope(scope),
      region_id: uIPlacementRegionID(NAVIGATION_PAGE_PIN_REGION),
      entries: entries.map((e) => ({
        id: uIPlacementID(e.id),
        visibility: e.visibility,
        binding: { hosts: e.hosts ?? ["web"] },
      })),
    }],
  };
}

describe("page-pin placements", () => {
  it("keeps immutable released fallback hidden and reveals when projected pinned for Web", () => {
    expect(pagePinPlacementBinding.entries).toEqual({
      [NAVIGATION_PIN_TO_SIDEBAR]: { defaultVisibility: "hidden" },
    });
    expect(projectPagePin(undefined, "regular")).toEqual({ showPin: false });
    expect(projectPagePin(undefined, "compact")).toEqual({ showPin: false });
    expect(projectPagePin(makePlacements([]), "regular")).toEqual({ showPin: false });
    expect(projectPagePin(makePlacements([{ id: NAVIGATION_PIN_TO_SIDEBAR, visibility: "pinned" }]), "regular")).toEqual({ showPin: true });
    expect(projectPagePin(makePlacements([{ id: NAVIGATION_PIN_TO_SIDEBAR, visibility: "pinned" }], "web:compact"), "compact")).toEqual({ showPin: true });
    expect(projectPagePin(makePlacements([{ id: NAVIGATION_PIN_TO_SIDEBAR, visibility: "pinned", hosts: ["ios"] }]), "regular")).toEqual({ showPin: false });
    expect(projectPagePin(makePlacements([{ id: NAVIGATION_PIN_TO_SIDEBAR, visibility: "pinned" }], "web:regular"), "compact")).toEqual({ showPin: false });
  });
});
