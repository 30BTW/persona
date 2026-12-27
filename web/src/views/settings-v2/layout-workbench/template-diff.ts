// What the two built-in templates show differently at one width, worked out from the hub's answer.
import { t } from "../../../i18n";
import type { UIPlacementResolvedBucket, UIPlacementResolvedEntry, UIPlacementScope } from "../../../lib/ui-placements-wire";
import { getWorkbenchRegion, type WorkbenchRegionDef } from "../interface-layout-catalog";
import { workbenchCatalogItemsById } from "../interface-layout-model";
import { formatSlotValue } from "./adoption-format";
import { entryVariantLabelFor } from "./EntryPresentationControls";
import { formatLimitTextFor, visibilityLabelFor } from "./workbenchFormatters";

export interface TemplateDiffRow { key: string; name: string; standard: string; compact: string }
export interface TemplateDiffGroup { region: WorkbenchRegionDef; rows: TemplateDiffRow[] }

export function templateDiff(
  standard: readonly UIPlacementResolvedBucket[],
  compact: readonly UIPlacementResolvedBucket[],
  scope: UIPlacementScope,
): TemplateDiffGroup[] {
  const groups: TemplateDiffGroup[] = [];
  for (const base of standard) {
    const other = compact.find((bucket) =>
      bucket.scope === base.scope && bucket.region_id === base.region_id && bucket.mount === base.mount);
    const region = getWorkbenchRegion(base.region_id);
    if (base.scope !== scope || base.mount || !other || !region) continue;
    const items = workbenchCatalogItemsById(base.region_id);
    const rows: TemplateDiffRow[] = [];
    const compare = (key: string, name: string, before: string, after: string) => {
      if (before !== after) rows.push({ key, name, standard: before, compact: after });
    };
    if (base.variant !== other.variant) {
      const label = (id?: string) => {
        const found = region.variants.find((item) => item.id === (id || region.variants[0]?.id));
        return found ? t(found.titleKey) : id ?? "";
      };
      compare("variant", t("settings-ui-layout.adopt_field_variant"), label(base.variant), label(other.variant));
    }
    if (base.limit !== other.limit) {
      compare("limit", t(region.limitConfig?.labelKey ?? "settings-ui-layout.adopt_field_limit"),
        formatLimitTextFor(region, base.limit), formatLimitTextFor(region, other.limit));
    }
    const others = new Map(other.entries.map((entry) => [entry.id, entry]));
    for (const entry of base.entries) {
      const item = items.get(entry.id);
      const match = others.get(entry.id);
      if (!item || !match) continue;
      // Say what changes: where it is, or how it looks. A hidden control has no look.
      const describe = (value: UIPlacementResolvedEntry) => [
        ...(entry.visibility !== match.visibility ? [visibilityLabelFor(region, value.visibility, value.id)] : []),
        ...(value.visibility !== "hidden" && value.slot && entry.slot !== match.slot ? [formatSlotValue(value.slot)] : []),
        ...(value.visibility !== "hidden" && value.variant && entry.variant !== match.variant ? [entryVariantLabelFor(value.id, value.variant)] : []),
      ].join(" · ");
      compare(entry.id, t(item.titleKey), describe(entry), describe(match));
    }
    if (rows.length) groups.push({ region, rows });
  }
  return groups;
}
