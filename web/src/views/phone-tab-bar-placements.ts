// Pure runtime projection for `core/navigation.mobile-tab-bar` (#28869 Phase 3-a3).
// Assistant, Agents, and Settings remain host-protected and always reachable; optional tabs
// (`core/navigation.phone-messages`, `core/navigation.phone-external-chats`) honor `web:compact` visibility, order, and Limit (default 4).
import type { PublicPlacements } from "../lib/ui-placements-client";
import { resolveRegionPlacements, type ReleasedRegionSpec } from "../lib/ui-placements-resolve";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../lib/ui-placements-wire";

export const MOBILE_TAB_BAR_REGION = "core/navigation.mobile-tab-bar" satisfies WebUIPlacementRegionID;

export const PHONE_MESSAGES_TAB = "core/navigation.phone-messages" satisfies WebUIPlacementEntryID;
export const PHONE_EXTERNAL_CHATS_TAB = "core/navigation.phone-external-chats" satisfies WebUIPlacementEntryID;

export const mobileTabBarPlacementBinding = {
  region: MOBILE_TAB_BAR_REGION,
  entries: {
    [PHONE_MESSAGES_TAB]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [PHONE_EXTERNAL_CHATS_TAB]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type MobileTabBarEntryID = keyof typeof mobileTabBarPlacementBinding.entries;

// Kept here, not in lib/ui-placements-released.ts, which would bring this file onto the first screen.
export function releasedMobileTabBarSpec(): ReleasedRegionSpec<MobileTabBarEntryID> {
  return {
    regionId: MOBILE_TAB_BAR_REGION,
    countRule: "protected_total",
    entries: [
      { id: PHONE_MESSAGES_TAB, visibility: mobileTabBarPlacementBinding.entries[PHONE_MESSAGES_TAB].defaultVisibility },
      { id: PHONE_EXTERNAL_CHATS_TAB, visibility: mobileTabBarPlacementBinding.entries[PHONE_EXTERNAL_CHATS_TAB].defaultVisibility },
    ],
  };
}

export type OptionalPhoneTab = "messages" | "external";

/** Assistant and Settings are always host-protected tabs; Agents adds a 3rd protected slot when shown. */
export const PROTECTED_PHONE_TAB_COUNT = 2;

export function protectedPhoneTabCount(showAgents = true): number {
  return showAgents ? PROTECTED_PHONE_TAB_COUNT + 1 : PROTECTED_PHONE_TAB_COUNT;
}

export interface ProjectedMobileTabBar {
  /** Optional tabs to render between Assistant/Agents and Settings, in projected order and capped by Limit. */
  optionalTabs: readonly OptionalPhoneTab[];
  /** Whether `/messages` is treated as a primary phone tab destination by `phoneTabOf`. */
  allowMessagesRoute: boolean;
  /** Raw projected region limit when provided. */
  limit?: number;
}

export function projectMobileTabBar(
  placements: PublicPlacements | undefined,
  options: {
    hasExternal: boolean;
    legacyMessagesHome: boolean;
    activeOptionalTab?: OptionalPhoneTab;
    showAgents?: boolean;
  },
): ProjectedMobileTabBar {
  const { hasExternal, legacyMessagesHome, activeOptionalTab, showAgents = false } = options;
  const protectedCount = protectedPhoneTabCount(showAgents);
  const fallback = (): ProjectedMobileTabBar => {
    const optionalTabs: OptionalPhoneTab[] = [];
    if (legacyMessagesHome) optionalTabs.push("messages");
    if (hasExternal || activeOptionalTab === "external") optionalTabs.push("external");
    return { optionalTabs, allowMessagesRoute: legacyMessagesHome };
  };
  if (!placements) return fallback();

  let messagesEligible = false;
  const spec = releasedMobileTabBarSpec();
  // First resolve raw eligibility so we know whether activeOptionalTab === "messages" may stay on its route.
  const precheck = resolveRegionPlacements(placements, "compact", spec);
  if (!precheck.fromServerResolved && !precheck.hasBucket) return fallback();

  const messagesEntry = precheck.byId.get(PHONE_MESSAGES_TAB);
  messagesEligible = Boolean(
    messagesEntry && (messagesEntry.visibility === "pinned" || (messagesEntry.source !== "override" && legacyMessagesHome)),
  );

  const currentPageId =
    activeOptionalTab === "external"
      ? PHONE_EXTERNAL_CHATS_TAB
      : activeOptionalTab === "messages" && (messagesEligible || legacyMessagesHome)
        ? PHONE_MESSAGES_TAB
        : undefined;

  const resolved = resolveRegionPlacements(placements, "compact", spec, {
    effectiveVisibility: (entry) =>
      entry.id === PHONE_MESSAGES_TAB && entry.source !== "override" && legacyMessagesHome
        ? "pinned"
        : entry.visibility,
    isAvailable: (id) => (id === PHONE_EXTERNAL_CHATS_TAB ? hasExternal : true),
    protectedCount,
    currentPageId,
  });

  const optionalTabs: OptionalPhoneTab[] = resolved.pinned.map((id) =>
    id === PHONE_MESSAGES_TAB ? "messages" : "external",
  );
  const maxOptional =
    resolved.limit !== undefined && resolved.limit > 0
      ? Math.max(0, resolved.limit - protectedCount)
      : Number.MAX_SAFE_INTEGER;

  return {
    optionalTabs,
    allowMessagesRoute: optionalTabs.includes("messages") || (messagesEligible && maxOptional > 0),
    limit: resolved.limit,
  };
}
