// Shared sidebar page visibility / pin-to-sidebar mutation helpers (#49286).
// Keeps v2 (`sidebar_enabled`), v1 (`sidebar_omitted`), and local fallback writes aligned across
// `<PinPageButton />` and Settings visibility editors without duplicating the sync state machine.
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { feedCacheScope } from "./feed-cache";
import {
  isProtectedNavPage,
  setLocalEnabledNavPage,
  toggleNavPageHidden,
} from "./sidebar-display";
import {
  isBuiltInSidebarPage,
  isSidebarPageVisible,
  pageKey,
  projectLegacyHealthEnabled,
  projectLegacyHealthOmitted,
  projectLegacyHealthPrefs,
  setPageShown,
  sidebarPageEnabled,
  type SidebarPrefs,
} from "./sidebar-pages";
import { patchSidebarEnabled, patchSidebarVisibility } from "./sidebar-visibility-write";

export interface SidebarVisibilityContext {
  enabledPages: ReadonlySet<string>;
  omittedPages: ReadonlySet<string>;
  rawOmittedPages?: ReadonlySet<string>;
  syncedVisibility: boolean;
  syncedVisibilityV2: boolean;
  legacySidebar: boolean;
}

export interface SidebarVisibilityMutationOptions {
  /** Checked before each network write and before local follow-up state updates. */
  isSameScope: () => boolean;
  /** Checked before emitting a save-failure error toast (e.g. still mounted in the same scope). */
  shouldToast: () => boolean;
}

/**
 * Whether `key` is currently pinned directly in the sidebar main list (visible AND shown in the list
 * rather than tucked under More or hidden).
 */
export function isSidebarPagePinned(
  key: string,
  prefs: SidebarPrefs,
  enabledPages: ReadonlySet<string>,
  omittedPages: ReadonlySet<string>,
  legacySidebar: boolean,
  options?: { modulePage?: boolean; top?: boolean; group?: { id: string; title: string } },
): boolean {
  const canonical = pageKey(key);
  const keys = [canonical];
  const effectivePrefs = projectLegacyHealthPrefs(keys, prefs);
  const effectiveOmitted = projectLegacyHealthOmitted(keys, prefs, omittedPages) ?? omittedPages;
  const effectiveEnabled = projectLegacyHealthEnabled(keys, enabledPages) ?? enabledPages;
  if (!sidebarPageEnabled({ k: canonical, modulePage: options?.modulePage }, effectivePrefs)) return false;
  if (!isProtectedNavPage(canonical) && !isSidebarPageVisible(canonical, effectiveEnabled, effectiveOmitted, legacySidebar)) {
    return false;
  }
  if (effectivePrefs.hidden.includes(canonical)) return false;
  if (effectivePrefs.shown.includes(canonical)) return true;
  if (effectivePrefs.assign?.[canonical] !== undefined) return true;
  return Boolean(options?.top);
}

/**
 * Save `omit_page` / `restore_page` writes for one or more keys with scope fencing and failure toasts.
 */
export async function saveSidebarOmitKeys(
  keys: readonly string[],
  hide: boolean,
  options: SidebarVisibilityMutationOptions,
): Promise<boolean> {
  if (!keys.length) return true;
  try {
    for (const key of keys) {
      if (!options.isSameScope()) return false;
      const result = await patchSidebarVisibility(hide ? "omit_page" : "restore_page", key);
      if (!options.isSameScope()) return false;
      if (result !== "saved") {
        if (options.shouldToast()) toast(t("sidebar-display.save_failed"), "error");
        return false;
      }
    }
    return true;
  } catch {
    if (options.isSameScope() && options.shouldToast()) toast(t("sidebar-display.save_failed"), "error");
    return false;
  }
}

/**
 * Save `enable_page` / `disable_page` writes for one or more keys with scope fencing and failure toasts.
 */
export async function saveSidebarEnabledKeys(
  keys: readonly string[],
  enable: boolean,
  options: SidebarVisibilityMutationOptions,
): Promise<boolean> {
  if (!keys.length) return true;
  try {
    for (const key of keys) {
      if (!options.isSameScope()) return false;
      const result = await patchSidebarEnabled(enable ? "enable_page" : "disable_page", key);
      if (!options.isSameScope()) return false;
      if (result !== "saved") {
        if (options.shouldToast()) toast(t("sidebar-display.save_failed"), "error");
        return false;
      }
    }
    return true;
  } catch {
    if (options.isSameScope() && options.shouldToast()) toast(t("sidebar-display.save_failed"), "error");
    return false;
  }
}

/**
 * Plan whether toggling visibility for `key` requires async Hub writes.
 */
export function sidebarPageVisibilityNeedsAsync(
  key: string,
  nextShown: boolean,
  ctx: SidebarVisibilityContext,
): boolean {
  const canonical = pageKey(key);
  const storedOmitted = ctx.rawOmittedPages ?? ctx.omittedPages;
  const needsEnable = nextShown && !ctx.enabledPages.has(canonical) && !(ctx.legacySidebar && !isBuiltInSidebarPage(canonical));
  const needsDisable = !nextShown;
  const needsUnomit = nextShown && ctx.omittedPages.has(canonical);
  const needsMirrorOmit = needsDisable && ctx.syncedVisibility && !isBuiltInSidebarPage(canonical) && !storedOmitted.has(canonical);
  const needsV1Omit = needsDisable && !ctx.syncedVisibilityV2 && ctx.syncedVisibility && !isBuiltInSidebarPage(canonical);
  return ((needsEnable || needsDisable) && ctx.syncedVisibilityV2) || ((needsUnomit || needsV1Omit || needsMirrorOmit) && ctx.syncedVisibility);
}

/**
 * Apply a visibility transition (enable/restore or disable/omit) for a single page, matching
 * `navigation_sidebar_visibility_v2`, v1 `sidebar_omitted`, and local fallback semantics.
 * Returns `true` when all required writes succeeded in the same scope.
 */
export async function applySidebarPageVisibility(
  key: string,
  nextShown: boolean,
  ctx: SidebarVisibilityContext,
  options: SidebarVisibilityMutationOptions,
): Promise<boolean> {
  const canonical = pageKey(key);
  if (!canonical || (!nextShown && isProtectedNavPage(canonical))) return false;
  const storedOmitted = ctx.rawOmittedPages ?? ctx.omittedPages;
  const needsEnable = nextShown && !ctx.enabledPages.has(canonical) && !(ctx.legacySidebar && !isBuiltInSidebarPage(canonical));
  const needsDisable = !nextShown;
  const needsUnomit = nextShown && ctx.omittedPages.has(canonical);
  const needsMirrorOmit = needsDisable && ctx.syncedVisibility && !isBuiltInSidebarPage(canonical) && !storedOmitted.has(canonical);
  const needsV1Omit = needsDisable && !ctx.syncedVisibilityV2 && ctx.syncedVisibility && !isBuiltInSidebarPage(canonical);

  if (ctx.syncedVisibilityV2) {
    if (needsEnable || needsDisable) {
      if (!(await saveSidebarEnabledKeys([canonical], nextShown, options)) || !options.isSameScope()) return false;
    }
    if (needsUnomit && ctx.syncedVisibility) {
      if (!(await saveSidebarOmitKeys([canonical], false, options)) || !options.isSameScope()) return false;
    }
    if (needsMirrorOmit) {
      if (!(await saveSidebarOmitKeys([canonical], true, options)) || !options.isSameScope()) return false;
    }
    return true;
  }

  if (needsUnomit) {
    if (ctx.syncedVisibility) {
      if (!(await saveSidebarOmitKeys([canonical], false, options)) || !options.isSameScope()) return false;
    } else {
      toggleNavPageHidden(canonical, true);
    }
  } else if (needsV1Omit) {
    if (!(await saveSidebarOmitKeys([canonical], true, options)) || !options.isSameScope()) return false;
  } else if (needsDisable && ctx.legacySidebar && !isBuiltInSidebarPage(canonical)) {
    toggleNavPageHidden(canonical, false);
  }
  if (!ctx.legacySidebar || isBuiltInSidebarPage(canonical)) {
    setLocalEnabledNavPage(canonical, nextShown);
  }
  return options.isSameScope();
}

/**
 * Pin or unpin `key` directly in the sidebar main list:
 * - Pin (`nextPinned = true`): ensure enabled & un-omitted (even if currently hidden or in More), then `setPageShown(key, true)`.
 * - Unpin (`nextPinned = false`): disable/omit via v2/v1/local visibility AND call `setPageShown(key, false)` so it leaves the
 *   sidebar cleanly without stranding in More.
 */
export async function applySidebarPagePin(
  key: string,
  nextPinned: boolean,
  ctx: SidebarVisibilityContext,
  options: SidebarVisibilityMutationOptions,
): Promise<boolean> {
  const canonical = pageKey(key);
  if (!canonical || (!nextPinned && isProtectedNavPage(canonical))) return false;
  const targetScope = feedCacheScope();
  const scopedOptions: SidebarVisibilityMutationOptions = {
    isSameScope: () => feedCacheScope() === targetScope && options.isSameScope(),
    shouldToast: options.shouldToast,
  };
  const ok = await applySidebarPageVisibility(canonical, nextPinned, ctx, scopedOptions);
  if (!ok || !scopedOptions.isSameScope()) return false;
  setPageShown(canonical, nextPinned);
  return true;
}
