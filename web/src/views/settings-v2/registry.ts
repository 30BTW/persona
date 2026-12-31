// Settings v2 information architecture registry (#23352, #24153, #28869):
// - 19 categories across 4 groups, matching SETTINGS_CATEGORY_GROUPS
// - Zero compound "A & B" / "与" labels; zero group/item name collisions
import { readModuleSwitches } from "../../core/module-switch";
import { t } from "../../i18n";
import { localUILabChoice } from "../../lib/labs-catalog";
import { resolveFeaturePlacement, type NamedFeatureSettingsTargetId } from "../../lib/settings/feature-targets";
import { hasModifiedAppearancePreferences, hasModifiedGeneralPreferences, hasModifiedShortcuts } from "../../lib/settings/modified-preferences";
import { chosen, getSidebarPrefs } from "../../lib/sidebar-pages";
import type { FeatureDecision } from "../../lib/types";
import { publicPlacementsSnapshot } from "../../lib/ui-placements-client";
import {
  resolveSettingsV2Route,
  SETTINGS_CATEGORY_GROUPS,
  type SettingsCategoryId,
} from "../../lib/settings/compat-routes";
import type { IconName } from "../../ui/icons";
import { tabInfo } from "../settings/nav";
import { collectSearchableGroups, scoreSettingsMatch } from "../settings/search";
import { searchInterfaceLayoutControls } from "./interface-layout-search";
import type { EntryAvailabilityPredicate } from "./layout-workbench/module-gating";

export type V2GroupId = keyof typeof SETTINGS_CATEGORY_GROUPS;
export type V2CategoryId = SettingsCategoryId;

export interface V2GroupMeta {
  id: V2GroupId;
  labelKey: string;
}

export interface V2CategoryMeta {
  id: V2CategoryId;
  group: V2GroupId;
  icon: IconName;
  labelKey: string;
  hintKey: string;
  /** Whether this category holds assistant-scoped settings (shows multi-assistant switcher when >1 assistant). */
  assistantScoped?: boolean;
}

export interface V2SearchResult {
  key: string;
  category: V2CategoryId;
  integrationSub?: string;
  anchor?: string;
  title: string;
  subtitle?: string;
  hint?: string;
  score?: number;
  target?: NamedFeatureSettingsTargetId;
}

export const V2_GROUPS: readonly V2GroupMeta[] = [
  { id: "preferences", labelKey: "settings-v2.group_preferences" },
  { id: "intelligence", labelKey: "settings-v2.group_intelligence" },
  { id: "capabilities", labelKey: "settings-v2.group_capabilities" },
  { id: "system", labelKey: "settings-v2.group_system" },
];

/** Strictly 19 concise categories: 5 + 6 + 5 + 3. */
export const V2_CATEGORIES: readonly V2CategoryMeta[] = [
  // Preferences (5)
  { id: "general", group: "preferences", icon: "gear", labelKey: "settings-v2.cat_general", hintKey: "settings-v2.hint_general" },
  { id: "appearance", group: "preferences", icon: "sun", labelKey: "settings-v2.cat_appearance", hintKey: "settings-v2.hint_appearance" },
  { id: "interface-layout", group: "preferences", icon: "window", labelKey: "settings-v2.cat_interface_layout", hintKey: "settings-v2.hint_interface_layout" },
  { id: "notifications", group: "preferences", icon: "bell", labelKey: "settings-v2.cat_notifications", hintKey: "settings-v2.hint_notifications" },
  { id: "shortcuts", group: "preferences", icon: "keyboard", labelKey: "settings-v2.cat_shortcuts", hintKey: "settings-v2.hint_shortcuts" },

  // Intelligence (6)
  { id: "assistant", group: "intelligence", icon: "spark", labelKey: "settings-v2.cat_assistant", hintKey: "settings-v2.hint_assistant", assistantScoped: true },
  { id: "memory", group: "intelligence", icon: "book", labelKey: "settings-v2.cat_memory", hintKey: "settings-v2.hint_memory", assistantScoped: true },
  { id: "knowledge", group: "intelligence", icon: "filter", labelKey: "settings-v2.cat_knowledge", hintKey: "settings-v2.hint_knowledge", assistantScoped: true },
  { id: "automation", group: "intelligence", icon: "loop", labelKey: "settings-v2.cat_automation", hintKey: "settings-v2.hint_automation", assistantScoped: true },
  { id: "safety", group: "intelligence", icon: "shield", labelKey: "settings-v2.cat_safety", hintKey: "settings-v2.hint_safety", assistantScoped: true },
  { id: "background-ai", group: "intelligence", icon: "sparkles", labelKey: "settings-v2.cat_background_ai", hintKey: "settings-v2.hint_background_ai", assistantScoped: true },

  // Capabilities (5)
  { id: "models", group: "capabilities", icon: "layers", labelKey: "settings-v2.cat_models", hintKey: "settings-v2.hint_models", assistantScoped: true },
  { id: "agents", group: "capabilities", icon: "terminal", labelKey: "settings-v2.cat_agents", hintKey: "settings-v2.hint_agents", assistantScoped: true },
  { id: "repositories", group: "capabilities", icon: "git", labelKey: "settings-v2.cat_repositories", hintKey: "settings-v2.hint_repositories", assistantScoped: true },
  { id: "skills", group: "capabilities", icon: "bolt", labelKey: "settings-v2.cat_skills", hintKey: "settings-v2.hint_skills", assistantScoped: true },
  { id: "integrations", group: "capabilities", icon: "plug", labelKey: "settings-v2.cat_integrations", hintKey: "settings-v2.hint_integrations", assistantScoped: true },

  // System (3)
  { id: "devices", group: "system", icon: "key", labelKey: "settings-v2.cat_devices", hintKey: "settings-v2.hint_devices" },
  { id: "hub", group: "system", icon: "hub", labelKey: "settings-v2.cat_hub", hintKey: "settings-v2.hint_hub" },
  { id: "labs", group: "system", icon: "sparkles", labelKey: "settings-v2.cat_labs", hintKey: "settings-v2.hint_labs" },
];

const BY_ID = new Map<V2CategoryId, V2CategoryMeta>(V2_CATEGORIES.map((c) => [c.id, c]));

export function categoryMeta(id: V2CategoryId): V2CategoryMeta {
  return BY_ID.get(id) ?? V2_CATEGORIES[0];
}

export function categoryLabel(meta: V2CategoryMeta): string {
  return t(meta.labelKey);
}

export function categoryHint(meta: V2CategoryMeta): string {
  return t(meta.hintKey);
}

export function groupLabel(group: V2GroupMeta): string {
  return t(group.labelKey);
}

/** Extra Settings v2-specific search entries beyond the shared Settings index. */
export const V2_EXTRA_SEARCH: readonly {
  category: V2CategoryId;
  integrationSub?: string;
  anchor: string;
  labelKey: string;
  keywordsKey: string;
  extraKeywordKeys?: readonly string[];
}[] = [
  { category: "appearance", anchor: "ui-customization", labelKey: "settings-v2.presets_title", keywordsKey: "settings-v2.search_presets_keywords" },
  { category: "interface-layout", anchor: "interface-layout", labelKey: "settings-v2.cat_interface_layout", keywordsKey: "settings-v2.search_interface_layout_keywords" },
  { category: "appearance", anchor: "safe-ui-escape", labelKey: "settings-v2.safe_ui_title", keywordsKey: "settings-v2.search_safe_ui_keywords", extraKeywordKeys: ["settings-v2.safe_ui_row"] },
  { category: "appearance", anchor: "scroll-mode", labelKey: "settings-v2.scroll_mode_label", keywordsKey: "settings-v2.search_scroll_mode_keywords", extraKeywordKeys: ["settings-v2.scroll_mode_hint"] },
  { category: "appearance", anchor: "keep-panel-composer-open", labelKey: "settings-v2.keep_panel_composer_open", keywordsKey: "settings-v2.search_panel_composer_keywords", extraKeywordKeys: ["settings-v2.keep_panel_composer_open_hint"] },
  { category: "appearance", anchor: "hide-reply-model-mismatch", labelKey: "settings-v2.hide_reply_model_mismatch", keywordsKey: "settings-v2.search_reply_model_mismatch_keywords", extraKeywordKeys: ["settings-v2.hide_reply_model_mismatch_hint"] },
  { category: "appearance", anchor: "sidebar-visibility", labelKey: "sidebar-display.nav_header", keywordsKey: "settings-v2.search_sidebar_visibility_keywords" },
  { category: "memory", anchor: "knows", labelKey: "settings-assistantsettings.about_me", keywordsKey: "settings-v2.search_about_me_keywords" },
  { category: "repositories", anchor: "repositories", labelKey: "settings-repositories.title", keywordsKey: "settings-v2.search_repositories_keywords" },
  { category: "skills", anchor: "main-tool-surface", labelKey: "settings-v2.cap_surface_title", keywordsKey: "settings-v2.cap_surface_hint" },
  { category: "skills", anchor: "tools-mcp", labelKey: "settings-v2.cap_tools_mcp_title", keywordsKey: "settings-v2.search_tools_mcp_keywords" },
  { category: "skills", anchor: "cli-skills", labelKey: "settings-v2.skills_cli_title", keywordsKey: "settings-v2.search_cli_skills_keywords" },
  { category: "skills", anchor: "saved-prompts", labelKey: "settings-savedprompts.title", keywordsKey: "settings-v2.search_saved_prompts_keywords" },
  { category: "automation", anchor: "admission", labelKey: "settings-admission.title", keywordsKey: "settings-admission.search_keywords" },
  { category: "automation", integrationSub: "admission", anchor: "admission-global", labelKey: "settings-admission.section_global", keywordsKey: "settings-admission.search_keywords" },
  { category: "automation", integrationSub: "admission", anchor: "admission-per-machine", labelKey: "settings-admission.section_machines_override", keywordsKey: "settings-admission.search_keywords" },
];

export interface SearchV2Options {
  /** Maximum number of setting items to return (default 40; pass Infinity to return all matches). */
  limit?: number;
  /** Hub feature flags used to filter capability-gated rows (`terminal-mode`, `sidebar-*`, `put-in-terminal`). */
  hubFeatures?: readonly string[] | null;
  /** Assistant manager ID used for manager-scoped Interface Layout module availability checks. */
  manager?: string;
  /** Optional override for Interface Layout entry availability gating (defaults to `isWorkbenchEntryAvailable`). */
  isEntryAvailable?: EntryAvailabilityPredicate;
  /** Optional override for unified composer detection (defaults to the live public placements snapshot). */
  unifiedComposer?: boolean;
}

/** Live cross-page search across all 19 categories, shared Settings rows, and v2 controls, ranked by relevance. */
export function searchV2Settings(
  rawQuery: string,
  hasInboxSources?: boolean,
  hasWebShells?: boolean,
  taskWorkspace?: boolean,
  features?: readonly FeatureDecision[] | null,
  hasDirectionDecisionsWait?: boolean,
  options?: SearchV2Options,
): { categories: V2CategoryMeta[]; items: V2SearchResult[]; topCategoryScore?: number } {
  const q = rawQuery.trim();
  if (!q) return { categories: [], items: [] };

  const scoredCategories = V2_CATEGORIES.flatMap((meta, order) => {
    const score = scoreSettingsMatch(q, categoryLabel(meta), [meta.id, categoryHint(meta)]);
    return score > 0 ? [{ meta, score, order }] : [];
  }).sort((a, b) => b.score - a.score || a.order - b.order);

  const seen = new Map<string, { item: V2SearchResult; order: number }>();
  let order = 0;
  const push = (item: V2SearchResult) => {
    const existing = seen.get(item.key);
    if (existing) {
      if ((item.score ?? 0) > (existing.item.score ?? 0)) existing.item = item;
      return;
    }
    seen.set(item.key, { item, order: order++ });
  };

  for (const extra of V2_EXTRA_SEARCH) {
    const title = t(extra.labelKey);
    const cat = categoryMeta(extra.category);
    const keywords = [t(extra.keywordsKey), ...(extra.extraKeywordKeys ?? []).map((k) => t(k))];
    const score = scoreSettingsMatch(q, title, keywords, [categoryLabel(cat), cat.id, categoryHint(cat)]);
    if (score > 0) {
      push({
        key: `${extra.category}/${extra.anchor}/${title}`,
        category: extra.category,
        integrationSub: extra.integrationSub,
        anchor: extra.anchor,
        title,
        hint: keywords[0],
        score,
      });
    }
  }

  const layoutCat = categoryMeta("interface-layout");
  for (const hit of searchInterfaceLayoutControls(q, categoryLabel(layoutCat), categoryHint(layoutCat), {
    manager: options?.manager,
    isEntryAvailable: options?.isEntryAvailable,
    unifiedComposer: options?.unifiedComposer,
  })) {
    push({
      key: `interface-layout/${hit.anchor}/${hit.title}`,
      category: "interface-layout",
      anchor: hit.anchor,
      title: hit.title,
      subtitle: hit.subtitle,
      hint: hit.hint,
      score: hit.score,
    });
  }

  // Resolve each shared entry's v2 destination category BEFORE matching category keywords so cross-category
  // moves (e.g., legacy `persona` -> v2 `safety`) match queries qualified by their v2 category name/id.
  const candidates = collectSearchableGroups({
    hasInboxSources,
    hasWebShells,
    features,
    hasDirectionDecisionsWait,
    hubFeatures: options?.hubFeatures,
  });
  for (const g of candidates) {
    const url = new URL(`/settings?tab=${encodeURIComponent(g.tab)}${g.anchor ? `#${encodeURIComponent(g.anchor)}` : ""}`, "https://example.invalid");
    const route = resolveSettingsV2Route(url, { taskWorkspace });
    const category: V2CategoryId = route?.category ?? "general";
    const integrationSub = category === "integrations" ? g.sub ?? route?.integrationSub : undefined;
    const anchor = route?.anchor ?? g.anchor;
    const cat = categoryMeta(category);
    const legacyTab = tabInfo(g.tab);
    const score = scoreSettingsMatch(
      q,
      g.group,
      [g.hint],
      [categoryLabel(cat), cat.id, categoryHint(cat), legacyTab.label, g.tab],
    );
    if (score <= 0) continue;
    push({
      key: `${category}/${integrationSub ?? ""}/${anchor ?? ""}/${g.group}`,
      category,
      integrationSub,
      anchor,
      title: g.group,
      ...(g.hint && { hint: g.hint }),
      score,
      ...(g.target && { target: g.target }),
    });
  }

  const limit = options?.limit ?? 40;
  const sorted = [...seen.values()]
    .sort((a, b) => (b.item.score ?? 0) - (a.item.score ?? 0) || a.order - b.order)
    .map((entry) => entry.item);
  const items = Number.isFinite(limit) ? sorted.slice(0, limit) : sorted;

  return {
    categories: scoredCategories.map((x) => x.meta),
    items,
    ...(scoredCategories[0] ? { topCategoryScore: scoredCategories[0].score } : {}),
  };
}

/** Lazily computes which categories currently have user-modified (non-default) settings. */
export function detectModifiedCategories(
  assistant?: Record<string, unknown> | null,
  hasHiddenModules = readModuleSwitches().some(Boolean),
): Set<V2CategoryId> {
  const modified = new Set<V2CategoryId>();
  if (hasHiddenModules) modified.add("integrations");
  try {
    if (hasModifiedAppearancePreferences()) modified.add("appearance");
    if (hasModifiedGeneralPreferences()) modified.add("general");
    if (hasModifiedShortcuts()) modified.add("shortcuts");
    if (chosen(getSidebarPrefs()) || (publicPlacementsSnapshot()?.layout.overrides.length ?? 0) > 0) {
      modified.add("interface-layout");
    }
  } catch {
    // ignore storage failures
  }
  if (assistant) {
    if (assistant.notes) modified.add("memory");
    if (assistant.memory_dreaming === false || assistant.task_lessons === false || assistant.memory_turn_display === true || (typeof assistant.memory_extension_standing_bytes === "number" && assistant.memory_extension_standing_bytes !== 4096)) {
      modified.add("memory");
    }
    if (assistant.main_tasks_quiet === false || assistant.idle_auto_rotate === true) modified.add("general");
    if (assistant.auto_supervision_mode && assistant.auto_supervision_mode !== "all") modified.add("automation");
    if (assistant.supervision_digest_enabled === true || assistant.direction_decisions_wait === true) modified.add("automation");
    if (assistant.stale_todo_enabled === false
      || assistant.stale_todo_after_minutes !== undefined && assistant.stale_todo_after_minutes !== 1440
      || assistant.stale_todo_brief_after_minutes !== undefined && assistant.stale_todo_brief_after_minutes !== 4320
      || assistant.stale_todo_owner_after_minutes !== undefined && assistant.stale_todo_owner_after_minutes !== 10080) {
      modified.add("automation");
    }
    if ((typeof assistant.workspace_cleanup_retention === "string" && assistant.workspace_cleanup_retention && assistant.workspace_cleanup_retention !== "24h")
      || assistant.workspace_reclaim_on_pr_merged === true
      || assistant.workspace_reclaim_on_archive === true) {
      modified.add("automation");
    }
    if ((typeof assistant.todos_v2_auto_seen === "string" && assistant.todos_v2_auto_seen !== "all_autonomous")
      || (typeof assistant.todos_v2_pending_review_sla_hours === "number" && assistant.todos_v2_pending_review_sla_hours !== 24)
      || (typeof assistant.todos_v2_can_wait_sla_hours === "number" && assistant.todos_v2_can_wait_sla_hours !== 48)
      || assistant.todos_v2_fold_children === false
      || (typeof assistant.todos_v2_quiet_hours === "string" && assistant.todos_v2_quiet_hours.trim() !== "")
      || (typeof assistant.todos_v2_digest_window_minutes === "number" && assistant.todos_v2_digest_window_minutes !== 0)) {
      modified.add("automation");
    }
    if ((assistant.permission_tier && assistant.permission_tier !== "default")
      || (assistant.default_permission_mode && assistant.default_permission_mode !== "default")) modified.add("safety");
    if (assistant.owner_reply_approval === true) modified.add("safety");
    if (
      (assistant.meeting_attendance_default && assistant.meeting_attendance_default !== "off")
      || assistant.meeting_live_explainer === true
      || (typeof assistant.meeting_live_explainer_context === "string" && assistant.meeting_live_explainer_context.trim() !== "")
      || assistant.meeting_private_ask_enabled === false
      || (typeof assistant.meeting_private_ask_mode === "string" && assistant.meeting_private_ask_mode !== "direct")
    ) modified.add("integrations");
    if (
      (typeof assistant.main_compact_window === "number" && assistant.main_compact_window !== 400_000)
      || assistant.idle_auto_compact === false
      || (typeof assistant.idle_auto_compact_minutes === "number" && assistant.idle_auto_compact_minutes !== 30)
      || (typeof assistant.idle_auto_compact_tokens === "number" && assistant.idle_auto_compact_tokens !== 300_000)
      || (typeof assistant.idle_release_minutes === "number" && assistant.idle_release_minutes !== 20)
    ) {
      modified.add("automation");
    }
  }
  const decisions = Array.isArray(assistant?.features)
    ? (assistant.features as FeatureDecision[])
    : undefined;
  let sidebarLocalChoice: boolean | null = null;
  try {
    sidebarLocalChoice = localUILabChoice("sidebar_keep_place");
  } catch {
    // ignore storage failures
  }
  const sidebarDecision = decisions?.find((d) => d.id === "sidebar_keep_place");
  const sidebarHubValue = assistant?.sidebar_keep_place;
  // An upgraded hub can return the field as null while this browser still keeps a pre-upgrade local choice.
  // ui-lab-source resolves `raw ?? local ?? channel`, so that local choice stays the effective value until the
  // hub stores one; it must count as modified even when the decision projection is present (#35626 review).
  const sidebarLocalWins = typeof sidebarHubValue !== "boolean" && sidebarLocalChoice !== null;
  const sidebarKeepPlaceModified = sidebarDecision
    ? sidebarDecision.source === "override" || typeof sidebarHubValue === "boolean" || sidebarLocalWins
    : typeof sidebarHubValue === "boolean" || sidebarLocalWins;
  if (sidebarKeepPlaceModified) {
    const placed = resolveFeaturePlacement("sidebar_keep_place", decisions);
    modified.add(placed.placement === "advanced" ? placed.target.category : "labs");
  }
  const highlightsDecision = decisions?.find((d) => d.id === "agents_highlights");
  const agentsHighlightsModified = highlightsDecision
    ? highlightsDecision.source === "override"
    : assistant?.agents_highlights === true;
  if (agentsHighlightsModified) {
    const placed = resolveFeaturePlacement("agents_highlights", decisions);
    modified.add(placed.placement === "advanced" ? placed.target.category : "labs");
  }
  return modified;
}
