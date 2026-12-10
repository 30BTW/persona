import type { UIPlacementLayout, UIPlacementOwnerRef, UIPlacementRecommendation } from '../models/UIPlacementsWire';

export const UI_PLACEMENTS_FEATURE: string = 'ui_placements_v1';

export interface PublicUIPlacementRead {
  layout: UIPlacementLayout;
  recommendation: UIPlacementRecommendation;
}

export interface PublicUIPlacementAccess {
  owner: UIPlacementOwnerRef;
  available: boolean;
}

export function publicPlacementOwner(raw: Object | undefined): UIPlacementOwnerRef | undefined {
  const owner = raw as UIPlacementOwnerRef | undefined;
  return owner?.kind === 'hub_public' && typeof owner.hub_scope === 'string' && !!owner.hub_scope &&
    typeof owner.manager_id === 'string' && !!owner.manager_id ? owner : undefined;
}

export function samePlacementOwner(left: UIPlacementOwnerRef, right: UIPlacementOwnerRef): boolean {
  return left.hub_scope === right.hub_scope && left.manager_id === right.manager_id;
}

// An older Hub has no owner identity. A current Hub names its owner even when reads are offline.
export function publicPlacementAccess(hello: Record<string, Object>, hubScope: string): PublicUIPlacementAccess | undefined {
  const owner = publicPlacementOwner(hello['ui_placements_owner']);
  if (!owner || owner.hub_scope !== hubScope || hello['hub_id'] !== hubScope) return undefined;
  const features = hello['features'];
  return { owner, available: Array.isArray(features) && features.includes(UI_PLACEMENTS_FEATURE) };
}

export function decodePublicPlacementLayout(raw: Record<string, Object> | undefined, expected: UIPlacementOwnerRef): UIPlacementLayout | undefined {
  const layout = raw?.['layout'] as UIPlacementLayout | undefined;
  const owner = publicPlacementOwner(layout?.owner);
  if (!layout || !owner || !samePlacementOwner(owner, expected) ||
    typeof layout.revision !== 'string' || !layout.revision || !Array.isArray(layout.baseline) ||
    !Array.isArray(layout.overrides)) return undefined;
  return layout;
}

export function decodePublicPlacementRead(raw: Record<string, Object> | undefined, expected: UIPlacementOwnerRef): PublicUIPlacementRead | undefined {
  const layout = decodePublicPlacementLayout(raw, expected);
  const recommendation = raw?.['recommendation'] as UIPlacementRecommendation | undefined;
  if (!layout || !recommendation || !Array.isArray(recommendation.baseline)) return undefined;
  return { layout, recommendation };
}
