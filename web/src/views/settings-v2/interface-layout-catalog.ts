// Official Web Interface Layout workbench catalog (#28869 Phase 2-a2).
// Every editable region and entry ID is typed against WEB_UI_PLACEMENT_REGISTRY so the workbench
// stays reconciled with the Web composition root and never invents unregistered IDs or pseudo switches.
import type { SettingsV2Route } from "../../lib/settings/compat-routes";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import {
  WEB_UI_PLACEMENT_REGISTRY,
  type WebUIPlacementEntryID,
  type WebUIPlacementRegion,
  type WebUIPlacementRegionID,
} from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";
import type { IconName } from "../../ui/icons";

export type WorkbenchDomainId = "navigation" | "chat" | "workspace";
export type WorkbenchScene = "chat" | "files" | "inbox";
export type WorkbenchPlatform = "web" | "ios" | "android" | "harmony" | "macos";
export type WorkbenchContainerKind = "grouped_nav" | "ordered_with_more" | "ordered_pinned" | "content_surface";

export interface WorkbenchManagementLink {
  labelKey: string;
  targetNameKey?: string;
  route: SettingsV2Route;
  assistantScoped?: boolean;
}

export interface WorkbenchVariantDef {
  id: string;
  titleKey: string;
  descKey: string;
  thumb: "standard" | "compact" | "rail" | "pill" | "enhanced";
}

export interface WorkbenchLimitConfig {
  labelKey: string;
  options: readonly number[];
  defaultLimit: number;
}

export interface WorkbenchItemDef {
  /** Canonical WebUIPlacementEntryID for registered items, or a host-protected visual marker ID. */
  id: WebUIPlacementEntryID | `protected/${string}`;
  /** True only for host-protected paths that stay locked under host policy and are never written in PATCHes. */
  hostProtected?: boolean;
  protectedReasonKey?: string;
  titleKey: string;
  descKey: string;
  icon: IconName;
  defaultVisibility: UIPlacementVisibility;
  compactVisibility?: UIPlacementVisibility;
  formFactors?: readonly UIPlacementFormFactor[];
  management?: WorkbenchManagementLink;
}

export interface WorkbenchRegionDef {
  id: WebUIPlacementRegionID;
  domain: WorkbenchDomainId;
  scene: WorkbenchScene;
  containerKind: WorkbenchContainerKind;
  owner: "navigation" | "ui_placements";
  titleKey: string;
  descKey: string;
  icon: IconName;
  clients: readonly WorkbenchPlatform[];
  hostProtectedSurface?: boolean;
  variants: readonly WorkbenchVariantDef[];
  limitConfig?: WorkbenchLimitConfig;
  items: readonly WorkbenchItemDef[];
}

export interface WorkbenchDomainDef {
  id: WorkbenchDomainId;
  titleKey: string;
}

export const WORKBENCH_DOMAINS: readonly WorkbenchDomainDef[] = [
  { id: "navigation", titleKey: "settings-ui-layout.group_nav" },
  { id: "chat", titleKey: "settings-ui-layout.group_chat" },
  { id: "workspace", titleKey: "settings-ui-layout.group_files" },
];

type RegistryEntryMeta = {
  id: WebUIPlacementEntryID;
  management?: { labelKey: string; route: SettingsV2Route; owner?: "source_manager" };
};

const REGISTRY_REGIONS: readonly WebUIPlacementRegion[] = Object.values(WEB_UI_PLACEMENT_REGISTRY).flat();
const REGISTRY_MANAGEMENT = new Map<WebUIPlacementEntryID, WorkbenchManagementLink>();

for (const region of REGISTRY_REGIONS) {
  if (!("entries" in region)) continue;
  for (const raw of region.entries) {
    if (typeof raw === "string") continue;
    const entry = raw as RegistryEntryMeta;
    if (!entry.management) continue;
    REGISTRY_MANAGEMENT.set(entry.id, {
      labelKey: entry.management.labelKey,
      route: entry.management.route,
      assistantScoped: entry.management.owner === "source_manager",
    });
  }
}

function registryLink(
  id: WebUIPlacementEntryID,
  overrides?: { labelKey?: string; targetNameKey?: string },
): WorkbenchManagementLink | undefined {
  const found = REGISTRY_MANAGEMENT.get(id);
  if (!found) return undefined;
  return {
    ...found,
    ...(overrides?.labelKey ? { labelKey: overrides.labelKey } : {}),
    ...(overrides?.targetNameKey ? { targetNameKey: overrides.targetNameKey } : {}),
  };
}

/** Named management destinations for real sidebar navigation pages (no pseudo module switches). */
export const SIDEBAR_PAGE_MANAGEMENT: Readonly<Record<string, WorkbenchManagementLink>> = {
  inbox: { labelKey: "settings-ui-layout.link_notifications", route: { category: "notifications" } },
  messages: { labelKey: "settings-ui-layout.link_notifications", route: { category: "notifications" } },
  todos: { labelKey: "settings-ui-layout.link_automation", route: { category: "automation" } },
  tasks: { labelKey: "settings-ui-layout.link_automation", route: { category: "automation" } },
  routines: { labelKey: "settings-ui-layout.link_automation", route: { category: "automation" } },
  kb: {
    ...(registryLink("core/navigation.knowledge", {
      labelKey: "settings-ui-layout.link_knowledge",
      targetNameKey: "settings-ui-layout.item_nav_kb",
    }) ?? {
      labelKey: "settings-ui-layout.link_knowledge",
      route: { category: "knowledge" },
      assistantScoped: true,
    }),
  },
  machines: { labelKey: "settings-ui-layout.link_devices", route: { category: "devices" } },
  "personal-todos": {
    ...(registryLink("module/personal-todos/page", {
      labelKey: "settings-ui-layout.link_personal_todos",
      targetNameKey: "settings-ui-layout.item_nav_personal_todos",
    }) ?? {
      labelKey: "settings-ui-layout.link_personal_todos",
      targetNameKey: "settings-ui-layout.item_nav_personal_todos",
      route: { category: "integrations", integrationSub: "builtin_module:personal-todos" },
      assistantScoped: true,
    }),
  },
};

export const WORKBENCH_REGIONS: readonly WorkbenchRegionDef[] = [
  // ── Navigation & Shell ─────────────────────────────────
  {
    id: "core/navigation.sidebar-header",
    domain: "navigation",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_sidebar_header",
    descKey: "settings-ui-layout.slot_sidebar_header_desc",
    icon: "sidebar",
    clients: ["web", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_sidebar_default", descKey: "settings-ui-layout.variant_sidebar_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_sidebar_compact", descKey: "settings-ui-layout.variant_sidebar_compact_desc", thumb: "compact" },
      { id: "rail", titleKey: "settings-ui-layout.variant_sidebar_rail", descKey: "settings-ui-layout.variant_sidebar_rail_desc", thumb: "rail" },
    ],
    items: [
      {
        id: "core/navigation.switch-assistant",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_switcher_reason",
        titleKey: "settings-ui-layout.item_sidebar_switcher",
        descKey: "settings-ui-layout.item_sidebar_switcher_desc",
        icon: "spark",
        defaultVisibility: "pinned",
        management: registryLink("core/navigation.manage-assistants", { labelKey: "settings-ui-layout.link_assistants" }),
      },
      {
        id: "core/navigation.search-chats",
        titleKey: "settings-ui-layout.item_sidebar_search",
        descKey: "settings-ui-layout.item_sidebar_search_desc",
        icon: "search",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.open-split",
        titleKey: "settings-ui-layout.item_sidebar_split",
        descKey: "settings-ui-layout.item_sidebar_split_desc",
        icon: "window",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.theme",
        titleKey: "settings-ui-layout.item_sidebar_theme",
        descKey: "settings-ui-layout.item_sidebar_theme_desc",
        icon: "sun",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_appearance", route: { category: "appearance" } },
      },
      {
        id: "core/navigation.fullscreen",
        titleKey: "settings-ui-layout.item_sidebar_fullscreen",
        descKey: "settings-ui-layout.item_sidebar_fullscreen_desc",
        icon: "expand",
        defaultVisibility: "hidden",
      },
    ],
  },
  {
    id: "core/navigation.sidebar-pages",
    domain: "navigation",
    scene: "chat",
    containerKind: "grouped_nav",
    owner: "navigation",
    titleKey: "settings-ui-layout.slot_sidebar_nav",
    descKey: "settings-ui-layout.slot_sidebar_nav_desc",
    icon: "grid",
    clients: ["web", "ios", "android", "harmony", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_nav_default", descKey: "settings-ui-layout.variant_nav_default_desc", thumb: "standard" },
    ],
    items: [],
  },
  {
    id: "core/navigation.sidebar-conversations",
    domain: "navigation",
    scene: "chat",
    containerKind: "content_surface",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_sidebar_conversations",
    descKey: "settings-ui-layout.slot_sidebar_conversations_desc",
    icon: "chat",
    clients: ["web", "ios", "android", "harmony", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_conv_default", descKey: "settings-ui-layout.variant_conv_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_conv_compact", descKey: "settings-ui-layout.variant_conv_compact_desc", thumb: "compact" },
    ],
    limitConfig: {
      labelKey: "settings-ui-layout.limit_recent_chats",
      options: [3, 5, 8, 12, 0],
      defaultLimit: 5,
    },
    items: [
      {
        id: "protected/sidebar.main-chat",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_main_chat_reason",
        titleKey: "settings-ui-layout.item_sidebar_main_chat",
        descKey: "settings-ui-layout.item_sidebar_main_chat_desc",
        icon: "home",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_general", route: { category: "general" } },
      },
      {
        id: "core/navigation.conversation-display",
        titleKey: "settings-ui-layout.item_sidebar_row_display",
        descKey: "settings-ui-layout.item_sidebar_row_display_desc",
        icon: "sliders",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-create",
        titleKey: "settings-ui-layout.item_sidebar_new_chat",
        descKey: "settings-ui-layout.item_sidebar_new_chat_desc",
        icon: "compose",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/navigation.mobile-tab-bar",
    domain: "navigation",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_phone_tabs",
    descKey: "settings-ui-layout.slot_phone_tabs_desc",
    icon: "phone",
    clients: ["web", "ios", "android", "harmony"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_tabs_default", descKey: "settings-ui-layout.variant_tabs_default_desc", thumb: "standard" },
      { id: "icon-only", titleKey: "settings-ui-layout.variant_tabs_icon_only", descKey: "settings-ui-layout.variant_tabs_icon_only_desc", thumb: "compact" },
    ],
    limitConfig: {
      labelKey: "settings-ui-layout.limit_phone_tabs",
      options: [3, 4, 5],
      defaultLimit: 4,
    },
    items: [
      {
        id: "protected/phone.assistant",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_main_chat_reason",
        titleKey: "settings-ui-layout.item_phone_tab_assistant",
        descKey: "settings-ui-layout.item_phone_tab_assistant_desc",
        icon: "home",
        defaultVisibility: "pinned",
      },
      {
        id: "protected/phone.agents",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_agents_reason",
        titleKey: "settings-ui-layout.item_phone_tab_agents",
        descKey: "settings-ui-layout.item_phone_tab_agents_desc",
        icon: "agent",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.phone-messages",
        titleKey: "settings-ui-layout.item_phone_tab_messages",
        descKey: "settings-ui-layout.item_phone_tab_messages_desc",
        icon: "chat",
        defaultVisibility: "hidden",
        management: { labelKey: "settings-ui-layout.link_notifications", route: { category: "notifications" } },
      },
      {
        id: "core/navigation.phone-external-chats",
        titleKey: "settings-ui-layout.item_phone_tab_external",
        descKey: "settings-ui-layout.item_phone_tab_external_desc",
        icon: "at",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_integrations", route: { category: "integrations" } },
      },
      {
        id: "protected/phone.settings",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_settings_reason",
        titleKey: "settings-ui-layout.item_phone_tab_settings",
        descKey: "settings-ui-layout.item_phone_tab_settings_desc",
        icon: "gear",
        defaultVisibility: "pinned",
      },
    ],
  },

  // ── Chat & Messages ────────────────────────────────────
  {
    id: "core/conversation.header",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_chat_header",
    descKey: "settings-ui-layout.slot_chat_header_desc",
    icon: "window",
    clients: ["web", "ios", "android", "harmony", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_header_default", descKey: "settings-ui-layout.variant_header_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_header_compact", descKey: "settings-ui-layout.variant_header_compact_desc", thumb: "compact" },
      { id: "status", titleKey: "settings-ui-layout.variant_header_status", descKey: "settings-ui-layout.variant_header_status_desc", thumb: "enhanced" },
    ],
    limitConfig: {
      labelKey: "settings-ui-layout.limit_header_actions",
      options: [0, 2, 3, 4, 5, 6],
      defaultLimit: 4,
    },
    items: [
      {
        id: "protected/header.back",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_back_reason",
        titleKey: "settings-ui-layout.item_header_back",
        descKey: "settings-ui-layout.item_header_back_desc",
        icon: "sidebar",
        defaultVisibility: "pinned",
        formFactors: ["compact"],
      },
      {
        id: "core/conversation.tasks",
        titleKey: "settings-ui-layout.item_header_tasks",
        descKey: "settings-ui-layout.item_header_tasks_desc",
        icon: "todo",
        defaultVisibility: "pinned",
        compactVisibility: "more",
        management: {
          labelKey: "settings-ui-layout.link_automation",
          route: { category: "automation" },
        },
      },
      {
        id: "core/conversation.locate-in-sidebar",
        titleKey: "settings-ui-layout.item_header_locate",
        descKey: "settings-ui-layout.item_header_locate_desc",
        icon: "locate",
        defaultVisibility: "pinned",
        compactVisibility: "more",
        formFactors: ["regular"],
      },
      {
        id: "core/conversation.session-overview",
        titleKey: "settings-ui-layout.item_header_overview",
        descKey: "settings-ui-layout.item_header_overview_desc",
        icon: "layers",
        defaultVisibility: "pinned",
        compactVisibility: "more",
      },
      {
        id: "core/conversation.files",
        titleKey: "settings-ui-layout.item_header_files",
        descKey: "settings-ui-layout.item_header_files_desc",
        icon: "folder",
        defaultVisibility: "pinned",
        compactVisibility: "more",
      },
      {
        id: "core/conversation.new-chat",
        titleKey: "settings-ui-layout.item_header_new_chat",
        descKey: "settings-ui-layout.item_header_new_chat_desc",
        icon: "compose",
        defaultVisibility: "pinned",
        compactVisibility: "more",
      },
      {
        id: "core/conversation.share",
        titleKey: "settings-ui-layout.item_header_share",
        descKey: "settings-ui-layout.item_header_share_desc",
        icon: "share",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.find",
        titleKey: "settings-ui-layout.item_header_search",
        descKey: "settings-ui-layout.item_header_search_desc",
        icon: "search",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.knowledge",
        titleKey: "settings-ui-layout.item_header_kb",
        descKey: "settings-ui-layout.item_header_kb_desc",
        icon: "book",
        defaultVisibility: "more",
        management: registryLink("core/conversation.knowledge", {
          labelKey: "settings-ui-layout.link_knowledge",
          targetNameKey: "settings-ui-layout.item_header_kb",
        }),
      },
      {
        id: "core/conversation.ask-on-side",
        titleKey: "settings-ui-layout.item_header_side_chat",
        descKey: "settings-ui-layout.item_header_side_chat_desc",
        icon: "sideSessions",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.rename",
        titleKey: "settings-ui-layout.item_header_rename",
        descKey: "settings-ui-layout.item_header_rename_desc",
        icon: "pencil",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.export",
        titleKey: "settings-ui-layout.item_header_export",
        descKey: "settings-ui-layout.item_header_export_desc",
        icon: "download",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.archive",
        titleKey: "settings-ui-layout.item_header_archive",
        descKey: "settings-ui-layout.item_header_archive_desc",
        icon: "archive",
        defaultVisibility: "more",
      },
      {
        id: "protected/header.more",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_more_reason",
        titleKey: "settings-ui-layout.item_header_more",
        descKey: "settings-ui-layout.item_header_more_desc",
        icon: "more",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/message.footer",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_message_actions",
    descKey: "settings-ui-layout.slot_message_actions_desc",
    icon: "copy",
    clients: ["web", "ios", "android", "harmony", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_msg_default", descKey: "settings-ui-layout.variant_msg_default_desc", thumb: "standard" },
      { id: "labeled", titleKey: "settings-ui-layout.variant_msg_labeled", descKey: "settings-ui-layout.variant_msg_labeled_desc", thumb: "enhanced" },
    ],
    items: [
      { id: "core/message.copy", titleKey: "settings-ui-layout.item_msg_copy", descKey: "settings-ui-layout.item_msg_copy_desc", icon: "copy", defaultVisibility: "pinned" },
      { id: "core/message.fork", titleKey: "settings-ui-layout.item_msg_branch", descKey: "settings-ui-layout.item_msg_branch_desc", icon: "fork", defaultVisibility: "pinned" },
      { id: "core/message.quote", titleKey: "settings-ui-layout.item_msg_quote", descKey: "settings-ui-layout.item_msg_quote_desc", icon: "quote", defaultVisibility: "pinned" },
      { id: "core/message.translate", titleKey: "settings-ui-layout.item_msg_translate", descKey: "settings-ui-layout.item_msg_translate_desc", icon: "translate", defaultVisibility: "pinned", management: { labelKey: "settings-ui-layout.link_general", route: { category: "general", anchor: "settings-translation" } } },
      { id: "core/message.turn-usage", titleKey: "settings-ui-layout.item_msg_usage", descKey: "settings-ui-layout.item_msg_usage_desc", icon: "gauge", defaultVisibility: "pinned" },
      { id: "core/message.pin", titleKey: "settings-ui-layout.item_msg_pin", descKey: "settings-ui-layout.item_msg_pin_desc", icon: "pin", defaultVisibility: "more" },
      { id: "core/message.forward", titleKey: "settings-ui-layout.item_msg_forward", descKey: "settings-ui-layout.item_msg_forward_desc", icon: "forward", defaultVisibility: "more" },
      { id: "core/message.share-image", titleKey: "settings-ui-layout.item_msg_share_image", descKey: "settings-ui-layout.item_msg_share_image_desc", icon: "image", defaultVisibility: "more" },
      { id: "core/message.star", titleKey: "settings-ui-layout.item_msg_star", descKey: "settings-ui-layout.item_msg_star_desc", icon: "star", defaultVisibility: "more" },
      { id: "core/message.save-as-prompt", titleKey: "settings-ui-layout.item_msg_save_prompt", descKey: "settings-ui-layout.item_msg_save_prompt_desc", icon: "spark", defaultVisibility: "more", management: { labelKey: "settings-ui-layout.link_skills", route: { category: "skills", anchor: "saved-prompts" } } },
    ],
  },
  {
    id: "core/message.selection-toolbar",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_selection_bar",
    descKey: "settings-ui-layout.slot_selection_bar_desc",
    icon: "pencil",
    clients: ["web", "ios", "android"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_selection_default", descKey: "settings-ui-layout.variant_selection_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_selection_compact", descKey: "settings-ui-layout.variant_selection_compact_desc", thumb: "compact" },
    ],
    items: [
      { id: "core/message.selection-copy", titleKey: "settings-ui-layout.item_sel_copy", descKey: "settings-ui-layout.item_sel_copy_desc", icon: "copy", defaultVisibility: "pinned" },
      { id: "core/message.selection-share", titleKey: "settings-ui-layout.item_sel_share_image", descKey: "settings-ui-layout.item_sel_share_image_desc", icon: "share", defaultVisibility: "pinned" },
      { id: "core/message.selection-translate", titleKey: "settings-ui-layout.item_sel_translate", descKey: "settings-ui-layout.item_sel_translate_desc", icon: "translate", defaultVisibility: "pinned" },
      { id: "core/message.selection-ask-on-side", titleKey: "settings-ui-layout.item_sel_side_question", descKey: "settings-ui-layout.item_sel_side_question_desc", icon: "sideSessions", defaultVisibility: "pinned" },
      { id: "core/message.selection-add-image", titleKey: "settings-ui-layout.item_sel_add_image", descKey: "settings-ui-layout.item_sel_add_image_desc", icon: "image", defaultVisibility: "pinned" },
      {
        id: "protected/selection.save",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_save_reason",
        titleKey: "settings-ui-layout.item_sel_save",
        descKey: "settings-ui-layout.item_sel_save_desc",
        icon: "check",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/conversation.interactive-cards",
    domain: "chat",
    scene: "chat",
    containerKind: "content_surface",
    owner: "ui_placements",
    hostProtectedSurface: true,
    titleKey: "settings-ui-layout.slot_interaction_card",
    descKey: "settings-ui-layout.slot_interaction_card_desc",
    icon: "shield",
    clients: ["web", "ios", "android", "harmony", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_card_default", descKey: "settings-ui-layout.variant_card_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_card_compact", descKey: "settings-ui-layout.variant_card_compact_desc", thumb: "compact" },
    ],
    items: [
      {
        id: "protected/interaction.approve",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_approval_reason",
        titleKey: "settings-ui-layout.item_interaction_approve",
        descKey: "settings-ui-layout.item_interaction_approve_desc",
        icon: "shield",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_permissions", route: { category: "safety" } },
      },
      {
        id: "protected/interaction.steps",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_steps_reason",
        titleKey: "settings-ui-layout.item_interaction_tool_row",
        descKey: "settings-ui-layout.item_interaction_tool_row_desc",
        icon: "tool",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/composer.actions",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_composer",
    descKey: "settings-ui-layout.slot_composer_desc",
    icon: "compose",
    clients: ["web", "ios", "android", "harmony", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_composer_default", descKey: "settings-ui-layout.variant_composer_default_desc", thumb: "standard" },
      { id: "pill", titleKey: "settings-ui-layout.variant_composer_pill", descKey: "settings-ui-layout.variant_composer_pill_desc", thumb: "pill" },
      { id: "quick-bar", titleKey: "settings-ui-layout.variant_composer_plugin", descKey: "settings-ui-layout.variant_composer_plugin_desc", thumb: "enhanced" },
    ],
    items: [
      {
        id: "core/composer.open-attachments",
        titleKey: "settings-ui-layout.item_composer_attach",
        descKey: "settings-ui-layout.item_composer_attach_desc",
        icon: "plus",
        defaultVisibility: "pinned",
      },
      {
        id: "core/composer.model",
        titleKey: "settings-ui-layout.item_composer_model",
        descKey: "settings-ui-layout.item_composer_model_desc",
        icon: "layers",
        defaultVisibility: "pinned",
        management: registryLink("core/composer.model", {
          labelKey: "settings-ui-layout.link_models",
          targetNameKey: "settings-ui-layout.item_composer_model",
        }),
      },
      {
        id: "module/voice/dictation",
        titleKey: "settings-ui-layout.item_composer_voice",
        descKey: "settings-ui-layout.item_composer_voice_desc",
        icon: "mic",
        defaultVisibility: "pinned",
        management: registryLink("module/voice/dictation", {
          labelKey: "settings-ui-layout.link_voice_module",
          targetNameKey: "settings-ui-layout.item_composer_voice",
        }),
      },
      {
        id: "core/composer.context-meter",
        titleKey: "settings-ui-layout.item_composer_context",
        descKey: "settings-ui-layout.item_composer_context_desc",
        icon: "gauge",
        defaultVisibility: "pinned",
      },
      {
        id: "core/composer.attach-local",
        titleKey: "settings-ui-layout.item_composer_add_files",
        descKey: "settings-ui-layout.item_composer_add_files_desc",
        icon: "clip",
        defaultVisibility: "more",
      },
      {
        id: "core/composer.attach-plan",
        titleKey: "settings-ui-layout.item_composer_plan_mode",
        descKey: "settings-ui-layout.item_composer_plan_mode_desc",
        icon: "checklist",
        defaultVisibility: "more",
      },
      {
        id: "core/composer.reference-file",
        titleKey: "settings-ui-layout.item_composer_mention_files",
        descKey: "settings-ui-layout.item_composer_mention_files_desc",
        icon: "file",
        defaultVisibility: "more",
      },
      {
        id: "core/composer.reference-session",
        titleKey: "settings-ui-layout.item_composer_mention_sessions",
        descKey: "settings-ui-layout.item_composer_mention_sessions_desc",
        icon: "chat",
        defaultVisibility: "more",
      },
      {
        id: "core/composer.reference-skill",
        titleKey: "settings-ui-layout.item_composer_skills",
        descKey: "settings-ui-layout.item_composer_skills_desc",
        icon: "bolt",
        defaultVisibility: "more",
        management: { labelKey: "settings-ui-layout.link_skills", route: { category: "skills" } },
      },
      {
        id: "protected/composer.send",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_send_reason",
        titleKey: "settings-ui-layout.item_composer_send",
        descKey: "settings-ui-layout.item_composer_send_desc",
        icon: "send",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/conversation.overlay",
    domain: "chat",
    scene: "chat",
    containerKind: "content_surface",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_overlays",
    descKey: "settings-ui-layout.slot_overlays_desc",
    icon: "gauge",
    clients: ["web", "ios", "android", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_overlay_native", descKey: "settings-ui-layout.variant_overlay_native_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_overlay_compact", descKey: "settings-ui-layout.variant_overlay_compact_desc", thumb: "compact" },
      { id: "breakdown", titleKey: "settings-ui-layout.variant_overlay_breakdown", descKey: "settings-ui-layout.variant_overlay_breakdown_desc", thumb: "enhanced" },
    ],
    items: [],
  },

  // ── Files & Workspace ──────────────────────────────────
  {
    id: "core/files.preview-toolbar",
    domain: "workspace",
    scene: "files",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_file_toolbar",
    descKey: "settings-ui-layout.slot_file_toolbar_desc",
    icon: "file",
    clients: ["web", "ios", "android", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_file_toolbar_default", descKey: "settings-ui-layout.variant_file_toolbar_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_file_toolbar_compact", descKey: "settings-ui-layout.variant_file_toolbar_compact_desc", thumb: "compact" },
    ],
    items: [
      { id: "core/files.view-mode", titleKey: "settings-ui-layout.item_file_view_mode", descKey: "settings-ui-layout.item_file_view_mode_desc", icon: "code", defaultVisibility: "pinned" },
      { id: "core/files.edit", titleKey: "settings-ui-layout.item_file_edit", descKey: "settings-ui-layout.item_file_edit_desc", icon: "pencil", defaultVisibility: "pinned" },
      { id: "core/files.review-comments", titleKey: "settings-ui-layout.item_file_comments", descKey: "settings-ui-layout.item_file_comments_desc", icon: "chat", defaultVisibility: "pinned" },
      { id: "core/files.publish-review", titleKey: "settings-ui-layout.item_file_publish_review", descKey: "settings-ui-layout.item_file_publish_review_desc", icon: "share", defaultVisibility: "more" },
      { id: "core/files.preview-reload", titleKey: "settings-ui-layout.item_file_reload", descKey: "settings-ui-layout.item_file_reload_desc", icon: "retry", defaultVisibility: "more" },
      { id: "core/files.preview-history", titleKey: "settings-ui-layout.item_file_history", descKey: "settings-ui-layout.item_file_history_desc", icon: "history", defaultVisibility: "more" },
    ],
  },
  {
    id: "core/files.preview",
    domain: "workspace",
    scene: "files",
    containerKind: "content_surface",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_file_preview",
    descKey: "settings-ui-layout.slot_file_preview_desc",
    icon: "read",
    clients: ["web", "ios", "android", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_preview_native", descKey: "settings-ui-layout.variant_preview_native_desc", thumb: "standard" },
      { id: "outline", titleKey: "settings-ui-layout.variant_preview_outline", descKey: "settings-ui-layout.variant_preview_outline_desc", thumb: "compact" },
      { id: "enhanced", titleKey: "settings-ui-layout.variant_preview_enhanced", descKey: "settings-ui-layout.variant_preview_enhanced_desc", thumb: "enhanced" },
    ],
    items: [],
  },
  {
    id: "core/inbox.list-toolbar",
    domain: "workspace",
    scene: "inbox",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_inbox_toolbar",
    descKey: "settings-ui-layout.slot_inbox_toolbar_desc",
    icon: "inbox",
    clients: ["web", "ios", "android", "harmony"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_inbox_default", descKey: "settings-ui-layout.variant_inbox_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_inbox_compact", descKey: "settings-ui-layout.variant_inbox_compact_desc", thumb: "compact" },
    ],
    items: [
      { id: "core/inbox.filters", titleKey: "settings-ui-layout.item_inbox_filters", descKey: "settings-ui-layout.item_inbox_filters_desc", icon: "filter", defaultVisibility: "pinned" },
      { id: "core/inbox.search", titleKey: "settings-ui-layout.item_inbox_search", descKey: "settings-ui-layout.item_inbox_search_desc", icon: "search", defaultVisibility: "pinned" },
      { id: "core/inbox.folders", titleKey: "settings-ui-layout.item_inbox_folders", descKey: "settings-ui-layout.item_inbox_folders_desc", icon: "folder", defaultVisibility: "pinned" },
      { id: "core/inbox.source-scopes", titleKey: "settings-ui-layout.item_inbox_sources", descKey: "settings-ui-layout.item_inbox_sources_desc", icon: "layers", defaultVisibility: "pinned", management: { labelKey: "settings-ui-layout.link_notifications", route: { category: "notifications" } } },
    ],
  },
];

const REGION_BY_ID = new Map<string, WorkbenchRegionDef>(WORKBENCH_REGIONS.map((r) => [r.id, r]));
const ITEM_LOOKUP = new Map<string, { region: WorkbenchRegionDef; item: WorkbenchItemDef }>();

for (const region of WORKBENCH_REGIONS) {
  for (const item of region.items) {
    ITEM_LOOKUP.set(item.id, { region, item });
  }
}

export function getWorkbenchRegion(id: string): WorkbenchRegionDef | undefined {
  return REGION_BY_ID.get(id);
}

export function getWorkbenchItem(id: string): { region: WorkbenchRegionDef; item: WorkbenchItemDef } | undefined {
  return ITEM_LOOKUP.get(id);
}
