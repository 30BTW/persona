// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { buildResetTimelineScopeOps } from "../../../lib/ui-placements-edits";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import {
  uIPlacementManagerID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementTimelineBucket,
} from "../../../lib/ui-placements-wire";
import { buildSingleEditUndo, type LayoutHistoryOwner } from "../interface-layout-history";
import { extractLeafChangesFromOps } from "./useWorkbenchPersistence";

const scope = uIPlacementScope("web:regular");
const owner: LayoutHistoryOwner = { kind: "hub_public", managerId: "m-owner" };

function snapshotWithTimeline(overrides: UIPlacementTimelineBucket[]): PublicPlacements {
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "hub-test", manager_id: uIPlacementManagerID("m-owner") },
      revision: uIPlacementRevision("rev-1"),
      baseline: [],
      overrides: [],
      timeline: { adopted: true, baseline: [], overrides },
    },
    recommendation: {
      digest: "digest-1",
      baseline: [],
      timeline: {
        catalog: [
          { class_id: "patrol_followup", hosts: ["web"], default_position: "inside" },
          { class_id: "mode_change", hosts: ["web"], default_position: "outside" },
        ],
        baseline: [],
        disclosures: ["collapsed", "expanded"],
        groupings: ["adjacent", "same_class", "single"],
        styles: ["compact", "card"],
      },
    },
  };
}

describe("timeline single-edit undo", () => {
  it("clears leaves that had no explicit override when a position and scene edit is undone", () => {
    const snapshot = snapshotWithTimeline([]);
    const changes = extractLeafChangesFromOps(snapshot, scope, [
      { op: "set_timeline_position", scope, class_id: "patrol_followup", position: "outside" },
      {
        op: "set_timeline_scene",
        scope,
        initial_disclosure: "expanded",
        grouping: "same_class",
        style: "card",
      },
    ]);
    expect(changes).toEqual([
      {
        target: { class_id: "patrol_followup" },
        leaf: "timeline_position",
        before: null,
        after: "outside",
      },
      { target: { field: "initial_disclosure" }, leaf: "timeline_scene", before: null, after: "expanded" },
      { target: { field: "grouping" }, leaf: "timeline_scene", before: null, after: "same_class" },
      { target: { field: "style" }, leaf: "timeline_scene", before: null, after: "card" },
    ]);
    expect(buildSingleEditUndo(scope, owner, changes).operations).toEqual([
      { op: "clear_timeline_override", leaf: "position", class_id: "patrol_followup" },
      { op: "clear_timeline_override", leaf: "initial_disclosure" },
      { op: "clear_timeline_override", leaf: "grouping" },
      { op: "clear_timeline_override", leaf: "style" },
    ]);
  });

  it("restores the explicit values before position and scene clears", () => {
    const snapshot = snapshotWithTimeline([{
      scope,
      entries: [{ class_id: "patrol_followup", position: "inside" }],
      initial_disclosure: "collapsed",
      grouping: "adjacent",
      style: "compact",
    }]);
    const changes = extractLeafChangesFromOps(snapshot, scope, [
      { op: "clear_timeline_override", scope, leaf: "position", class_id: "patrol_followup" },
      { op: "clear_timeline_override", scope, leaf: "initial_disclosure" },
      { op: "clear_timeline_override", scope, leaf: "grouping" },
      { op: "clear_timeline_override", scope, leaf: "style" },
    ]);
    expect(buildSingleEditUndo(scope, owner, changes).operations).toEqual([
      { op: "set_timeline_position", class_id: "patrol_followup", position: "inside" },
      { op: "set_timeline_scene", initial_disclosure: "collapsed" },
      { op: "set_timeline_scene", grouping: "adjacent" },
      { op: "set_timeline_scene", style: "compact" },
    ]);
  });

  it("builds one undo batch for a whole-scope reset and still excludes protected baseline adoption", () => {
    const snapshot = snapshotWithTimeline([{
      scope,
      entries: [
        { class_id: "patrol_followup", position: "inside" },
        { class_id: "mode_change", position: "outside" },
      ],
      initial_disclosure: "expanded",
      grouping: "same_class",
      style: "card",
    }]);
    const resetOps = buildResetTimelineScopeOps(snapshot, scope);
    expect(resetOps).toHaveLength(5);
    const changes = extractLeafChangesFromOps(snapshot, scope, resetOps);
    expect(changes).toHaveLength(5);
    expect(buildSingleEditUndo(scope, owner, changes).operations).toEqual([
      { op: "set_timeline_position", class_id: "patrol_followup", position: "inside" },
      { op: "set_timeline_position", class_id: "mode_change", position: "outside" },
      { op: "set_timeline_scene", initial_disclosure: "expanded" },
      { op: "set_timeline_scene", grouping: "same_class" },
      { op: "set_timeline_scene", style: "card" },
    ]);

    expect(extractLeafChangesFromOps(snapshot, scope, [{
      op: "adopt_timeline_baseline",
      revision: snapshot.layout.revision,
      recommendation_digest: snapshot.recommendation.digest,
    }])).toEqual([]);
  });
});
