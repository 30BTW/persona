// Pure runtime projection for `core/navigation.sidebar-header`, `core/navigation.sidebar-conversations`,
// `core/navigation.sidebar-agents`, and `core/navigation.sidebar-footer` (#28869 Phase 3-a3, Phase 7-1 & Phase 8-1).
// Keeps `core/navigation.switch-assistant`, main-chat navigation, and sidebar collapse host-protected,
// never reads or writes legacy `/navigation` page groups, and preserves zero-disturbance bundled defaults.
import type { SidebarRowDisplayPrefs } from "../lib/sidebar-display";
import { RECENT_DEFAULT } from "../lib/sidebar-recent";
import type { PublicPlacements } from "../lib/ui-placements-client";
import { effectiveUIPlacements } from "../lib/ui-placements-effective";
import { scopeLayers, webUIPlacementScope, type UIPlacementFormFactor } from "../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../lib/ui-placements-registry";
import type { UIPlacementBucket, UIPlacementVisibility } from "../lib/ui-placements-wire";

export type SidebarHeaderVariant = "icon" | "icon-label";
export type SidebarSpacesVariant = "icon-label" | "icon" | "icon-badge";
export type SidebarUsageVariant = "summary" | "compact" | "icon";

export function normalizeSidebarHeaderVariant(variant?: string): SidebarHeaderVariant {
  return variant === "icon-label" ? "icon-label" : "icon";
}

export function normalizeSidebarSpacesVariant(variant?: string): SidebarSpacesVariant {
  return variant === "icon" || variant === "icon-badge" ? variant : "icon-label";
}

export function normalizeSidebarUsageVariant(variant?: string): SidebarUsageVariant {
  return variant === "compact" || variant === "icon" ? variant : "summary";
}

export const SIDEBAR_HEADER_REGION = "core/navigation.sidebar-header" satisfies WebUIPlacementRegionID;
export const SIDEBAR_CONVERSATIONS_REGION = "core/navigation.sidebar-conversations" satisfies WebUIPlacementRegionID;
export const SIDEBAR_AGENTS_REGION = "core/navigation.sidebar-agents" satisfies WebUIPlacementRegionID;
export const SIDEBAR_FOOTER_REGION = "core/navigation.sidebar-footer" satisfies WebUIPlacementRegionID;

export const NAV_SEARCH_CHATS = "core/navigation.search-chats" satisfies WebUIPlacementEntryID;
export const NAV_OPEN_SPLIT = "core/navigation.open-split" satisfies WebUIPlacementEntryID;
export const NAV_THEME = "core/navigation.theme" satisfies WebUIPlacementEntryID;
export const NAV_FULLSCREEN = "core/navigation.fullscreen" satisfies WebUIPlacementEntryID;

export const NAV_CONVERSATION_DISPLAY = "core/navigation.conversation-display" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_CREATE = "core/navigation.conversation-create" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_STATUS_COUNTS = "core/navigation.conversation-status-counts" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_HOVER_CARD = "core/navigation.conversation-hover-card" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_VIEW_ALL = "core/navigation.conversation-view-all" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_PINNED_SECTION = "core/navigation.conversation-pinned-section" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_TAG_GROUPS = "core/navigation.conversation-tag-groups" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_WAITING_SECTION = "core/navigation.conversation-waiting-section" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_RECENT_SECTION = "core/navigation.conversation-recent-section" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_DIRECTION_TODOS = "core/navigation.conversation-direction-todos" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_DIRECTION_DETAILS = "core/navigation.conversation-direction-details" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_ROW_TODO_TAG = "core/navigation.conversation-row-todo-tag" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_ROW_MACHINE = "core/navigation.conversation-row-machine" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_ROW_ORIGIN = "core/navigation.conversation-row-origin" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_ROW_TIMESTAMP = "core/navigation.conversation-row-timestamp" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_ROW_SECONDARY_HINTS = "core/navigation.conversation-row-secondary-hints" satisfies WebUIPlacementEntryID;

export const NAV_SIDEBAR_AGENTS_SECTION = "core/navigation.sidebar-agents-section" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_COUNTS = "core/navigation.sidebar-agents-counts" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_PINNED_CHIP = "core/navigation.sidebar-agents-pinned-chip" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_DISPLAY = "core/navigation.sidebar-agents-display" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_ADD = "core/navigation.sidebar-agents-add" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_HISTORY = "core/navigation.sidebar-history" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_TERMINAL = "core/navigation.sidebar-terminal" satisfies WebUIPlacementEntryID;

export const NAV_SIDEBAR_SPACES = "core/navigation.sidebar-spaces" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_USAGE = "core/navigation.sidebar-usage" satisfies WebUIPlacementEntryID;

export const sidebarHeaderPlacementBinding = {
  region: SIDEBAR_HEADER_REGION,
  entries: {
    [NAV_SEARCH_CHATS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_OPEN_SPLIT]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_THEME]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_FULLSCREEN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export const sidebarConversationsPlacementBinding = {
  region: SIDEBAR_CONVERSATIONS_REGION,
  entries: {
    [NAV_CONVERSATION_DISPLAY]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_CREATE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_STATUS_COUNTS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_HOVER_CARD]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_VIEW_ALL]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_PINNED_SECTION]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_TAG_GROUPS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_WAITING_SECTION]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_RECENT_SECTION]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_DIRECTION_TODOS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_DIRECTION_DETAILS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_ROW_TODO_TAG]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_ROW_MACHINE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_ROW_ORIGIN]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_ROW_TIMESTAMP]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_ROW_SECONDARY_HINTS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export const sidebarAgentsPlacementBinding = {
  region: SIDEBAR_AGENTS_REGION,
  entries: {
    [NAV_SIDEBAR_AGENTS_SECTION]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_COUNTS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_PINNED_CHIP]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_DISPLAY]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_ADD]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_HISTORY]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_TERMINAL]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export const sidebarFooterPlacementBinding = {
  region: SIDEBAR_FOOTER_REGION,
  entries: {
    [NAV_SIDEBAR_SPACES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_USAGE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type SidebarHeaderEntryID = keyof typeof sidebarHeaderPlacementBinding.entries;
export type SidebarHeaderBarEntryID = SidebarHeaderEntryID;
export type SidebarConversationActionEntryID = typeof NAV_CONVERSATION_DISPLAY | typeof NAV_CONVERSATION_CREATE;
export type SidebarConversationSectionEntryID =
  | typeof NAV_CONVERSATION_PINNED_SECTION
  | typeof NAV_CONVERSATION_TAG_GROUPS
  | typeof NAV_CONVERSATION_WAITING_SECTION
  | typeof NAV_CONVERSATION_RECENT_SECTION;
export type SidebarConversationsEntryID = keyof typeof sidebarConversationsPlacementBinding.entries;
export type SidebarAgentsEntryID = keyof typeof sidebarAgentsPlacementBinding.entries;
export type SidebarFooterEntryID = keyof typeof sidebarFooterPlacementBinding.entries;

const HEADER_BAR_IDS = new Set<string>([NAV_SEARCH_CHATS, NAV_OPEN_SPLIT, NAV_FULLSCREEN]);
const BUNDLED_HEADER_BAR: readonly SidebarHeaderBarEntryID[] = [NAV_SEARCH_CHATS, NAV_OPEN_SPLIT];
export const CONVERSATION_ACTION_IDS: readonly SidebarConversationActionEntryID[] = [NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_CREATE];
export const CONVERSATION_SECTION_IDS: readonly SidebarConversationSectionEntryID[] = [
  NAV_CONVERSATION_PINNED_SECTION,
  NAV_CONVERSATION_TAG_GROUPS,
  NAV_CONVERSATION_WAITING_SECTION,
  NAV_CONVERSATION_RECENT_SECTION,
];

export function orderPlacementGroup<EntryID extends string>(
  catalog: readonly EntryID[], liveById: ReadonlyMap<string, unknown>,
): EntryID[] {
  const members = new Set<string>(catalog);
  const projected = [...liveById.keys()].filter((id): id is EntryID => members.has(id));
  let next = 0;
  return catalog.map((id) => liveById.has(id) ? projected[next++]! : id);
}

const DEFAULT_HEADER_VARIANTS: Readonly<Record<SidebarHeaderEntryID, SidebarHeaderVariant>> = {
  [NAV_SEARCH_CHATS]: "icon",
  [NAV_OPEN_SPLIT]: "icon",
  [NAV_THEME]: "icon",
  [NAV_FULLSCREEN]: "icon",
};

function webRegionBucket(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
  regionId: WebUIPlacementRegionID,
): UIPlacementBucket | undefined {
  if (!placements) return undefined;
  return effectiveUIPlacements(placements, webUIPlacementScope(formFactor)).find((item) => item.region_id === regionId);
}

function webVisibilityMap(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
  regionId: WebUIPlacementRegionID,
): Map<string, UIPlacementVisibility> | undefined {
  const bucket = webRegionBucket(placements, formFactor, regionId);
  if (!bucket) return undefined;
  const map = new Map<string, UIPlacementVisibility>();
  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    map.set(entry.id, entry.visibility);
  }
  return map;
}

export interface ProjectedSidebarHeader {
  /** Header action buttons shown beside the host-protected AssistantSwitcher, in projected order. */
  barOrder: readonly SidebarHeaderBarEntryID[];
  showSearch: boolean;
  showSplit: boolean;
  showThemeInMenu: boolean;
  showFullscreenInBar: boolean;
  /** Whether fullscreen is allowed inside AssistantSwitcherMenu (true in bundled mode for mobile compat; follows placement when Hub-backed). */
  showFullscreenInMenu: boolean;
  /** True when `core/navigation.fullscreen` was explicitly pinned via placements (allows desktop fullscreen too). */
  fullscreenPinned: boolean;
  /** Normalized per-entry display variants (`icon` default, `icon-label` in non-rail sidebar). */
  variants: Readonly<Record<SidebarHeaderEntryID, SidebarHeaderVariant>>;
}

const BUNDLED_SIDEBAR_HEADER: ProjectedSidebarHeader = {
  barOrder: BUNDLED_HEADER_BAR,
  showSearch: true,
  showSplit: true,
  showThemeInMenu: true,
  showFullscreenInBar: false,
  showFullscreenInMenu: true,
  fullscreenPinned: false,
  variants: DEFAULT_HEADER_VARIANTS,
};

export function projectSidebarHeader(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedSidebarHeader {
  const bucket = webRegionBucket(placements, formFactor, SIDEBAR_HEADER_REGION);
  if (!bucket) return BUNDLED_SIDEBAR_HEADER;

  const rawBar: SidebarHeaderBarEntryID[] = [];
  const variants: Record<SidebarHeaderEntryID, SidebarHeaderVariant> = { ...DEFAULT_HEADER_VARIANTS };
  let themeVis: UIPlacementVisibility = "hidden";
  let fullscreenVis: UIPlacementVisibility = "hidden";

  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    if (entry.id === NAV_THEME) {
      themeVis = entry.visibility;
      const v = normalizeSidebarHeaderVariant(entry.variant);
      variants[NAV_THEME] = v;
      if (entry.visibility === "pinned" && v === "icon-label") {
        rawBar.push(NAV_THEME);
      }
      continue;
    }
    if (entry.id === NAV_FULLSCREEN) {
      fullscreenVis = entry.visibility;
    }
    if (HEADER_BAR_IDS.has(entry.id)) {
      const id = entry.id as SidebarHeaderEntryID;
      variants[id] = normalizeSidebarHeaderVariant(entry.variant);
      if (entry.visibility === "pinned") {
        rawBar.push(id);
      }
    }
  }

  const cap = bucket.limit !== undefined && bucket.limit >= 0 ? bucket.limit : undefined;
  const barOrder = cap !== undefined ? rawBar.slice(0, cap) : rawBar;
  const barSet = new Set<SidebarHeaderBarEntryID>(barOrder);

  return {
    barOrder,
    showSearch: barSet.has(NAV_SEARCH_CHATS),
    showSplit: barSet.has(NAV_OPEN_SPLIT),
    showThemeInMenu: themeVis !== "hidden",
    showFullscreenInBar: barSet.has(NAV_FULLSCREEN),
    showFullscreenInMenu: fullscreenVis !== "hidden",
    fullscreenPinned: fullscreenVis === "pinned",
    variants,
  };
}

export interface ProjectedSidebarConversations {
  /** Visible section-header action buttons in projected order. */
  actions: readonly SidebarConversationActionEntryID[];
  /** Visible conversation subsections in projected order. */
  sectionOrder: readonly SidebarConversationSectionEntryID[];
  showDisplay: boolean;
  showCreate: boolean;
  showStatusCounts: boolean;
  showHoverCard: boolean;
  showViewAll: boolean;
  showPinnedSection: boolean;
  showTagGroups: boolean;
  showWaitingSection: boolean;
  showRecentSection: boolean;
  showDirectionTodos: boolean;
  showDirectionDetails: boolean;
  showRowTodoTag: boolean;
  showRowMachine: boolean;
  showRowOrigin: boolean;
  showRowTimestamp: boolean;
  showRowSecondaryHints: boolean;
  /** Effective Recent conversations count (`MAX_SAFE_INTEGER` when placement limit is `0`). */
  recentLimit: number;
  /** Raw projected placement limit when available (`undefined` if unconfigured). */
  limit?: number;
}

export const DEFAULT_SIDEBAR_CONVERSATIONS: ProjectedSidebarConversations = {
  actions: CONVERSATION_ACTION_IDS,
  sectionOrder: CONVERSATION_SECTION_IDS,
  showDisplay: true,
  showCreate: true,
  showStatusCounts: true,
  showHoverCard: true,
  showViewAll: true,
  showPinnedSection: true,
  showTagGroups: true,
  showWaitingSection: true,
  showRecentSection: true,
  showDirectionTodos: true,
  showDirectionDetails: true,
  showRowTodoTag: true,
  showRowMachine: true,
  showRowOrigin: true,
  showRowTimestamp: true,
  showRowSecondaryHints: true,
  recentLimit: RECENT_DEFAULT,
};

/** Reconcile legacy browser-local row-display opt-outs with synced `uiplacements` visibility. */
export function effectiveSidebarRowDisplay(
  local: SidebarRowDisplayPrefs,
  projected: Pick<
    ProjectedSidebarConversations,
    "showRowMachine" | "showRowOrigin" | "showRowTimestamp" | "showRowSecondaryHints"
  >,
): SidebarRowDisplayPrefs {
  return {
    machineBadge: projected.showRowMachine && local.machineBadge,
    originMark: projected.showRowOrigin && local.originMark,
    timestamp: projected.showRowTimestamp && local.timestamp,
    secondaryHints: projected.showRowSecondaryHints && local.secondaryHints,
  };
}

export function projectSidebarConversations(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
  localRecentCount: number = RECENT_DEFAULT,
): ProjectedSidebarConversations {
  if (!placements) {
    return localRecentCount === RECENT_DEFAULT
      ? DEFAULT_SIDEBAR_CONVERSATIONS
      : { ...DEFAULT_SIDEBAR_CONVERSATIONS, recentLimit: localRecentCount };
  }
  const scope = webUIPlacementScope(formFactor);
  const bucket = webRegionBucket(placements, formFactor, SIDEBAR_CONVERSATIONS_REGION);
  if (!bucket) {
    return localRecentCount === RECENT_DEFAULT
      ? DEFAULT_SIDEBAR_CONVERSATIONS
      : { ...DEFAULT_SIDEBAR_CONVERSATIONS, recentLimit: localRecentCount };
  }

  const visById = new Map<string, UIPlacementVisibility>();
  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    visById.set(entry.id, entry.visibility);
  }
  const actions = orderPlacementGroup(CONVERSATION_ACTION_IDS, visById)
    .filter((id) => visById.has(id) && visById.get(id) !== "hidden");
  const sectionOrder = orderPlacementGroup(CONVERSATION_SECTION_IDS, visById)
    .filter((id) => visById.get(id) !== "hidden");

  const layers = scopeLayers(scope);
  const hasExplicitLimitOverride = placements.layout.overrides.some(
    (b) => b.region_id === SIDEBAR_CONVERSATIONS_REGION && layers.includes(b.scope) && b.limit !== undefined,
  );

  let recentLimit = localRecentCount;
  if (bucket.limit !== undefined && bucket.limit >= 0) {
    if (hasExplicitLimitOverride || localRecentCount === RECENT_DEFAULT) {
      recentLimit = bucket.limit === 0 ? Number.MAX_SAFE_INTEGER : bucket.limit;
    }
  }

  return {
    actions,
    sectionOrder,
    showDisplay: actions.includes(NAV_CONVERSATION_DISPLAY),
    showCreate: actions.includes(NAV_CONVERSATION_CREATE),
    showStatusCounts: visById.get(NAV_CONVERSATION_STATUS_COUNTS) !== "hidden",
    showHoverCard: visById.get(NAV_CONVERSATION_HOVER_CARD) !== "hidden",
    showViewAll: visById.get(NAV_CONVERSATION_VIEW_ALL) !== "hidden",
    showPinnedSection: visById.get(NAV_CONVERSATION_PINNED_SECTION) !== "hidden",
    showTagGroups: visById.get(NAV_CONVERSATION_TAG_GROUPS) !== "hidden",
    showWaitingSection: visById.get(NAV_CONVERSATION_WAITING_SECTION) !== "hidden",
    showRecentSection: visById.get(NAV_CONVERSATION_RECENT_SECTION) !== "hidden",
    showDirectionTodos: visById.get(NAV_CONVERSATION_DIRECTION_TODOS) !== "hidden",
    showDirectionDetails: visById.get(NAV_CONVERSATION_DIRECTION_DETAILS) !== "hidden",
    showRowTodoTag: visById.get(NAV_CONVERSATION_ROW_TODO_TAG) !== "hidden",
    showRowMachine: visById.get(NAV_CONVERSATION_ROW_MACHINE) !== "hidden",
    showRowOrigin: visById.get(NAV_CONVERSATION_ROW_ORIGIN) !== "hidden",
    showRowTimestamp: visById.get(NAV_CONVERSATION_ROW_TIMESTAMP) !== "hidden",
    showRowSecondaryHints: visById.get(NAV_CONVERSATION_ROW_SECONDARY_HINTS) !== "hidden",
    recentLimit,
    limit: bucket.limit,
  };
}

export interface ProjectedSidebarAgents {
  showSection: boolean;
  showCounts: boolean;
  showPinnedChip: boolean;
  showDisplay: boolean;
  showAdd: boolean;
  showHistory: boolean;
  showTerminal: boolean;
}

export const DEFAULT_SIDEBAR_AGENTS: ProjectedSidebarAgents = {
  showSection: true,
  showCounts: true,
  showPinnedChip: true,
  showDisplay: true,
  showAdd: true,
  showHistory: true,
  showTerminal: true,
};

export function projectSidebarAgents(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedSidebarAgents {
  const visById = webVisibilityMap(placements, formFactor, SIDEBAR_AGENTS_REGION);
  if (!visById) return DEFAULT_SIDEBAR_AGENTS;
  return {
    showSection: visById.get(NAV_SIDEBAR_AGENTS_SECTION) !== "hidden",
    showCounts: visById.get(NAV_SIDEBAR_AGENTS_COUNTS) !== "hidden",
    showPinnedChip: visById.get(NAV_SIDEBAR_AGENTS_PINNED_CHIP) !== "hidden",
    showDisplay: visById.get(NAV_SIDEBAR_AGENTS_DISPLAY) !== "hidden",
    showAdd: visById.get(NAV_SIDEBAR_AGENTS_ADD) !== "hidden",
    showHistory: visById.get(NAV_SIDEBAR_HISTORY) !== "hidden",
    showTerminal: visById.get(NAV_SIDEBAR_TERMINAL) !== "hidden",
  };
}

export interface ProjectedSidebarFooter {
  showSpaces: boolean;
  showUsage: boolean;
  spacesVariant: SidebarSpacesVariant;
  usageVariant: SidebarUsageVariant;
}

export const DEFAULT_SIDEBAR_FOOTER: ProjectedSidebarFooter = {
  showSpaces: true,
  showUsage: true,
  spacesVariant: "icon-label",
  usageVariant: "summary",
};

export function projectSidebarFooter(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedSidebarFooter {
  const bucket = webRegionBucket(placements, formFactor, SIDEBAR_FOOTER_REGION);
  if (!bucket) return DEFAULT_SIDEBAR_FOOTER;
  let showSpaces = true;
  let showUsage = true;
  let spacesVariant: SidebarSpacesVariant = "icon-label";
  let usageVariant: SidebarUsageVariant = "summary";
  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    if (entry.id === NAV_SIDEBAR_SPACES) {
      showSpaces = entry.visibility !== "hidden";
      spacesVariant = normalizeSidebarSpacesVariant(entry.variant);
    } else if (entry.id === NAV_SIDEBAR_USAGE) {
      showUsage = entry.visibility !== "hidden";
      usageVariant = normalizeSidebarUsageVariant(entry.variant);
    }
  }
  return { showSpaces, showUsage, spacesVariant, usageVariant };
}
