import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  parseUIPlacementVisibility,
  UIPLACEMENT_OP_OPS,
  type UIPlacementBucket,
  type UIPlacementInvalidation,
  type UIPlacementLayout,
  type UIPlacementPatch,
  type UIPlacementReceipt,
  type UIPlacementRejection,
  type UIPlacementScope,
} from "./ui-placements-wire";

function fixture<T>(file: string): T[] {
  return JSON.parse(readFileSync(new URL(`../../../spec/fixtures/ui-placements/${file}.json`, import.meta.url), "utf8")).cases;
}

type WireCase = {
  name: string;
  input: { patch: UIPlacementPatch };
  expected: {
    receipt: UIPlacementReceipt;
    invalidation: UIPlacementInvalidation;
    rejection: UIPlacementRejection;
  };
};

type UpgradeCase = {
  name: string;
  expected: {
    views: { host: string; scope: UIPlacementScope; projection: UIPlacementBucket[]; visible: unknown[] }[];
  };
};

describe("optional UI placements", () => {
  it.each(fixture<WireCase>("wire"))("reads all named operations and the canonical outcome for $name", ({ input, expected }) => {
    expect(input.patch.operations.map(({ op }) => op)).toEqual(UIPLACEMENT_OP_OPS);
    const zero = input.patch.operations.find((op) => op.op === "set_limit");
    expect(zero?.limit).toBe(0);
    expect(expected.receipt.layout.revision).toBe(expected.invalidation.revision);
    expect(expected.receipt.layout.owner).toEqual(expected.invalidation.owner);
    const editedScopes = input.patch.operations.flatMap((operation) =>
      operation.op === "adopt_recommendation"
        ? operation.confirmed.map(({ target }) => target.scope)
        : [operation.target.scope],
    );
    expect(new Set(expected.invalidation.scopes)).toEqual(new Set(editedScopes));
    expect(expected.rejection).toEqual({ code: "revision_conflict", reread: true });
  });

  it.each(fixture<UpgradeCase>("upgrades"))("renders the frozen projection for $name", ({ expected }) => {
    for (const { host, scope, projection, visible } of expected.views) {
      // The Host claims its own implementations from the server's projection.
      const entries = projection.filter((bucket) => bucket.scope === scope).flatMap((bucket) =>
        (bucket.entries ?? []).flatMap((entry) => {
          const visibility = parseUIPlacementVisibility(entry.visibility ?? "");
          if (!entry.binding?.hosts.includes(host) || typeof visibility !== "string" || visibility === "hidden") return [];
          return [{ region_id: bucket.region_id, id: entry.id, visibility, group: entry.binding.group, variant: bucket.variant }];
        }),
      );
      expect(entries).toEqual(visible);
    }
  });

  it("a writer with the original fields sends only the selected leaves of a newer layout", () => {
    type OriginalWriterCase = {
      name: string;
      input: { layout: UIPlacementLayout; steps: { request: UIPlacementPatch }[] };
    };
    const selected = fixture<OriginalWriterCase>("writes").find(({ name }) => name === "original_writer_keeps_newer_unknown_leaves");
    expect(selected).toBeDefined();
    const { layout, steps } = selected!.input;
    const region = layout.overrides[0];
    const [known, future] = region.entries!;
    const [set, move] = steps[0].request.operations;
    expect(parseUIPlacementVisibility(future.visibility!)).toEqual({ unknown: "glance" });
    if (set.op !== "set_visibility" || move.op !== "move_before") throw new Error("expected two original leaf operations");
    const { kind, hub_scope, manager_id } = layout.owner;
    const target = { id: known.id, scope: region.scope, region_id: region.region_id };
    const request: UIPlacementPatch = {
      owner: { kind, hub_scope, manager_id },
      revision: layout.revision,
      operations: [
        { op: "set_visibility", target, visibility: set.visibility },
        { op: "move_before", target, before_id: move.before_id },
      ],
    };
    expect(JSON.parse(JSON.stringify(request))).toEqual(steps[0].request);
  });
});
