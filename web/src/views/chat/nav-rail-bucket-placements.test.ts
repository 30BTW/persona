import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../../lib/ui-placements-wire";
import {
  NAV_RAIL_BUCKET_JUMP,
  NAV_RAIL_BUCKET_REGION,
  NAV_RAIL_BUCKET_RETRY,
  navRailBucketPlacementBinding,
  projectNavRailBucket,
} from "./nav-rail-bucket-placements";

function sheet(entries: Array<{ id: string; visibility: "pinned" | "hidden" | "more"; hosts?: string[] }>, scope = "web:regular"): PublicPlacements {
  return {
    layout: { owner: { kind: "hub_public", hub_scope: "default", manager_id: uIPlacementManagerID("assistant") }, revision: uIPlacementRevision("r1"), baseline: [], overrides: [] },
    recommendation: { digest: "d1", baseline: [] },
    effective: [{
      scope: uIPlacementScope(scope), region_id: uIPlacementRegionID(NAV_RAIL_BUCKET_REGION),
      entries: entries.map((e) => ({ id: uIPlacementID(e.id), visibility: e.visibility, binding: { hosts: (e.hosts ?? ["web"]) as ("web" | "ios")[] } })),
    }],
  };
}

describe("nav-rail-bucket placements", () => {
  it("declares pinned defaults and respects hidden overrides per form factor", () => {
    expect(navRailBucketPlacementBinding.entries).toEqual({
      [NAV_RAIL_BUCKET_JUMP]: { defaultVisibility: "pinned" },
      [NAV_RAIL_BUCKET_RETRY]: { defaultVisibility: "pinned" },
    });
    expect(projectNavRailBucket(undefined, "regular")).toEqual({ jump: true, retry: true });
    expect(projectNavRailBucket(undefined, "compact")).toEqual({ jump: true, retry: true });
    expect(projectNavRailBucket(sheet([]), "regular")).toEqual({ jump: true, retry: true });
    expect(projectNavRailBucket(sheet([{ id: NAV_RAIL_BUCKET_JUMP, visibility: "hidden" }]), "regular")).toEqual({ jump: false, retry: true });
    expect(projectNavRailBucket(sheet([{ id: NAV_RAIL_BUCKET_RETRY, visibility: "hidden" }]), "regular")).toEqual({ jump: true, retry: false });
    expect(projectNavRailBucket(sheet([{ id: NAV_RAIL_BUCKET_JUMP, visibility: "hidden", hosts: ["ios"] }]), "regular").jump).toBe(true);
    expect(projectNavRailBucket(sheet([{ id: NAV_RAIL_BUCKET_JUMP, visibility: "hidden" }], "web:regular"), "compact").jump).toBe(true);
  });
});
