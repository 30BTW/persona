// Pure projection and atomic-edit helpers for InterfaceLayoutPage (#28869 Phase 2-a2).
// Connects directly to ui-placements-projection.ts, ui-placements-edits.ts, and ui-placements-client.ts
// with Option A per-client default scopes (web:regular / web:compact) and zero fake local writes.
import type { SavedPromptRowSnapshot } from "../../lib/saved-prompt-rows";
import type { PrivatePlacements, PublicPlacements } from "../../lib/ui-placements-client";
import { copyUIPlacementRegion, type UIPlacementEdit } from "../../lib/ui-placements-edits";
import { bundledConversationTasks } from "../../lib/ui-placements-legacy-compat";
import {
  projectUIPlacements,
  scopeLayers,
  webUIPlacementScope,
  type UIPlacementFormFactor,
} from "../../lib/ui-placements-projection";
import {
  UIPLACEMENT_VISIBILITIES,
  uIPlacementID,
  uIPlacementRegionID,
  uIPlacementScope,
  uIPlacementVariantID,
  type UIPlacementBucket,
  type UIPlacementID,
  type UIPlacementRegionID,
  type UIPlacementScope,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import {
  COMPOSER_SAVED_PROMPTS_REGION,
  savedPromptIDFromPlacementID,
} from "../chat/composer-saved-prompt-placements";
import { CONVERSATION_TASKS } from "../chat/conversation-header-placements";
import type { WorkbenchItemDef, WorkbenchRegionDef } from "./interface-layout-catalog";

/** Option A scope selector mode: default writes to this client's bucket (`web:regular` / `web:compact`). */
export type TargetScopeMode = "client" | "regular" | "compact" | "global";

export function resolveEffectiveScope(
  formFactor: UIPlacementFormFactor,
  mode: TargetScopeMode,
): UIPlacementScope {
  if (mode === "client") return webUIPlacementScope(formFactor);
  return uIPlacementScope(mode);
}

export interface CopyTargetOption {
  scope: UIPlacementScope;
  labelKey: string;
}

export const COPY_TARGET_OPTIONS: readonly CopyTargetOption[] = [
  { scope: uIPlacementScope("web:regular"), labelKey: "settings-ui-layout.scope_web_regular" },
  { scope: uIPlacementScope("web:compact"), labelKey: "settings-ui-layout.scope_web_compact" },
  { scope: uIPlacementScope("regular"), labelKey: "settings-ui-layout.scope_all_regular" },
  { scope: uIPlacementScope("compact"), labelKey: "settings-ui-layout.scope_all_compact" },
  { scope: uIPlacementScope("global"), labelKey: "settings-ui-layout.scope_global" },
  { scope: uIPlacementScope("macos:regular"), labelKey: "settings-ui-layout.scope_macos_regular" },
  { scope: uIPlacementScope("ios:compact"), labelKey: "settings-ui-layout.scope_ios_compact" },
  { scope: uIPlacementScope("ios:regular"), labelKey: "settings-ui-layout.scope_ios_regular" },
  { scope: uIPlacementScope("android:compact"), labelKey: "settings-ui-layout.scope_android_compact" },
  { scope: uIPlacementScope("harmony:compact"), labelKey: "settings-ui-layout.scope_harmony_compact" },
];

export type EntrySourceState = "live" | "adoptable" | "protected" | "bundled";

export interface ResolvedWorkbenchItem {
  item: WorkbenchItemDef;
  visibility: UIPlacementVisibility;
  source: EntrySourceState;
  /** True when the entry has an explicit override in the active scope (or inherited override layer). */
  overridden: boolean;
}

export interface ResolvedWorkbenchRegion {
  region: WorkbenchRegionDef;
  items: ResolvedWorkbenchItem[];
  limit: number | undefined;
  variant: string;
  /** Variants selectable via set_variant on the connected Hub (empty when region has no Hub-offered variants). */
  offeredVariants: readonly string[];
  /** True when the region has at least one live or adoptable entry/variant backed by PublicPlacements. */
  hubBacked: boolean;
  /** True when the region has explicit overrides in the active scope. */
  modified: boolean;
  /** Live entry IDs in projected order (anchors valid for move_before and copyUIPlacementRegion). */
  liveEntryIds: readonly UIPlacementID[];
}

function bundledVisibilityOf(item: WorkbenchItemDef, formFactor: UIPlacementFormFactor): UIPlacementVisibility {
  if (item.id === CONVERSATION_TASKS) return bundledConversationTasks(formFactor);
  if (formFactor === "compact" && item.compactVisibility) return item.compactVisibility;
  return item.defaultVisibility;
}

function recommendedEntriesAt(
  snapshot: PublicPlacements | undefined,
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
): Map<string, { visibility: UIPlacementVisibility; hosts: string[] }> {
  const out = new Map<string, { visibility: UIPlacementVisibility; hosts: string[] }>();
  if (!snapshot) return out;
  const layers = scopeLayers(scope);
  for (const layer of layers) {
    for (const bucket of snapshot.recommendation.baseline) {
      if (bucket.region_id !== regionId || bucket.scope !== layer) continue;
      for (const entry of bucket.entries ?? []) {
        const prev = out.get(entry.id);
        out.set(entry.id, {
          visibility: entry.visibility ?? prev?.visibility ?? "hidden",
          hosts: entry.binding?.hosts ?? prev?.hosts ?? [],
        });
      }
    }
  }
  return out;
}

function offeredVariantsAt(
  snapshot: PublicPlacements | undefined,
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
): string[] {
  if (!snapshot) return [];
  const layers = scopeLayers(scope);
  const offered = new Set<string>();
  for (const layer of layers) {
    for (const bucket of snapshot.recommendation.baseline) {
      if (bucket.region_id === regionId && bucket.scope === layer && bucket.variant) {
        offered.add(bucket.variant);
      }
    }
    for (const choice of snapshot.recommendation.variant_choices ?? []) {
      if (choice.region_id === regionId && choice.scope === layer) {
        for (const variant of choice.variants) offered.add(variant);
      }
    }
  }
  return [...offered];
}

function overrideBucketsAt(
  snapshot: PublicPlacements | undefined,
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
): UIPlacementBucket[] {
  if (!snapshot) return [];
  return snapshot.layout.overrides.filter(
    (bucket) => bucket.region_id === regionId && bucket.scope === scope,
  );
}

/** Resolve one workbench region against the canonical PublicPlacements snapshot (or bundled defaults when absent). */
export function resolveWorkbenchRegion(
  region: WorkbenchRegionDef,
  snapshot: PublicPlacements | undefined,
  scope: UIPlacementScope,
  formFactor: UIPlacementFormFactor,
): ResolvedWorkbenchRegion {
  const regionId = uIPlacementRegionID(region.id);
  const projectedBucket = snapshot
    ? projectUIPlacements(snapshot.layout, snapshot.recommendation, scope).find((b) => b.region_id === regionId)
    : undefined;
  const recommended = recommendedEntriesAt(snapshot, regionId, scope);
  const offeredVariants = offeredVariantsAt(snapshot, regionId, scope);
  const scopeOverrides = overrideBucketsAt(snapshot, regionId, scope);
  const overriddenEntryIds = new Set(
    scopeOverrides.flatMap((b) => b.entries?.map((e) => e.id) ?? []),
  );

  const liveById = new Map<string, UIPlacementVisibility>();
  const liveOrder: UIPlacementID[] = [];
  for (const entry of projectedBucket?.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    liveById.set(entry.id, entry.visibility);
    liveOrder.push(entry.id);
  }

  const applicableItems = region.items.filter(
    (item) => !item.formFactors || item.formFactors.includes(formFactor),
  );
  const catalogById = new Map(applicableItems.map((item) => [item.id as string, item]));

  // Preserve projected order for live entries while keeping non-live catalog entries in their canonical positions.
  const orderedCatalog: WorkbenchItemDef[] = [];
  const emitted = new Set<string>();
  let liveCursor = 0;
  for (const item of applicableItems) {
    if (liveById.has(item.id)) {
      while (liveCursor < liveOrder.length) {
        const nextLiveId = liveOrder[liveCursor++]!;
        if (emitted.has(nextLiveId)) continue;
        const found = catalogById.get(nextLiveId);
        if (found) {
          orderedCatalog.push(found);
          emitted.add(nextLiveId);
          break;
        }
      }
    } else if (!emitted.has(item.id)) {
      orderedCatalog.push(item);
      emitted.add(item.id);
    }
  }
  for (const item of applicableItems) {
    if (!emitted.has(item.id)) {
      orderedCatalog.push(item);
      emitted.add(item.id);
    }
  }

  const items: ResolvedWorkbenchItem[] = orderedCatalog.map((item) => {
    if (item.hostProtected) {
      return {
        item,
        visibility: bundledVisibilityOf(item, formFactor),
        source: "protected",
        overridden: false,
      };
    }
    const liveVis = liveById.get(item.id);
    if (liveVis !== undefined) {
      return {
        item,
        visibility: liveVis,
        source: "live",
        overridden: overriddenEntryIds.has(uIPlacementID(item.id)),
      };
    }
    const rec = recommended.get(item.id);
    if (rec && rec.hosts.includes("web")) {
      return {
        item,
        visibility: "hidden",
        source: "adoptable",
        overridden: false,
      };
    }
    return {
      item,
      visibility: bundledVisibilityOf(item, formFactor),
      source: "bundled",
      overridden: false,
    };
  });

  const hasAdoptable = items.some((r) => r.source === "adoptable");
  const hubBacked =
    region.owner === "ui_placements" &&
    Boolean(snapshot) &&
    (liveOrder.length > 0 || hasAdoptable || offeredVariants.length > 0);

  const modified = scopeOverrides.some(
    (b) =>
      (b.entries?.length ?? 0) > 0 ||
      (b.order?.length ?? 0) > 0 ||
      b.limit !== undefined ||
      b.variant !== undefined,
  );

  const limit = projectedBucket?.limit ?? region.limitConfig?.defaultLimit;
  const variant = projectedBucket?.variant ?? region.variants[0]?.id ?? "default";

  return {
    region,
    items,
    limit,
    variant,
    offeredVariants,
    hubBacked,
    modified,
    liveEntryIds: liveOrder,
  };
}

/** Convert a desired reorder of live entries into valid anchored `move_before` operations. */
export function buildReorderOps(
  regionId: UIPlacementRegionID,
  currentOrder: readonly UIPlacementID[],
  fromId: UIPlacementID,
  toId: UIPlacementID,
  position: "before" | "after" = "before",
): UIPlacementEdit[] {
  if (fromId === toId) return [];
  const fromIdx = currentOrder.indexOf(fromId);
  const toIdx = currentOrder.indexOf(toId);
  if (fromIdx < 0 || toIdx < 0) return [];

  const desired = currentOrder.filter((id) => id !== fromId);
  const insertAt = desired.indexOf(toId) + (position === "after" ? 1 : 0);
  desired.splice(insertAt, 0, fromId);

  if (desired.every((id, i) => id === currentOrder[i])) return [];

  const working = [...currentOrder];
  const ops: UIPlacementEdit[] = [];
  // Mirror copyUIPlacementRegion's suffix-first anchor algorithm so every move_before uses a live anchor.
  for (let i = desired.length - 2; i >= 0; i--) {
    const id = desired[i]!;
    const before_id = desired[i + 1]!;
    const idx = working.indexOf(id);
    if (working[idx + 1] === before_id) continue;
    working.splice(idx, 1);
    working.splice(working.indexOf(before_id), 0, id);
    ops.push({ op: "move_before", target: { region_id: regionId, id }, before_id });
  }
  return ops;
}

/** Build `clear_override` operations for recognized overrides in `regionId` at `scope` (unknown entries stay untouched). */
export function buildResetRegionOps(
  regionId: UIPlacementRegionID,
  snapshot: PublicPlacements,
  scope: UIPlacementScope,
  recognizedEntryIds: ReadonlySet<string>,
): UIPlacementEdit[] {
  const layers = new Set(scopeLayers(scope));
  const recBuckets = snapshot.recommendation.baseline.filter(
    (bucket) => bucket.region_id === regionId && layers.has(bucket.scope),
  );
  if (!recBuckets.length) return [];

  const activeEntryIds = new Set<string>();
  for (const bucket of recBuckets) {
    for (const entry of bucket.entries ?? []) {
      if (entry.binding !== undefined) activeEntryIds.add(entry.id);
    }
  }
  const allowedVariants = new Set(offeredVariantsAt(snapshot, regionId, scope));

  const ops: UIPlacementEdit[] = [];
  const overrides = overrideBucketsAt(snapshot, regionId, scope);
  const clearedVis = new Set<string>();
  const clearedOrder = new Set<string>();
  let clearedLimit = false;
  let clearedVariant = false;

  for (const bucket of overrides) {
    for (const entry of bucket.entries ?? []) {
      if (
        entry.visibility !== undefined &&
        UIPLACEMENT_VISIBILITIES.includes(entry.visibility) &&
        recognizedEntryIds.has(entry.id) &&
        activeEntryIds.has(entry.id) &&
        !clearedVis.has(entry.id)
      ) {
        clearedVis.add(entry.id);
        ops.push({ op: "clear_override", target: { region_id: regionId, id: entry.id }, leaf: "visibility" });
      }
    }
    for (const entryId of bucket.order ?? []) {
      if (recognizedEntryIds.has(entryId) && activeEntryIds.has(entryId) && !clearedOrder.has(entryId)) {
        clearedOrder.add(entryId);
        ops.push({ op: "clear_override", target: { region_id: regionId, id: entryId }, leaf: "order" });
      }
    }
    if (bucket.limit !== undefined && !clearedLimit) {
      clearedLimit = true;
      ops.push({ op: "clear_override", target: { region_id: regionId }, leaf: "limit" });
    }
    if (bucket.variant !== undefined && allowedVariants.has(bucket.variant) && !clearedVariant) {
      clearedVariant = true;
      ops.push({ op: "clear_override", target: { region_id: regionId }, leaf: "variant" });
    }
  }
  return ops;
}

/** Build an atomic adoption batch for a newly recommended entry (with optional explicit visibility). */
export function buildAdoptEntryOps(
  snapshot: PublicPlacements,
  regionId: UIPlacementRegionID,
  entryId: UIPlacementID,
  desiredVisibility?: UIPlacementVisibility,
): UIPlacementEdit[] {
  const ops: UIPlacementEdit[] = [
    {
      op: "adopt_recommendation",
      revision: snapshot.layout.revision,
      recommendation_digest: snapshot.recommendation.digest,
      confirmed: [{ target: { region_id: regionId, id: entryId }, leaf: "binding" }],
    },
  ];
  if (desiredVisibility !== undefined) {
    ops.push({ op: "set_visibility", target: { region_id: regionId, id: entryId }, visibility: desiredVisibility });
  }
  return ops;
}

/** Build a `set_variant` edit for a server-offered region variant. */
export function buildSetVariantOp(regionId: UIPlacementRegionID, variant: string): UIPlacementEdit {
  return { op: "set_variant", target: { region_id: regionId }, variant: uIPlacementVariantID(variant) };
}

/** Copy all Hub-backed workbench regions (or a single region) from `from` scope to `to` scope using real copyUIPlacementRegion. */
export function buildCopyScopeBatch(
  snapshot: PublicPlacements,
  resolvedRegions: readonly ResolvedWorkbenchRegion[],
  from: UIPlacementScope,
  to: UIPlacementScope,
): { scope: UIPlacementScope; operations: UIPlacementEdit[] } {
  const operations: UIPlacementEdit[] = [];
  for (const resolved of resolvedRegions) {
    if (resolved.region.owner !== "ui_placements" || !resolved.liveEntryIds.length) continue;
    const regionId = uIPlacementRegionID(resolved.region.id);
    const batch = copyUIPlacementRegion(snapshot, {
      region_id: regionId,
      from,
      to,
      entryIDs: resolved.liveEntryIds,
    });
    operations.push(...batch.operations);
  }
  return { scope: to, operations };
}

export interface ResolvedSavedPromptPlacement {
  id: UIPlacementID;
  promptId: string;
  /** Display name without leading slash; empty while the lazy prompt catalog is still loading. */
  name: string;
  /** Prompt body preview from the same assistant's saved-prompts resource. */
  text: string;
  visibility: UIPlacementVisibility;
  source: "live" | "adoptable";
  overridden: boolean;
}

export interface ResolvedPrivateSavedPromptsRegion {
  items: ResolvedSavedPromptPlacement[];
  liveEntryIds: readonly UIPlacementID[];
  modified: boolean;
  hasRecommendedEntries: boolean;
}

function isActivePrivateSnapshot(
  snapshot: PrivatePlacements | undefined,
  activeManager: string,
): snapshot is PrivatePlacements {
  return Boolean(
    snapshot &&
    activeManager &&
    snapshot.layout.owner.kind === "assistant_private" &&
    snapshot.layout.owner.manager_id === activeManager,
  );
}

/** Whether the active assistant's private snapshot recommends any Web `fill_draft` Saved Prompt entries. */
export function hasRecommendedPrivateSavedPrompts(
  snapshot: PrivatePlacements | undefined,
  scope: UIPlacementScope,
  activeManager: string,
): boolean {
  if (!isActivePrivateSnapshot(snapshot, activeManager)) return false;
  const recommended = recommendedEntriesAt(snapshot, COMPOSER_SAVED_PROMPTS_REGION, scope);
  for (const [id, entry] of recommended) {
    if (entry.hosts.includes("web") && savedPromptIDFromPlacementID(id) !== null) return true;
  }
  return false;
}

/** Resolve the active assistant's private `core/composer.saved-prompts` region without mixing public layout data. */
export function resolvePrivateSavedPromptsRegion(
  snapshot: PrivatePlacements | undefined,
  scope: UIPlacementScope,
  catalog: SavedPromptRowSnapshot,
  activeManager: string,
): ResolvedPrivateSavedPromptsRegion {
  if (!isActivePrivateSnapshot(snapshot, activeManager)) {
    return { items: [], liveEntryIds: [], modified: false, hasRecommendedEntries: false };
  }
  const regionId = COMPOSER_SAVED_PROMPTS_REGION;
  const projectedBucket = projectUIPlacements(snapshot.layout, snapshot.recommendation, scope)
    .find((b) => b.region_id === regionId);
  const recommended = recommendedEntriesAt(snapshot, regionId, scope);
  const scopeOverrides = overrideBucketsAt(snapshot, regionId, scope);
  const overriddenEntryIds = new Set(
    scopeOverrides.flatMap((b) => b.entries?.map((e) => e.id) ?? []),
  );

  const recommendedOrder: { id: UIPlacementID; promptId: string; visibility: UIPlacementVisibility }[] = [];
  for (const [rawId, rec] of recommended) {
    if (!rec.hosts.includes("web")) continue;
    const promptId = savedPromptIDFromPlacementID(rawId);
    if (!promptId) continue;
    recommendedOrder.push({ id: uIPlacementID(rawId), promptId, visibility: rec.visibility });
  }

  const liveById = new Map<string, UIPlacementVisibility>();
  const liveOrder: UIPlacementID[] = [];
  for (const entry of projectedBucket?.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    if (savedPromptIDFromPlacementID(entry.id) === null) continue;
    liveById.set(entry.id, entry.visibility);
    liveOrder.push(entry.id);
  }

  const catalogById = new Map<string, { name: string; text: string }>();
  if (catalog.manager === activeManager) {
    for (const row of catalog.rows) {
      if (!row.key?.startsWith("saved:")) continue;
      const pid = row.key.slice("saved:".length);
      if (pid) catalogById.set(pid, { name: row.word.replace(/^\//, ""), text: row.text });
    }
  }

  const recById = new Map(recommendedOrder.map((r) => [r.id as string, r]));
  const orderedIds: UIPlacementID[] = [];
  const emitted = new Set<string>();
  let liveCursor = 0;
  for (const rec of recommendedOrder) {
    if (liveById.has(rec.id)) {
      while (liveCursor < liveOrder.length) {
        const nextLiveId = liveOrder[liveCursor++]!;
        if (emitted.has(nextLiveId) || !recById.has(nextLiveId)) continue;
        orderedIds.push(nextLiveId);
        emitted.add(nextLiveId);
        break;
      }
    } else if (!emitted.has(rec.id)) {
      orderedIds.push(rec.id);
      emitted.add(rec.id);
    }
  }
  for (const rec of recommendedOrder) {
    if (!emitted.has(rec.id)) {
      orderedIds.push(rec.id);
      emitted.add(rec.id);
    }
  }

  const items: ResolvedSavedPromptPlacement[] = orderedIds.map((id) => {
    const rec = recById.get(id)!;
    const meta = catalogById.get(rec.promptId);
    const liveVis = liveById.get(id);
    if (liveVis !== undefined) {
      return {
        id,
        promptId: rec.promptId,
        name: meta?.name ?? "",
        text: meta?.text ?? "",
        visibility: liveVis,
        source: "live",
        overridden: overriddenEntryIds.has(id),
      };
    }
    return {
      id,
      promptId: rec.promptId,
      name: meta?.name ?? "",
      text: meta?.text ?? "",
      visibility: rec.visibility,
      source: "adoptable",
      overridden: false,
    };
  });

  const modified = scopeOverrides.some(
    (b) =>
      (b.entries?.length ?? 0) > 0 ||
      (b.order?.length ?? 0) > 0 ||
      b.limit !== undefined ||
      b.variant !== undefined,
  );

  return {
    items,
    liveEntryIds: liveOrder,
    modified,
    hasRecommendedEntries: recommendedOrder.length > 0,
  };
}
