// Lazy-loaded by ChatView once an effective timeline exists. This chunk deliberately imports no runtime binding from
// an eager first-screen module: a new cross-chunk export name can move every minified import in the first screen.
import type { UIPlacementFormFactor } from "./ui-placements-projection";
import type {
  UIPlacementOwnerRef,
  UIPlacementTimelineBucket,
} from "./ui-placements-wire";
import { parseTimelineEntryClass, type TimelineEntryClass } from "./assistant-timeline-wire";
import { projectTimeline } from "./timeline-projection";

function exactScope(effective: readonly UIPlacementTimelineBucket[] | undefined, scope: string) {
  return Array.isArray(effective) ? effective.find((bucket) => bucket?.scope === scope) : undefined;
}

/** Exact already-resolved scope selection: Web never repeats the core inheritance merge. */
export function effectiveTimelineForFormFactor(
  effective: readonly UIPlacementTimelineBucket[] | undefined,
  formFactor: UIPlacementFormFactor,
): UIPlacementTimelineBucket | undefined {
  for (const scope of [`web:${formFactor}`, formFactor, "global"]) {
    const bucket = exactScope(effective, scope);
    if (bucket) return bucket;
  }
  return undefined;
}

function timelineInsideClasses(bucket: UIPlacementTimelineBucket | undefined): Set<TimelineEntryClass> {
  const classes = new Set<TimelineEntryClass>();
  if (!bucket || !Array.isArray(bucket.entries)) return classes;
  for (const entry of bucket.entries) {
    if (entry?.position !== "inside") continue;
    const parsed = parseTimelineEntryClass(entry.class_id);
    if (typeof parsed === "string" && parsed !== "protected" && parsed !== "unknown") classes.add(parsed);
  }
  return classes;
}

/** Stable server query order: only movable classes known to this app with position=inside. */
export function timelineFoldClasses(bucket: UIPlacementTimelineBucket | undefined): string {
  return [...timelineInsideClasses(bucket)].sort().join(",");
}

/** Query and presentation identity used to fence cached transcript pages and grouped projections. */
export function timelinePolicyFingerprint(
  bucket: UIPlacementTimelineBucket,
  owner?: Pick<UIPlacementOwnerRef, "hub_scope" | "manager_id">,
  entryView = false,
): string {
  const positions = (Array.isArray(bucket.entries) ? bucket.entries : [])
    .map((entry) => [entry.class_id, entry.position ?? ""])
    .sort((a, b) => a[0].localeCompare(b[0]));
  return JSON.stringify([
    owner?.hub_scope ?? "", owner?.manager_id ?? "", entryView ? "entry" : "layout", bucket.scope,
    bucket.initial_disclosure ?? "", bucket.grouping ?? "", bucket.style ?? "", positions,
  ]);
}

export interface TimelineReadPolicy {
  bucket: UIPlacementTimelineBucket;
  foldClasses: string;
  insideClasses: ReadonlySet<TimelineEntryClass>;
  key: string;
  /** Fail-visible ids allowed to leave the main feed lane under this policy. */
  inside(items: readonly { id: string; timeline?: unknown }[]): Set<string>;
}

export function timelineReadPolicy(
  effective: readonly UIPlacementTimelineBucket[] | undefined,
  formFactor: UIPlacementFormFactor,
  owner?: Pick<UIPlacementOwnerRef, "hub_scope" | "manager_id">,
  entryView = false,
): TimelineReadPolicy | undefined {
  const bucket = effectiveTimelineForFormFactor(effective, formFactor);
  if (!bucket) return undefined;
  const insideClasses = timelineInsideClasses(bucket);
  return {
    bucket,
    foldClasses: [...insideClasses].sort().join(","),
    insideClasses,
    key: timelinePolicyFingerprint(bucket, owner, entryView),
    inside(items) {
      const projection = projectTimeline(
        items.map((item) => ({ key: item.id, meta: item.timeline })), bucket,
      );
      return new Set(projection.entries.filter((entry) => entry.disposition === "inside").map((entry) => entry.key));
    },
  };
}
