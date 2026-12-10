import { acceptedPlacementOrder, projectUIPlacements, scopeLayers } from "./ui-placements-projection";
import type {
  UIPlacementAdoptRecommendation, UIPlacementBucket, UIPlacementConfirmation, UIPlacementID, UIPlacementLayout,
  UIPlacementLeaf, UIPlacementOp, UIPlacementRecommendation, UIPlacementRegionID, UIPlacementScope, UIPlacementTarget,
} from "./ui-placements-wire";

type LocalTarget = Omit<UIPlacementTarget, "scope">;
type ScopedEdit<Op extends UIPlacementOp> =
  Op extends UIPlacementAdoptRecommendation
    ? Omit<Op, "confirmed"> & { confirmed: readonly (Omit<UIPlacementConfirmation, "target"> & { target: LocalTarget })[] }
    : Op extends { target: UIPlacementTarget }
      ? Omit<Op, "target"> & { target: LocalTarget }
      : never;

/** The writer supplies the selected scope to every target in the atomic batch. */
export type UIPlacementEdit = ScopedEdit<UIPlacementOp>;

export function scopePlacementEdit(edit: UIPlacementEdit, scope: UIPlacementScope): UIPlacementOp {
  if (edit.op === "adopt_recommendation") {
    return { ...edit, confirmed: edit.confirmed.map((row) => ({ ...row, target: { ...row.target, scope } })) };
  }
  return { ...edit, target: { ...edit.target, scope } };
}

type CanonicalState = { layout: UIPlacementLayout; recommendation: UIPlacementRecommendation };

/** Copy selected entries present in both scopes and defined styles available in the destination. Moves preserve the
 * relative order of entries outside the selection. */
export function copyUIPlacementRegion(
  state: CanonicalState,
  { region_id, from, to, entryIDs }: {
    region_id: UIPlacementRegionID;
    from: UIPlacementScope;
    to: UIPlacementScope;
    entryIDs: readonly UIPlacementID[];
  },
): { scope: UIPlacementScope; operations: UIPlacementEdit[] } {
  const operations: UIPlacementEdit[] = [];
  const forScope = (scope: UIPlacementScope) =>
    projectUIPlacements(state.layout, state.recommendation, scope).find((bucket) => bucket.region_id === region_id);
  const source = forScope(from);
  const destination = forScope(to);
  const scopes = scopeLayers(to);
  const recommended = scopes.flatMap((scope) => state.recommendation.baseline
    .filter((bucket) => bucket.region_id === region_id && bucket.scope === scope));
  if (!source || !destination || !recommended.length) return { scope: to, operations };

  const destinationEntries = new Map(destination.entries?.map((entry) => [entry.id, entry]));
  const selected = new Set(entryIDs);
  const entries = (source.entries ?? []).filter(({ id }) => selected.has(id) && destinationEntries.has(id));
  for (const { id, visibility } of entries) {
    if (visibility !== undefined && visibility !== destinationEntries.get(id)?.visibility) {
      operations.push({ op: "set_visibility", target: { region_id, id }, visibility });
    }
  }
  if (source.limit !== undefined && source.limit !== destination.limit) {
    operations.push({ op: "set_limit", target: { region_id }, limit: source.limit });
  }
  const variant = source.variant;
  if (variant !== undefined && variant !== destination.variant) {
    const defaultVariant = recommended.findLast((bucket) => bucket.variant !== undefined)?.variant;
    const offered = state.recommendation.variant_choices?.some((choice) =>
      choice.region_id === region_id && scopes.includes(choice.scope) && choice.variants.includes(variant));
    if (variant === defaultVariant || offered) operations.push({ op: "set_variant", target: { region_id }, variant });
  }

  const desiredOrder = entries.map(({ id }) => id);
  const common = new Set(desiredOrder);
  const currentOrder = [...destinationEntries.keys()].filter((id) => common.has(id));
  // Place the suffix first so that each anchor already precedes the entries that should follow it.
  for (let i = desiredOrder.length - 2; i >= 0; i--) {
    const id = desiredOrder[i];
    const before_id = desiredOrder[i + 1];
    const index = currentOrder.indexOf(id);
    if (currentOrder[index + 1] === before_id) continue;
    currentOrder.splice(index, 1);
    currentOrder.splice(currentOrder.indexOf(before_id), 0, id);
    operations.push({ op: "move_before", target: { region_id, id }, before_id });
  }
  return { scope: to, operations };
}

type LeafEdit = Exclude<UIPlacementOp, UIPlacementAdoptRecommendation>;
const editedLeaf = {
  set_visibility: "visibility", move_before: "order", set_limit: "limit", set_variant: "variant",
} as const satisfies Record<Exclude<LeafEdit["op"], "clear_override">, UIPlacementLeaf>;

function observedLeaf(state: CanonicalState, edit: LeafEdit) {
  const { scope, region_id, id } = edit.target;
  const scopes = scopeLayers(scope);
  const atScope = (sheet: UIPlacementBucket[]) => scopes.map((layer) =>
    sheet.find((bucket) => bucket.scope === layer && bucket.region_id === region_id));
  const overrides = atScope(state.layout.overrides);
  const layers = [...atScope(state.layout.baseline), ...overrides];
  const available = atScope(state.recommendation.baseline);
  const binding = (buckets: typeof layers, entryID: UIPlacementID) => {
    const value = buckets.flatMap((bucket) => bucket?.entries ?? [])
      .findLast((entry) => entry.id === entryID && entry.binding)?.binding;
    return value && [value.group, value.hosts];
  };
  const entryBinding = id === undefined ? undefined : [binding(layers, id), binding(available, id)];
  const anchor = edit.op === "move_before"
    ? [binding(layers, edit.before_id), binding(available, edit.before_id)]
    : undefined;
  const leaf = edit.op === "clear_override" ? edit.leaf : editedLeaf[edit.op];
  let values;
  if (leaf === "order") {
    const buckets = layers.filter((bucket) => bucket !== undefined);
    const ids = buckets.flatMap((bucket) => bucket.entries?.map((entry) => entry.id) ?? []);
    values = [acceptedPlacementOrder(ids, buckets), overrides.at(-1)?.order ?? []];
  } else if (leaf === "visibility") {
    values = layers.map((bucket) => bucket?.entries?.find((entry) => entry.id === id)?.visibility);
  } else if (leaf === "limit" || leaf === "variant") {
    values = layers.map((bucket) => bucket?.[leaf]);
  }
  // Distinguish an explicit override from inheritance. A move needs a still accepted and registered anchor.
  return { values: JSON.stringify([values, entryBinding, anchor]), anchorAvailable: anchor?.every(Boolean) ?? true };
}

export function canReplayPlacementEdits(previous: CanonicalState, latest: CanonicalState, operations: readonly UIPlacementOp[]) {
  return operations.every((edit) => {
    if (edit.op === "adopt_recommendation") return false;
    const before = observedLeaf(previous, edit);
    const now = observedLeaf(latest, edit);
    return before.anchorAvailable && now.anchorAvailable && before.values === now.values;
  });
}
