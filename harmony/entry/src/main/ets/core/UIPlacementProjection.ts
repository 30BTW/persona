import { parseUIPlacementVisibility } from '../models/UIPlacementsWire';
import type { UIPlacementBucket, UIPlacementEntry, UIPlacementID, UIPlacementLayout,
  UIPlacementRecommendation, UIPlacementRegionID, UIPlacementVariantID } from '../models/UIPlacementsWire';

export type UIPlacementFormFactor = 'compact' | 'regular';

export function harmonyPlacementScope(formFactor: UIPlacementFormFactor): string {
  return 'harmony:' + formFactor;
}

export interface UIPlacementRegion {
  id: UIPlacementRegionID;
  entries: readonly UIPlacementID[];
  variants: readonly UIPlacementVariantID[];
}

function layers(sheet: readonly UIPlacementBucket[], region: UIPlacementRegionID, scopes: readonly string[]): UIPlacementBucket[] {
  const result: UIPlacementBucket[] = [];
  for (const scope of scopes) {
    const layer = sheet.find((bucket: UIPlacementBucket) => bucket?.scope === scope && bucket.region_id === region);
    if (layer) result.push(layer);
  }
  return result;
}

function combine(region: UIPlacementRegion, scope: string, buckets: UIPlacementBucket[]): UIPlacementBucket {
  const byId = new Map<UIPlacementID, UIPlacementEntry>();
  const result: UIPlacementBucket = { region_id: region.id, scope, entries: [] };
  for (const bucket of buckets) {
    for (const entry of Array.isArray(bucket.entries) ? bucket.entries : []) {
      if (!entry || !region.entries.includes(entry.id)) continue;
      let accepted = byId.get(entry.id);
      if (!accepted) {
        accepted = { id: entry.id };
        byId.set(entry.id, accepted);
      }
      if (Array.isArray(entry.binding?.hosts)) accepted.binding = entry.binding;
      if (entry.visibility !== undefined) {
        const visibility = parseUIPlacementVisibility(entry.visibility);
        if (typeof visibility === 'string') accepted.visibility = visibility;
      }
    }
    if (bucket.limit !== undefined && Number.isInteger(bucket.limit) && bucket.limit >= 0) result.limit = bucket.limit;
    if (bucket.variant !== undefined && region.variants.includes(bucket.variant)) result.variant = bucket.variant;
  }

  let entries = Array.from(byId.values());
  // Apply each partial order once all layers have supplied their entries. Unnamed entries keep their positions.
  for (const bucket of buckets) {
    if (!Array.isArray(bucket.order)) continue;
    const ranked = new Set(bucket.order.filter((id: UIPlacementID) => byId.has(id)));
    const ordered = Array.from(ranked, (id: UIPlacementID) => byId.get(id)!);
    let index = 0;
    entries = entries.map((entry: UIPlacementEntry) => ranked.has(entry.id) ? ordered[index++] : entry);
  }
  result.entries = entries;
  return result;
}

export function resolveUIPlacementBuckets(region: UIPlacementRegion, formFactor: UIPlacementFormFactor,
  baseline: readonly UIPlacementBucket[], overrides: readonly UIPlacementBucket[] = []): UIPlacementBucket {
  const clientScope = harmonyPlacementScope(formFactor);
  const scopes = ['global', formFactor, clientScope];
  return combine(region, clientScope, [
    ...layers(baseline, region.id, scopes),
    ...layers(overrides, region.id, scopes),
  ]);
}

/** The recommendation supplies current availability. Presentation leaves come from the accepted layout. */
export function projectUIPlacements(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
  region: UIPlacementRegion, formFactor: UIPlacementFormFactor): UIPlacementBucket {
  const accepted = resolveUIPlacementBuckets(region, formFactor, layout.baseline, layout.overrides);
  const active = resolveUIPlacementBuckets(region, formFactor, recommendation.baseline);
  const entries: UIPlacementEntry[] = [];
  for (const entry of accepted.entries ?? []) {
    const binding = entry.binding;
    if (!entry.visibility || !binding?.hosts.includes('harmony')) continue;
    const available = active.entries?.find((candidate: UIPlacementEntry) => candidate.id === entry.id);
    if (!available?.binding?.hosts.includes('harmony')) continue;
    entries.push({ id: entry.id, visibility: entry.visibility, binding: { group: binding.group, hosts: ['harmony'] } });
  }
  accepted.entries = entries;
  return accepted;
}
