import { describe, expect, it } from "vitest";
import { effectiveTimelineForFormFactor, effectiveTimelineForScope } from "./ui-placements-legacy-compat";
import { timelineFoldClasses, timelinePolicyFingerprint, timelineReadPolicy } from "./timeline-policy";
import { TIMELINE_ENTRY_CLASSES } from "./assistant-timeline-wire";
import { uIPlacementManagerID, uIPlacementScope, type UIPlacementTimelineBucket, type UIPlacementTimelineClassID } from "./ui-placements-wire";

const bucket = (scope: string, classes: UIPlacementTimelineClassID[] = ["patrol_followup", "mode_change"]): UIPlacementTimelineBucket => ({
  scope: uIPlacementScope(scope),
  entries: classes.map((class_id) => ({ class_id, position: "inside" as const })),
  initial_disclosure: "collapsed",
  grouping: "same_class",
  style: "compact",
});

describe("effective timeline scope selection", () => {
  const effective = [bucket("global"), bucket("regular"), bucket("web:regular"), bucket("compact"), bucket("web:compact")];

  it("uses the exact client/form-factor/global priority and never merges layers", () => {
    expect(effectiveTimelineForFormFactor(effective, "regular")?.scope).toBe("web:regular");
    expect(effectiveTimelineForFormFactor(effective, "compact")?.scope).toBe("web:compact");
    expect(effectiveTimelineForFormFactor([bucket("global"), bucket("regular")], "regular")?.scope).toBe("regular");
    expect(effectiveTimelineForFormFactor([bucket("global")], "compact")?.scope).toBe("global");
    expect(effectiveTimelineForFormFactor(undefined, "regular")).toBeUndefined();
    expect(effectiveTimelineForScope(effective, "web:regular")?.scope).toBe("web:regular");
    expect(effectiveTimelineForScope(effective, "web:unknown")).toBeUndefined();
  });
});

describe("timeline read policy", () => {
  it("derives a stable sorted fold_classes list only for known inside classes", () => {
    const value = bucket("web:regular", ["mode_change", "patrol_followup"]);
    value.entries = [
      { class_id: "mode_change", position: "inside" },
      { class_id: "patrol_followup", position: "inside" },
      { class_id: "device_handoff", position: "outside" },
      { class_id: "future_class" as never, position: "inside" },
    ];
    expect(timelineFoldClasses(value)).toBe("mode_change,patrol_followup");
    expect(timelineFoldClasses(undefined)).toBe("");
  });

  it("derives the query from the wire class parser and always keeps protected/unknown outside", () => {
    const movable = TIMELINE_ENTRY_CLASSES.filter((id) => id !== "protected" && id !== "unknown");
    const inside = (class_id: string) => ({ class_id: class_id as UIPlacementTimelineClassID, position: "inside" as const });
    const value = bucket("web:regular", []);
    value.entries = [
      ...TIMELINE_ENTRY_CLASSES.map((class_id) => inside(class_id)),
      inside("future_class"),
    ];
    const expected = [...movable].sort().join(",");
    expect(timelineFoldClasses(value)).toBe(expected);
    expect(timelineFoldClasses(value).split(",")).not.toContain("protected");
    expect(timelineFoldClasses(value).split(",")).not.toContain("unknown");
    expect(timelineFoldClasses(value).split(",")).not.toContain("future_class");

    const onlyLocked = bucket("web:regular", []);
    onlyLocked.entries = [inside("protected"), inside("unknown")];
    expect(timelineFoldClasses(onlyLocked)).toBe("");
  });

  it("fingerprints owner, view and every effective presentation leaf independent of entry order", () => {
    const owner = { kind: "hub_public" as const, hub_scope: "hub-a", manager_id: uIPlacementManagerID("owner") };
    const a = bucket("web:regular");
    const b = { ...a, entries: [...a.entries!].reverse() };
    expect(timelinePolicyFingerprint(a, owner, true)).toBe(timelinePolicyFingerprint(b, owner, true));
    expect(timelinePolicyFingerprint(a, owner, false)).not.toBe(timelinePolicyFingerprint(a, owner, true));
    expect(timelinePolicyFingerprint({ ...a, grouping: "adjacent" }, owner, true))
      .not.toBe(timelinePolicyFingerprint(a, owner, true));
    expect(timelineReadPolicy([a], "regular", owner, true)).toMatchObject({ foldClasses: "mode_change,patrol_followup" });
    const policy = timelineReadPolicy([a], "regular", owner, true)!;
    expect([...policy.insideClasses].sort()).toEqual(["mode_change", "patrol_followup"]);
    expect(policy.inside([{ id: "missing-metadata" }]).size).toBe(0);
  });

  it("fingerprints class/position pairs in class order independent of entry order", () => {
    const a = bucket("web:regular", ["mode_change", "patrol_followup"]);
    const b = { ...a, entries: [...a.entries!].reverse() };
    expect(timelinePolicyFingerprint(a)).toBe(timelinePolicyFingerprint(b));
    const expected = JSON.stringify([
      "", "", "layout", "web:regular", "collapsed", "same_class", "compact",
      [["mode_change", "inside"], ["patrol_followup", "inside"]],
    ]);
    expect(timelinePolicyFingerprint(a)).toBe(expected);
  });
});
