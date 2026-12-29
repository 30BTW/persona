/** Default freshness window during which a hoisted space model reuses its warm snapshot on space switch. */
export const DEFAULT_SPACE_WARM_TTL_MS = 30_000;

export interface HoistableSpaceModel {
  reset(): void;
}

export interface SpaceHoistIdentity {
  readonly ownerToken: object;
  readonly hubId: string;
  readonly managerId: string;
  readonly demo: boolean;
  readonly scope: string;
  readonly generation: number;
  readonly secondarySignature?: string;
}

/**
 * Computes a deterministic signature of secondary-Hub / directory-owner state and profile-forget epoch.
 * Changes whenever ANY Hub (root or secondary) is forgotten, added/removed from `profiles`, or changes
 * directory-owner scope/generation/connectivity so hoisted multi-Hub models never serve retired secondary data.
 */
export function computeSecondaryHubSignature(
  forgottenEpoch: number,
  ownerEntries: readonly string[],
  profileIds: readonly string[]
): string {
  const epoch = Number.isFinite(forgottenEpoch) ? forgottenEpoch : 0;
  const owners = ownerEntries.slice().sort();
  const profiles = profileIds.filter((id: string): boolean => !!id).sort();
  return JSON.stringify([epoch, owners, profiles]);
}

/**
 * Computes the canonical scope fence key for hoisted space models (`OverviewModel`, `ResourcesModel`).
 * Returns `''` when logged out (`!hubId && !demo`) so unauthenticated / forgotten states never retain cached snapshots.
 */
export function computeSpaceHoistKey(identity: SpaceHoistIdentity): string {
  const hubId = identity.hubId.trim();
  if (!hubId && !identity.demo) {
    return '';
  }
  const gen = Number.isFinite(identity.generation) ? identity.generation : -1;
  return JSON.stringify([hubId, identity.managerId, identity.demo ? 1 : 0, identity.scope, gen, identity.secondarySignature || '']);
}

/**
 * Pure freshness check shared by hoisted `OverviewModel` and `ResourcesModel` instances.
 * Returns `true` only when the snapshot belongs to the exact same `(owner, scope, generation, demo, secondarySignature)`
 * tuple, finished cleanly without errors or incomplete fleet state, is not currently loading, and sits within `ttlMs`.
 */
export function isSpaceModelWarm(
  loadedOwner: object | undefined,
  currentOwner: object,
  loadedScope: string,
  currentScope: string,
  loadedGeneration: number,
  currentGeneration: number,
  loadedDemo: boolean,
  currentDemo: boolean,
  lastLoadedMs: number,
  busy: boolean,
  unhealthy: boolean,
  nowMs: number = Date.now(),
  ttlMs: number = DEFAULT_SPACE_WARM_TTL_MS,
  loadedSecondarySignature: string = '',
  currentSecondarySignature: string = ''
): boolean {
  if (busy || unhealthy) return false;
  if (!loadedOwner || loadedOwner !== currentOwner) return false;
  if (!loadedScope || loadedScope !== currentScope) return false;
  if (loadedGeneration !== currentGeneration || loadedDemo !== currentDemo) return false;
  if (loadedSecondarySignature !== currentSecondarySignature) return false;
  if (!Number.isFinite(lastLoadedMs) || lastLoadedMs <= 0) return false;
  const ageMs = nowMs - lastLoadedMs;
  return ageMs >= 0 && ageMs < ttlMs;
}

/**
 * Scope-fenced hoist container for `OverviewModel` and `ResourcesModel` owned by the root shell (`Index.ets`).
 * Reuses warm instances across space switches within the same `(owner, hubId, managerId, demo, scope, generation)`,
 * and immediately resets + retires prior instances whenever scope, owner, generation, demo mode, or logout changes.
 */
export class SpaceModelHoist<TOverview extends HoistableSpaceModel, TResources extends HoistableSpaceModel> {
  private readonly createOverview: () => TOverview;
  private readonly createResources: () => TResources;
  private currentOverview: TOverview;
  private currentResources: TResources;
  private activeOwner: object | undefined = undefined;
  private activeKey: string = '';
  private retiredTotal: number = 0;
  private epoch: number = 0;

  constructor(createOverview: () => TOverview, createResources: () => TResources) {
    this.createOverview = createOverview;
    this.createResources = createResources;
    this.currentOverview = createOverview();
    this.currentResources = createResources();
  }

  get overviewModel(): TOverview {
    return this.currentOverview;
  }

  get resourcesModel(): TResources {
    return this.currentResources;
  }

  get scopeKey(): string {
    return this.activeKey;
  }

  get retireCount(): number {
    return this.retiredTotal;
  }

  get generationEpoch(): number {
    return this.epoch;
  }

  /**
   * Reconciles the hoisted pair against `identity`.
   * Returns `true` when models were retired/rebound, or `false` when the existing warm instances stay bound.
   */
  reconcile(identity: SpaceHoistIdentity): boolean {
    const nextKey = computeSpaceHoistKey(identity);
    if (!nextKey) {
      if (this.activeKey || this.activeOwner !== undefined) {
        this.retire();
        return true;
      }
      return false;
    }
    if (this.activeOwner === identity.ownerToken && this.activeKey === nextKey) {
      return false;
    }
    if (this.activeKey || this.activeOwner !== undefined) {
      this.currentOverview.reset();
      this.currentResources.reset();
      this.currentOverview = this.createOverview();
      this.currentResources = this.createResources();
      this.retiredTotal++;
      this.epoch++;
    }
    this.activeOwner = identity.ownerToken;
    this.activeKey = nextKey;
    return true;
  }

  /**
   * Immediately resets and replaces both hoisted models (used on logout/forget, scope change, and page teardown).
   */
  retire(): void {
    this.currentOverview.reset();
    this.currentResources.reset();
    this.currentOverview = this.createOverview();
    this.currentResources = this.createResources();
    this.activeOwner = undefined;
    this.activeKey = '';
    this.retiredTotal++;
    this.epoch++;
  }

  overviewFor(identity: SpaceHoistIdentity): TOverview {
    this.reconcile(identity);
    return this.currentOverview;
  }

  resourcesFor(identity: SpaceHoistIdentity): TResources {
    this.reconcile(identity);
    return this.currentResources;
  }
}
