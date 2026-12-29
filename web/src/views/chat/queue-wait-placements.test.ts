import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementBucket } from "../../lib/ui-placements-wire";
import {
  QUEUE_VIEW_OUTPUT,
  QUEUE_WAIT_REGION,
  projectQueueWait,
  queueWaitPlacementBinding,
} from "./queue-wait-placements";

function bucket(scope: "web:compact" | "web:regular", visibility: "hidden" | "pinned" | "more"): UIPlacementBucket {
  return {
    scope,
    region_id: QUEUE_WAIT_REGION,
    entries: [{ id: QUEUE_VIEW_OUTPUT, visibility, binding: { hosts: ["web"] } }],
  } as unknown as UIPlacementBucket;
}

function placements(regions: UIPlacementBucket[]): PublicPlacements {
  return {
    layout: { baseline: regions, overrides: [] },
    recommendation: { baseline: regions },
  } as unknown as PublicPlacements;
}

function feed(visibility: "hidden" | "pinned" | "more"): PublicPlacements {
  return placements([
    bucket("web:compact", visibility),
    bucket("web:regular", visibility),
  ]);
}

describe("queue wait view-output placements", () => {
  it("declares the entry hidden by default in the typed binding", () => {
    expect(queueWaitPlacementBinding.region).toBe(QUEUE_WAIT_REGION);
    expect(queueWaitPlacementBinding.entries[QUEUE_VIEW_OUTPUT]?.defaultVisibility).toBe("hidden");
  });

  it.each(["compact", "regular"] as const)(
    "keeps the shipped action with no feed or an older hub without the region (%s)",
    (formFactor) => {
      expect(projectQueueWait(undefined, formFactor)).toEqual({ showViewOutput: true });
      expect(projectQueueWait(placements([]), formFactor)).toEqual({ showViewOutput: true });
    },
  );

  it("hides the action when the catalog entry is hidden", () => {
    expect(projectQueueWait(feed("hidden"), "regular")).toEqual({ showViewOutput: false });
    expect(projectQueueWait(feed("hidden"), "compact")).toEqual({ showViewOutput: false });
  });

  it("restores the action when the entry is pinned again", () => {
    expect(projectQueueWait(feed("pinned"), "regular")).toEqual({ showViewOutput: true });
    expect(projectQueueWait(feed("pinned"), "compact")).toEqual({ showViewOutput: true });
  });
});
