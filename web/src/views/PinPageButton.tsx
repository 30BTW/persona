// Shared page-header pin toggle (`<PinPageButton pageKey="..." />`, #49286).
// Lets users pin or unpin a built-in page directly in the left sidebar list from the page's header bar,
// backed by the same `navigation_sidebar_visibility_v2` / legacy v1 / local fallback write path as Settings.
import { useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { credentialOwner, subscribeCredentialOwner } from "../lib/api";
import { feedCacheScope } from "../lib/feed-cache";
import {
  isProtectedNavPage,
  useHiddenNavPages,
  useLegacySidebarVisibility,
  useLocalEnabledNavPages,
  useNegotiatedSidebarVisibilityV2,
  useSyncedSidebarVisibility,
  useSyncedSidebarVisibilityV2,
} from "../lib/sidebar-display";
import {
  applySidebarPagePin,
  isSidebarPagePinned,
  sidebarPageVisibilityNeedsAsync,
} from "../lib/sidebar-page-pin";
import {
  pageKey as canonicalPageKey,
  projectLegacyHealthEnabled,
  projectLegacyHealthOmitted,
  readSidebarEnabled,
  readSidebarOmitted,
  useSidebarEnabled,
  useSidebarOmitted,
  useSidebarPrefs,
} from "../lib/sidebar-pages";
import { useStore } from "../lib/store";
import { usePublicUIPlacements } from "../lib/ui-placements-client";
import { NARROW, useMedia } from "../lib/viewport";
import { IconButton, toast } from "../ui/atoms";
import { NAVIGATION_PIN_TO_SIDEBAR, projectPagePin } from "./page-pin-placements";

export interface PinPageButtonProps {
  /** Built-in or extension sidebar page key (e.g. `"routines"`, `"kb"`, `"inbox"`, `"tasks"`, `"machines"`). */
  pageKey: string;
  /** Optional button size matching neighboring header `IconButton`s (defaults to `IconButton`'s 28px). */
  size?: number;
  /** Optional icon size matching neighboring header `IconButton`s (defaults to `IconButton`'s 15px). */
  iconSize?: number;
  /** Optional extra className forwarded to `IconButton`. */
  className?: string;
  /** Registered Core UI placement wire ID passed by governed page headers for static governance attribution. */
  "data-ui-placement"?: string;
}

/**
 * Reusable header pin button to pin a page directly to the sidebar list or unpin it.
 * Governed by `core/navigation.page-pin` (`core/navigation.pin-to-sidebar`), and hidden automatically
 * for read-only sessions and protected navigation pages.
 */
export function PinPageButton({
  pageKey,
  size,
  iconSize,
  className,
}: PinPageButtonProps) {
  const canonical = canonicalPageKey(pageKey);
  const readOnlySession = useStore((s) => s.readOnlySession);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const pinPlacement = useMemo(
    () => projectPagePin(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const prefs = useSidebarPrefs();
  const localHidden = useHiddenNavPages();
  const sharedOmitted = useSidebarOmitted();
  const syncedVisibility = useSyncedSidebarVisibility();
  const localEnabled = useLocalEnabledNavPages();
  const sharedEnabled = useSidebarEnabled();
  const syncedVisibilityV2 = useSyncedSidebarVisibilityV2();
  const negotiatedVisibilityV2 = useNegotiatedSidebarVisibilityV2();
  const legacySidebar = useLegacySidebarVisibility();

  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scope = feedCacheScope();
  const scopeKey = JSON.stringify([scope, owner]);
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [pending, setPending] = useState(false);

  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const activeScopeRef = useRef(scopeKey);
  const busyRef = useRef(false);

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setPending(false);
  }

  useLayoutEffect(() => {
    if (activeScopeRef.current !== scopeKey) {
      activeScopeRef.current = scopeKey;
      scopeEpochRef.current += 1;
      busyRef.current = false;
    }
  });

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      busyRef.current = false;
    };
  }, []);

  if (!canonical || readOnlySession || isProtectedNavPage(canonical)) return null;

  const rawHiddenNavPages = syncedVisibility ? sharedOmitted : readSidebarOmitted([...localHidden]);
  const rawEnabledPages = negotiatedVisibilityV2 ? sharedEnabled : readSidebarEnabled([...localEnabled]);
  const keys = [canonical];
  const omittedPages = projectLegacyHealthOmitted(keys, prefs, rawHiddenNavPages) ?? rawHiddenNavPages;
  const enabledPages = projectLegacyHealthEnabled(keys, rawEnabledPages) ?? rawEnabledPages;

  const pinned = isSidebarPagePinned(canonical, prefs, enabledPages, omittedPages, legacySidebar);
  const label = pinned ? t("sidebar-display.unpin_from_sidebar") : t("sidebar-display.pin_to_sidebar");

  const handleToggle = async () => {
    if (!mountedRef.current || busyRef.current) return;
    const targetScope = feedCacheScope();
    const targetOwner = credentialOwner();
    const epoch = scopeEpochRef.current;
    const isSameScope = () =>
      scopeEpochRef.current === epoch &&
      feedCacheScope() === targetScope &&
      credentialOwner() === targetOwner;
    const isLive = () => mountedRef.current && isSameScope();
    const nextPinned = !pinned;
    const ctx = {
      enabledPages,
      omittedPages,
      rawOmittedPages: rawHiddenNavPages,
      syncedVisibility,
      syncedVisibilityV2,
      legacySidebar,
    };
    const needsAsync = sidebarPageVisibilityNeedsAsync(canonical, nextPinned, ctx);
    if (needsAsync) {
      busyRef.current = true;
      setPending(true);
    }
    try {
      const ok = await applySidebarPagePin(canonical, nextPinned, ctx, {
        isSameScope,
        shouldToast: isLive,
      });
      if (ok && isLive()) {
        toast(
          nextPinned ? t("sidebar-display.pinned_to_sidebar") : t("sidebar-display.unpinned_from_sidebar"),
          "info",
        );
      }
    } finally {
      if (needsAsync && isLive()) {
        busyRef.current = false;
        setPending(false);
      }
    }
  };

  return pinPlacement.showPin ? (
    <IconButton
      icon="pin"
      label={label}
      pressed={pinned}
      active={pinned}
      disabled={pending}
      size={size}
      iconSize={iconSize}
      className={className}
      data-ui-placement={NAVIGATION_PIN_TO_SIDEBAR}
      testId={`pin-page-btn-${canonical}`}
      onClick={() => void handleToggle()}
    />
  ) : null;
}
