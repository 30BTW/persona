// Side-effect-free 1:1 Persona visual preview canvas for InterfaceLayoutPage (#28869 Phase 2-a2).
// Mounts only pure presentational components (ChatHeaderActions, PhoneTabBarView, InboxBar, ModelPill,
// TurnUsageDetails, IconButton, Menu, Pill) and pure visual shells — never imports giant stateful containers
// (Sidebar, ChatView, Composer, ReplyBar, FileView), so opening the preview never fires network requests,
// writes drafts, reads real files, or starts timers. Header folding is driven strictly by pre-scale logicalWidth
// so 54% zoom and 100% zoom always produce identical visible buttons and overflow menus.
import { useState, type MouseEvent, type ReactNode } from "react";
import { t } from "../../i18n";
import type { BarChoice, BarEntry } from "../../lib/inbox-bar";
import type { TurnCost, UsageSummary } from "../../lib/turn-cost";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";
import { IconButton, Menu, Pill, SidebarFoldChevron, cx, useMenu, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { PhoneTabBarView } from "../PhoneTabBar";
import type { PageArrangement } from "../SidebarPageList";
import { ChatHeaderActions } from "../chat/ChatHeaderActions";
import { CONVERSATION_TASKS, resolveChatHeaderPlacement } from "../chat/conversation-header-placements";
import { ModelPill } from "../chat/ModelPill";
import { TurnUsageDetails } from "../chat/TurnUsageDetails";
import { InboxBar } from "../inbox/InboxBar";
import type { WorkbenchScene } from "./interface-layout-catalog";
import type { ResolvedWorkbenchItem, ResolvedWorkbenchRegion } from "./interface-layout-model";

export const DESKTOP_BASE_W = 1280;
export const DESKTOP_BASE_H = 760;
export const PHONE_BASE_W = 390;
export const PHONE_BASE_H = 844;
const SIDEBAR_W = 284;
const RAIL_W = 58;
const FILE_SIDEPANEL_W = 444;

const SAMPLE_USAGE_SUMMARY: UsageSummary = {
  models: [
    {
      model: "claude-sonnet-4-5",
      in: 14200,
      out: 2150,
      cache_read: 48600,
      cache_write: 3200,
      cache_write_1h: 0,
    },
  ],
};

const SAMPLE_TURN_COST: TurnCost = {
  total: 0.042,
  models: [{ model: "claude-sonnet-4-5", cost: 0.042 }],
};

const SAMPLE_INBOX_ENTRIES: BarEntry[] = [
  { id: "action", count: 2, tone: "needs" },
  { id: "working", count: 3, tone: "neutral" },
  { id: "fyi", count: 5, tone: "neutral" },
  { id: "done", count: 0, tone: null },
  { id: "all", count: 10, tone: null },
];

export const navPagePlacementId = (pageKey: string) => `nav:${pageKey}`;
export const parseNavPagePlacementId = (itemId: string): string | null =>
  itemId.startsWith("nav:") ? itemId.slice(4) : null;

export interface InterfaceLayoutPreviewProps {
  assistantName: string;
  formFactor: UIPlacementFormFactor;
  scene: WorkbenchScene;
  regionsById: ReadonlyMap<string, ResolvedWorkbenchRegion>;
  navArrangement: PageArrangement;
  activeRegionId: string;
  focusedItemId: string | null;
  showHidden: boolean;
  /** Currently pinned assistant-private Saved Prompts for the composer shortcut strip preview (empty by default). */
  pinnedSavedPrompts?: readonly { id: string; name: string }[];
  onSelectZone: (regionId: string) => void;
  onSelectItem: (regionId: string, itemId: string, anchor: HTMLElement | null) => void;
}

function PreviewZone({
  regionId,
  activeRegionId,
  focusedItemId,
  className,
  onSelectZone,
  children,
}: {
  regionId: string;
  activeRegionId: string;
  focusedItemId: string | null;
  className?: string;
  /** Currently pinned assistant-private Saved Prompts for the composer shortcut strip preview (empty by default). */
  pinnedSavedPrompts?: readonly { id: string; name: string }[];
  onSelectZone: (regionId: string) => void;
  children: ReactNode;
}) {
  const isActive = activeRegionId === regionId;
  const hasFocus = isActive && focusedItemId !== null;
  return (
    <div
      className={cx("uil-governed-zone", className)}
      data-uil-slot={regionId}
      data-zone-active={isActive ? "true" : undefined}
      data-zone-highlighted={isActive ? "true" : undefined}
      data-zone-has-focus={hasFocus ? "true" : undefined}
      onClick={(e) => {
        if ((e.target as HTMLElement | null)?.closest("[data-ui-placement]")) return;
        e.stopPropagation();
        onSelectZone(regionId);
      }}
    >
      {children}
    </div>
  );
}

function visibleForBar(
  items: readonly ResolvedWorkbenchItem[],
  showHidden: boolean,
  limit?: number,
): { exposed: ResolvedWorkbenchItem[]; overflow: ResolvedWorkbenchItem[] } {
  const pinned: ResolvedWorkbenchItem[] = [];
  const more: ResolvedWorkbenchItem[] = [];
  for (const entry of items) {
    if (entry.item.id === "protected/header.more" || entry.item.id === "protected/header.back") continue;
    if (entry.visibility === "pinned") {
      pinned.push(entry);
    } else if (entry.visibility === "more") {
      more.push(entry);
    } else if (showHidden) {
      pinned.push(entry);
    }
  }
  const effectiveLimit = limit !== undefined && limit > 0 ? limit : undefined;
  const exposed = effectiveLimit !== undefined ? pinned.slice(0, effectiveLimit) : pinned;
  const spilled = effectiveLimit !== undefined ? pinned.slice(effectiveLimit) : [];
  return { exposed, overflow: [...spilled, ...more] };
}

function makeMenuItems(
  regionId: string,
  entries: readonly ResolvedWorkbenchItem[],
  onSelectItem: (regionId: string, itemId: string, anchor: HTMLElement | null) => void,
  triggerAnchor: HTMLElement | null,
): MenuItem[] {
  return entries.map((entry) => ({
    key: entry.item.id,
    label: t(entry.item.titleKey),
    icon: entry.item.icon,
    danger: entry.item.id === "core/conversation.archive",
    onSelect: () => onSelectItem(regionId, entry.item.id, triggerAnchor),
  }));
}

export function InterfaceLayoutPreview({
  assistantName,
  formFactor,
  scene,
  regionsById,
  navArrangement,
  activeRegionId,
  focusedItemId,
  showHidden,
  pinnedSavedPrompts,
  onSelectZone,
  onSelectItem,
}: InterfaceLayoutPreviewProps) {
  const [inboxChoice, setInboxChoice] = useState<BarChoice>("action");
  const [moreNavOpen, setMoreNavOpen] = useState(true);
  const headerMoreMenu = useMenu();
  const replyMoreMenu = useMenu();
  const composerPlusMenu = useMenu();
  const fileMoreMenu = useMenu();

  const sidebarHeaderRegion = regionsById.get("core/navigation.sidebar-header")!;
  const sidebarConvRegion = regionsById.get("core/navigation.sidebar-conversations")!;
  const phoneTabsRegion = regionsById.get("core/navigation.mobile-tab-bar")!;
  const chatHeaderRegion = regionsById.get("core/conversation.header")!;
  const messageFooterRegion = regionsById.get("core/message.footer")!;
  const selectionRegion = regionsById.get("core/message.selection-toolbar")!;
  const interactionRegion = regionsById.get("core/conversation.interactive-cards")!;
  const composerRegion = regionsById.get("core/composer.actions")!;
  const overlayRegion = regionsById.get("core/conversation.overlay")!;
  const fileToolbarRegion = regionsById.get("core/files.preview-toolbar")!;
  const filePreviewRegion = regionsById.get("core/files.preview")!;
  const inboxRegion = regionsById.get("core/inbox.list-toolbar")!;

  const sidebarAsRail = sidebarHeaderRegion.variant === "rail";
  const sidebarCompact = sidebarHeaderRegion.variant === "compact";
  const sidebarWidth = sidebarAsRail ? RAIL_W : SIDEBAR_W;

  // Logical width before CSS scale(): identical at 54% zoom and 100% zoom so header folding never drifts.
  const chatLogicalWidth =
    formFactor === "compact"
      ? PHONE_BASE_W
      : scene === "files"
        ? DESKTOP_BASE_W - sidebarWidth - FILE_SIDEPANEL_W
        : DESKTOP_BASE_W - sidebarWidth;

  const pickItem = (regionId: string, itemId: string) => (e: MouseEvent<HTMLElement>) => {
    e.preventDefault();
    e.stopPropagation();
    onSelectItem(regionId, itemId, e.currentTarget);
  };

  // Resolve the live migrated `core/conversation.tasks` entry through the exact production helper
  // `resolveChatHeaderPlacement` + `<ChatHeaderActions />` (#28913).
  const tasksEntry = chatHeaderRegion.items.find((entry) => entry.item.id === CONVERSATION_TASKS);
  const tasksVisibility: UIPlacementVisibility = tasksEntry?.visibility ?? (formFactor === "compact" ? "more" : "pinned");
  const tasksProjected = {
    compact: formFactor === "compact" ? tasksVisibility : ("more" as UIPlacementVisibility),
    regular: formFactor === "regular" ? tasksVisibility : ("pinned" as UIPlacementVisibility),
  };
  const resolvedTasks = resolveChatHeaderPlacement(
    chatLogicalWidth,
    tasksVisibility === "hidden" && !showHidden
      ? undefined
      : {
          id: CONVERSATION_TASKS,
          checked: focusedItemId === CONVERSATION_TASKS,
          onSelect: () => {
            const anchor = document.querySelector<HTMLElement>(`[data-ui-placement="${CONVERSATION_TASKS}"]`) ?? headerMoreMenu.anchor;
            onSelectItem("core/conversation.header", CONVERSATION_TASKS, anchor);
          },
        },
    tasksVisibility === "hidden" && showHidden
      ? { compact: "pinned", regular: "pinned" }
      : tasksProjected,
  );

  // Other header controls follow the same logical width threshold (< 640px folds secondary controls into ⋯).
  const otherHeaderItems = chatHeaderRegion.items.filter((entry) => entry.item.id !== CONVERSATION_TASKS);
  const headerSplit = visibleForBar(
    otherHeaderItems,
    showHidden,
    chatHeaderRegion.limit !== undefined && chatHeaderRegion.limit > 0
      ? Math.max(0, chatHeaderRegion.limit - (resolvedTasks.toolbar ? 1 : 0))
      : chatHeaderRegion.limit === 0
        ? 0
        : undefined,
  );
  const compactHeader = resolvedTasks.compact;
  const exposedOtherHeader = compactHeader ? [] : headerSplit.exposed;
  const overflowOtherHeader = compactHeader ? [...headerSplit.exposed, ...headerSplit.overflow] : headerSplit.overflow;

  const headerOverflowMenuItems: MenuItem[] = [
    ...resolvedTasks.overflow.map((action) => ({
      key: action.key,
      label: action.label,
      icon: action.icon,
      checked: action.checked,
      onSelect: () => onSelectItem("core/conversation.header", action.key, headerMoreMenu.anchor),
    })),
    ...makeMenuItems("core/conversation.header", overflowOtherHeader, onSelectItem, headerMoreMenu.anchor),
  ];

  const exposedHeaderIds = [
    ...(resolvedTasks.toolbar ? [resolvedTasks.toolbar.key] : []),
    ...exposedOtherHeader.map((e) => e.item.id),
  ];
  const overflowHeaderIds = headerOverflowMenuItems.map((m) => m.key);

  const sidebarHeaderButtons = sidebarHeaderRegion.items.filter(
    (entry) => entry.item.id !== "core/navigation.switch-assistant" && (entry.visibility !== "hidden" || showHidden),
  );

  const sampleRecentChats = [
    { id: "c1", title: t("settings-ui-layout.sample_header_title"), time: "2m", active: true },
    { id: "c2", title: t("settings-ui-layout.sample_recent_chat_2"), time: "18m", active: false },
    { id: "c3", title: t("settings-ui-layout.sample_recent_chat_3"), time: "1h", active: false },
    { id: "c4", title: t("settings-ui-layout.sample_recent_chat_4"), time: "3h", active: false },
    { id: "c5", title: t("settings-ui-layout.sample_recent_chat_5"), time: "1d", active: false },
  ];
  const convLimit = sidebarConvRegion.limit ?? 5;
  const shownChats = convLimit > 0 ? sampleRecentChats.slice(0, convLimit) : sampleRecentChats;

  // ── Pure Sidebar / Rail Preview ────────────────────────
  const sidebarPreview = sidebarAsRail ? (
    <div className="uil-real-sidebar-col" data-rail="true" data-testid="uil-preview-rail">
      <PreviewZone
        regionId="core/navigation.sidebar-header"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className="flex h-full flex-col items-center gap-2 py-3"
      >
        <button
          type="button"
          className="uil-preview-avatar"
          data-ui-placement="core/navigation.switch-assistant"
          data-ui-protected="true"
          data-ui-focused={focusedItemId === "core/navigation.switch-assistant" ? "true" : undefined}
          onClick={pickItem("core/navigation.sidebar-header", "core/navigation.switch-assistant")}
        >
          {assistantName.slice(0, 1).toUpperCase()}
        </button>
        {sidebarHeaderButtons.map((entry) => (
          <div
            key={entry.item.id}
            data-ui-placement={entry.item.id}
            data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
            data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
            onClick={pickItem("core/navigation.sidebar-header", entry.item.id)}
          >
            <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} onClick={() => {}} />
          </div>
        ))}
        <span className="my-1 h-px w-6 bg-line" aria-hidden="true" />
        {navArrangement.top.slice(0, 4).map((page) => {
          const itemId = navPagePlacementId(page.k);
          return (
            <div
              key={page.k}
              data-ui-placement={itemId}
              data-ui-focused={focusedItemId === itemId ? "true" : undefined}
              onClick={pickItem("core/navigation.sidebar-pages", itemId)}
            >
              <IconButton icon={page.icon} label={page.label} onClick={() => {}} />
            </div>
          );
        })}
      </PreviewZone>
    </div>
  ) : (
    <div className="uil-real-sidebar-col" data-testid="uil-preview-sidebar">
      <div className={cx("flex h-full flex-col px-2.5 py-2.5", sidebarCompact && "gap-0.5")}>
        {/* Sidebar Header */}
        <PreviewZone
          regionId="core/navigation.sidebar-header"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="mb-2 flex items-center justify-between gap-1 px-1 py-1"
        >
          <button
            type="button"
            className="flex min-w-0 items-center gap-2 rounded-row px-1.5 py-1 text-left hover:bg-hover"
            data-ui-placement="core/navigation.switch-assistant"
            data-ui-protected="true"
            data-ui-focused={focusedItemId === "core/navigation.switch-assistant" ? "true" : undefined}
            onClick={pickItem("core/navigation.sidebar-header", "core/navigation.switch-assistant")}
          >
            <span className="uil-preview-avatar">{assistantName.slice(0, 1).toUpperCase()}</span>
            <span className="truncate text-meta font-semibold text-ink">{assistantName}</span>
            <Icon name="chevron" size={12} className="shrink-0 text-ink-3" />
          </button>
          <div className="flex shrink-0 items-center gap-0.5">
            {sidebarHeaderButtons.map((entry) => (
              <div
                key={entry.item.id}
                data-ui-placement={entry.item.id}
                data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-header", entry.item.id)}
              >
                <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={26} iconSize={14} onClick={() => {}} />
              </div>
            ))}
          </div>
        </PreviewZone>

        {/* Sidebar Grouped Navigation (live from sidebar-pages.ts!) */}
        <PreviewZone
          regionId="core/navigation.sidebar-pages"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="mb-2 flex flex-col gap-px"
        >
          {navArrangement.top.map((page) => {
            const itemId = navPagePlacementId(page.k);
            return (
              <button
                key={page.k}
                type="button"
                className="uil-preview-nav-row"
                data-ui-placement={itemId}
                data-ui-focused={focusedItemId === itemId ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-pages", itemId)}
              >
                <Icon name={page.icon} size={14} className="shrink-0 text-ink-3" />
                <span className="min-w-0 flex-1 truncate">{page.label}</span>
              </button>
            );
          })}
          {navArrangement.groups.map((grp) => (
            <div key={grp.id} className="mt-1 flex flex-col gap-px">
              <div className="flex items-center gap-1.5 px-2 py-1 text-submeta font-medium text-ink-3">
                <SidebarFoldChevron open size={10} stroke={2.2} />
                <span className="truncate">{grp.title || grp.id}</span>
              </div>
              <div className="flex flex-col gap-px pl-3">
                {grp.pages.map((page) => {
                  const itemId = navPagePlacementId(page.k);
                  return (
                    <button
                      key={page.k}
                      type="button"
                      className="uil-preview-nav-row"
                      data-ui-placement={itemId}
                      data-ui-focused={focusedItemId === itemId ? "true" : undefined}
                      onClick={pickItem("core/navigation.sidebar-pages", itemId)}
                    >
                      <Icon name={page.icon} size={14} className="shrink-0 text-ink-3" />
                      <span className="min-w-0 flex-1 truncate">{page.label}</span>
                    </button>
                  );
                })}
              </div>
            </div>
          ))}
          {navArrangement.more.length > 0 && (
            <div className="mt-1 flex flex-col gap-px">
              <button
                type="button"
                className="flex items-center gap-1.5 rounded-row px-2 py-1 text-left text-submeta font-medium text-ink-3 hover:bg-hover"
                onClick={(e) => {
                  e.stopPropagation();
                  setMoreNavOpen((v) => !v);
                }}
              >
                <SidebarFoldChevron open={moreNavOpen} size={10} stroke={2.2} />
                <span>{t("settings-ui-layout.nav_group_more")}</span>
                <span className="ml-auto tabular-nums">{navArrangement.more.length}</span>
              </button>
              {moreNavOpen && (
                <div className="flex flex-col gap-px pl-3">
                  {navArrangement.more.slice(0, 4).map((page) => {
                    const itemId = navPagePlacementId(page.k);
                    return (
                      <button
                        key={page.k}
                        type="button"
                        className="uil-preview-nav-row"
                        data-ui-placement={itemId}
                        data-ui-focused={focusedItemId === itemId ? "true" : undefined}
                        onClick={pickItem("core/navigation.sidebar-pages", itemId)}
                      >
                        <Icon name={page.icon} size={14} className="shrink-0 text-ink-3" />
                        <span className="min-w-0 flex-1 truncate">{page.label}</span>
                      </button>
                    );
                  })}
                </div>
              )}
            </div>
          )}
        </PreviewZone>

        {/* Sidebar Conversation List */}
        <PreviewZone
          regionId="core/navigation.sidebar-conversations"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="mt-1 flex min-h-0 flex-1 flex-col gap-1 overflow-hidden border-t border-line pt-2"
        >
          <div className="flex items-center justify-between px-2">
            <span className="text-submeta font-medium text-ink-3">{t("settings-ui-layout.slot_sidebar_conversations")}</span>
            <div className="flex items-center gap-0.5">
              {sidebarConvRegion.items
                .filter((e) => !e.item.hostProtected && (e.visibility !== "hidden" || showHidden))
                .map((entry) => (
                  <div
                    key={entry.item.id}
                    data-ui-placement={entry.item.id}
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/navigation.sidebar-conversations", entry.item.id)}
                  >
                    <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={22} iconSize={12} onClick={() => {}} />
                  </div>
                ))}
            </div>
          </div>

          <button
            type="button"
            className="uil-preview-nav-row uil-preview-nav-row-active"
            data-ui-placement="protected/sidebar.main-chat"
            data-ui-protected="true"
            data-ui-focused={focusedItemId === "protected/sidebar.main-chat" ? "true" : undefined}
            onClick={pickItem("core/navigation.sidebar-conversations", "protected/sidebar.main-chat")}
          >
            <Icon name="home" size={14} className="shrink-0 text-ink" />
            <span className="min-w-0 flex-1 truncate font-medium text-ink">{t("settings-ui-layout.item_sidebar_main_chat")}</span>
          </button>

          <div className="flex flex-col gap-px overflow-hidden">
            {shownChats.map((chat) => (
              <div
                key={chat.id}
                className={cx(
                  "flex items-center justify-between gap-2 rounded-row px-2 text-label text-ink-2",
                  sidebarConvRegion.variant === "compact" ? "py-1" : "py-1.5",
                  chat.active && "bg-hover-2 text-ink",
                )}
              >
                <span className="min-w-0 truncate">{chat.title}</span>
                <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{chat.time}</span>
              </div>
            ))}
          </div>
        </PreviewZone>
      </div>
    </div>
  );

  // ── Chat Header Preview (Real ChatHeaderActions + Logical Width) ──
  const headerCompactStyle = chatHeaderRegion.variant === "compact";
  const headerStatusStyle = chatHeaderRegion.variant === "status";
  const chatHeader = (
    <PreviewZone
      regionId="core/conversation.header"
      activeRegionId={activeRegionId}
      focusedItemId={focusedItemId}
      onSelectZone={onSelectZone}
    >
      <div
        className={cx(
          "flex shrink-0 items-center justify-between gap-2 border-b border-line bg-page px-4",
          headerCompactStyle ? "h-10" : "h-12",
        )}
        data-testid="uil-preview-chat-header"
        data-logical-width={String(chatLogicalWidth)}
        data-header-exposed-ids={exposedHeaderIds.join(",")}
        data-header-overflow-ids={overflowHeaderIds.join(",")}
      >
        <div className="flex min-w-0 flex-1 items-center gap-2">
          {formFactor === "compact" && (
            <div
              data-ui-placement="protected/header.back"
              data-ui-protected="true"
              data-ui-focused={focusedItemId === "protected/header.back" ? "true" : undefined}
              onClick={pickItem("core/conversation.header", "protected/header.back")}
            >
              <IconButton icon="sidebar" label={t("settings-ui-layout.item_header_back")} onClick={() => {}} />
            </div>
          )}
          <span className="truncate text-meta font-semibold text-ink">{t("settings-ui-layout.sample_header_title")}</span>
          {headerStatusStyle && (
            <Pill tone="accent">{t("settings-ui-layout.ribbon_header_status")}</Pill>
          )}
        </div>

        <div className="flex shrink-0 items-center gap-1">
          {resolvedTasks.toolbar && (
            <div
              data-ui-placement={CONVERSATION_TASKS}
              data-ui-focused={focusedItemId === CONVERSATION_TASKS ? "true" : undefined}
              data-ui-ghost={showHidden && tasksVisibility === "hidden" ? "true" : undefined}
            >
              <ChatHeaderActions action={resolvedTasks.toolbar} />
            </div>
          )}
          {exposedOtherHeader.map((entry) => (
            <div
              key={entry.item.id}
              data-ui-placement={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/conversation.header", entry.item.id)}
            >
              <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} onClick={() => {}} />
            </div>
          ))}
          <div
            data-ui-placement="protected/header.more"
            data-ui-protected="true"
            data-ui-focused={focusedItemId === "protected/header.more" ? "true" : undefined}
          >
            <IconButton
              icon="more"
              label={t("settings-ui-layout.item_header_more")}
              active={Boolean(headerMoreMenu.anchor)}
              onClick={(e) => {
                e.stopPropagation();
                onSelectZone("core/conversation.header");
                headerMoreMenu.open(e);
              }}
            />
          </div>
          {headerMoreMenu.anchor && headerOverflowMenuItems.length > 0 && (
            <Menu
              anchor={headerMoreMenu.anchor}
              onClose={headerMoreMenu.close}
              align="right"
              width={216}
              items={headerOverflowMenuItems}
            />
          )}
        </div>
      </div>
    </PreviewZone>
  );

  // ── Message Actions & Composer Previews ────────────────
  const replySplit = visibleForBar(messageFooterRegion.items, showHidden);
  const replyLabeled = messageFooterRegion.variant === "labeled";
  const replyMoreItems = makeMenuItems("core/message.footer", replySplit.overflow, onSelectItem, replyMoreMenu.anchor);

  const selectionVisible = selectionRegion.items.filter((e) => e.visibility !== "hidden" || showHidden);

  const composerPinned = composerRegion.items.filter(
    (e) =>
      e.item.id !== "protected/composer.send" &&
      e.item.id !== "core/composer.open-attachments" &&
      e.item.id !== "core/composer.model" &&
      (e.visibility === "pinned" || (showHidden && e.visibility === "hidden")),
  );
  const composerModel = composerRegion.items.find((e) => e.item.id === "core/composer.model");
  const composerAttach = composerRegion.items.find((e) => e.item.id === "core/composer.open-attachments");
  const composerMenuEntries = composerRegion.items.filter(
    (e) => e.visibility === "more" || (showHidden && e.visibility === "hidden" && e.item.defaultVisibility === "more"),
  );
  const composerPlusItems = makeMenuItems("core/composer.actions", composerMenuEntries, onSelectItem, composerPlusMenu.anchor);

  const chatPane = (
    <div className="uil-real-main-col">
      {chatHeader}
      <div className="uil-real-chat-body">
        <div className="uil-real-user-row">
          <div className="uil-real-user-bubble">{t("settings-ui-layout.sample_user_msg")}</div>
        </div>

        <div className="uil-real-assistant-block">
          <div className="flex flex-col gap-1.5 text-meta leading-relaxed text-ink">
            <p className="m-0">{t("settings-ui-layout.sample_assistant_lead")}</p>
            <ul className="m-0 flex flex-col gap-1 pl-4">
              <li>{t("settings-ui-layout.sample_assistant_bullet_1")}</li>
              <li>{t("settings-ui-layout.sample_assistant_bullet_2")}</li>
            </ul>
          </div>

          {/* Approval & Action Cards (host-protected surface) */}
          <PreviewZone
            regionId="core/conversation.interactive-cards"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="flex flex-col gap-2"
          >
            <div
              className={cx(
                "flex items-center gap-2 rounded-control border border-line bg-inset px-3 text-label text-ink-2",
                interactionRegion.variant === "compact" ? "py-1.5" : "py-2",
              )}
              data-ui-placement="protected/interaction.steps"
              data-ui-protected="true"
              data-ui-focused={focusedItemId === "protected/interaction.steps" ? "true" : undefined}
              onClick={pickItem("core/conversation.interactive-cards", "protected/interaction.steps")}
            >
              <Icon name="tool" size={13} className="shrink-0 text-ink-3" />
              <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_action_step")}</span>
              <Icon name="chevron" size={12} className="shrink-0 text-ink-3" />
            </div>

            <div
              className={cx(
                "flex flex-col gap-2 rounded-card border border-line bg-surface shadow-card",
                interactionRegion.variant === "compact" ? "px-3 py-2" : "px-3.5 py-3",
              )}
              data-ui-placement="protected/interaction.approve"
              data-ui-protected="true"
              data-ui-focused={focusedItemId === "protected/interaction.approve" ? "true" : undefined}
              onClick={pickItem("core/conversation.interactive-cards", "protected/interaction.approve")}
            >
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-1.5 text-label font-medium text-ink">
                  <Icon name="shield" size={13} className="text-accent-ink" />
                  <span>{t("settings-ui-layout.sample_approval_title")}</span>
                </div>
                <span className="text-submeta text-ink-3">{t("settings-ui-layout.protected_short")}</span>
              </div>
              <code className="rounded-control bg-field px-2 py-1 font-mono text-submeta text-ink-2">
                npm run build
              </code>
              <div className="flex items-center gap-2">
                <span className="rounded-control bg-accent px-2.5 py-1 text-submeta font-medium text-surface">
                  {t("settings-ui-layout.sample_approve_btn")}
                </span>
                <span className="rounded-control border border-line bg-field px-2.5 py-1 text-submeta font-medium text-ink-2">
                  {t("settings-ui-layout.sample_deny_btn")}
                </span>
              </div>
            </div>
          </PreviewZone>

          {/* Message Footer Bar */}
          <PreviewZone
            regionId="core/message.footer"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="flex flex-wrap items-center gap-1 py-0.5"
          >
            {replySplit.exposed.map((entry) => (
              <button
                key={entry.item.id}
                type="button"
                className="uil-preview-action-btn"
                data-ui-placement={entry.item.id}
                data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                aria-label={t(entry.item.titleKey)}
                onClick={pickItem("core/message.footer", entry.item.id)}
              >
                <Icon name={entry.item.icon} size={13} />
                {replyLabeled && <span>{t(entry.item.titleKey)}</span>}
              </button>
            ))}
            {replyMoreItems.length > 0 && (
              <>
                <IconButton
                  icon="more"
                  label={t("settings-ui-layout.item_header_more")}
                  size={24}
                  iconSize={13}
                  active={Boolean(replyMoreMenu.anchor)}
                  onClick={(e) => {
                    e.stopPropagation();
                    onSelectZone("core/message.footer");
                    replyMoreMenu.open(e);
                  }}
                />
                {replyMoreMenu.anchor && (
                  <Menu
                    anchor={replyMoreMenu.anchor}
                    onClose={replyMoreMenu.close}
                    width={196}
                    items={replyMoreItems}
                  />
                )}
              </>
            )}
          </PreviewZone>

          {/* Usage Card Overlay (shown when Usage Card region is active) */}
          {activeRegionId === "core/conversation.overlay" && (
            <PreviewZone
              regionId="core/conversation.overlay"
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className="uil-real-usage-card"
            >
              {overlayRegion.variant !== "default" && (
                <div className="mb-2 flex items-center gap-1.5 text-submeta text-accent-ink">
                  <Icon name="sparkles" size={12} />
                  <span>
                    {t(
                      overlayRegion.variant === "breakdown"
                        ? "settings-ui-layout.ribbon_usage_breakdown"
                        : "settings-ui-layout.ribbon_usage_compact",
                    )}
                  </span>
                </div>
              )}
              <TurnUsageDetails
                usage={SAMPLE_USAGE_SUMMARY}
                cost={SAMPLE_TURN_COST}
                ms={2400}
                ttftMs={320}
                estimate
              />
            </PreviewZone>
          )}

          {/* Selection Floating Bar */}
          <PreviewZone
            regionId="core/message.selection-toolbar"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className={cx(
              "inline-flex w-fit flex-wrap items-center gap-1 rounded-card border border-line bg-surface shadow-card",
              selectionRegion.variant === "compact" ? "px-2 py-1" : "px-2.5 py-1.5",
            )}
          >
            {selectionVisible.map((entry) => (
              <button
                key={entry.item.id}
                type="button"
                className="uil-preview-action-btn"
                data-ui-placement={entry.item.id}
                data-ui-protected={entry.item.hostProtected ? "true" : undefined}
                data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/message.selection-toolbar", entry.item.id)}
              >
                <Icon name={entry.item.icon} size={13} />
                <span>{t(entry.item.titleKey)}</span>
              </button>
            ))}
          </PreviewZone>
        </div>
      </div>

      {/* Pure Side-Effect-Free Composer Shell */}
      <div className="uil-real-composer-dock">
        <PreviewZone
          regionId="core/composer.actions"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
        >
          {composerRegion.variant === "quick-bar" && (
            <div className="mb-1.5 flex items-center gap-1.5 px-1 text-submeta text-accent-ink">
              <Icon name="sparkles" size={12} />
              <span>{t("settings-ui-layout.ribbon_composer_tools")}</span>
            </div>
          )}
          <div
            className={cx(
              "flex flex-col gap-2 border border-line bg-surface px-3 py-2.5 shadow-card",
              composerRegion.variant === "pill" ? "rounded-full px-4 py-2" : "rounded-card",
            )}
          >
            {composerRegion.variant !== "pill" && (
              <div className="text-label text-ink-3">{t("settings-ui-layout.sample_composer_placeholder")}</div>
            )}
            {pinnedSavedPrompts && pinnedSavedPrompts.length > 0 && (
              <div
                className="uil-preview-prompt-strip"
                data-testid="uil-preview-saved-prompts"
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/composer.saved-prompts");
                }}
              >
                {pinnedSavedPrompts.map((prompt) => (
                  <span
                    key={prompt.id}
                    className="uil-preview-prompt-chip"
                    data-ui-placement={prompt.id}
                  >
                    <Icon name="spark" size={11} stroke={2} className="shrink-0 text-ink-3" />
                    <span className="truncate">{prompt.name}</span>
                  </span>
                ))}
              </div>
            )}
            <div className="flex items-center justify-between gap-2">
              <div className="flex min-w-0 items-center gap-1">
                {composerAttach && (composerAttach.visibility !== "hidden" || showHidden) && (
                  <div
                    data-ui-placement={composerAttach.item.id}
                    data-ui-focused={focusedItemId === composerAttach.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && composerAttach.visibility === "hidden" ? "true" : undefined}
                  >
                    <IconButton
                      icon="plus"
                      label={t(composerAttach.item.titleKey)}
                      active={Boolean(composerPlusMenu.anchor)}
                      onClick={(e) => {
                        e.stopPropagation();
                        onSelectZone("core/composer.actions");
                        composerPlusMenu.open(e);
                      }}
                    />
                  </div>
                )}
                {composerPlusMenu.anchor && composerPlusItems.length > 0 && (
                  <Menu
                    anchor={composerPlusMenu.anchor}
                    onClose={composerPlusMenu.close}
                    width={212}
                    items={composerPlusItems}
                  />
                )}
                {composerRegion.variant === "pill" && (
                  <span className="truncate text-label text-ink-3">{t("settings-ui-layout.sample_composer_placeholder")}</span>
                )}
              </div>

              <div className="flex min-w-0 shrink items-center gap-1">
                {composerModel && (composerModel.visibility !== "hidden" || showHidden) && (
                  <div
                    className={cx("min-w-0", formFactor === "compact" && "max-w-44 overflow-hidden")}
                    data-ui-placement={composerModel.item.id}
                    data-ui-focused={focusedItemId === composerModel.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && composerModel.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/composer.actions", composerModel.item.id)}
                  >
                    <ModelPill
                      current={{
                        engine: "claude",
                        provider: "anthropic",
                        model: formFactor === "compact" ? "Sonnet 4.5" : "Claude Sonnet 4.5",
                        effort: "high",
                        launcherName: formFactor === "compact" ? undefined : "Anthropic",
                      }}
                      onOpen={() => {}}
                    />
                  </div>
                )}
                {composerPinned.map((entry) => (
                  <div
                    key={entry.item.id}
                    data-ui-placement={entry.item.id}
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/composer.actions", entry.item.id)}
                  >
                    <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} onClick={() => {}} />
                  </div>
                ))}
                <div
                  data-ui-placement="protected/composer.send"
                  data-ui-protected="true"
                  data-ui-focused={focusedItemId === "protected/composer.send" ? "true" : undefined}
                  onClick={pickItem("core/composer.actions", "protected/composer.send")}
                >
                  <span className="inline-flex size-7 items-center justify-center rounded-full bg-ink text-surface">
                    <Icon name="up" size={14} stroke={2.2} />
                  </span>
                </div>
              </div>
            </div>
          </div>
        </PreviewZone>
      </div>
    </div>
  );

  // ── Pure File Preview Panel (Desktop 3-Column Coexistence + Phone Single-Screen) ──
  const fileToolbarSplit = visibleForBar(fileToolbarRegion.items, showHidden);
  const fileMoreItems = makeMenuItems("core/files.preview-toolbar", fileToolbarSplit.overflow, onSelectItem, fileMoreMenu.anchor);

  const filePanelBody = (
    <div className="flex h-full min-h-0 flex-col bg-page">
      <div className="flex h-12 shrink-0 flex-nowrap items-center justify-between gap-2 border-b border-line px-3">
        <div className="flex min-w-0 flex-1 items-center gap-1.5">
          {formFactor === "compact" && (
            <IconButton icon="chevronLeft" label={t("settings.back")} onClick={() => {}} />
          )}
          <Icon name="file" size={14} className="shrink-0 text-ink-3" />
          <span className="truncate text-label font-medium text-ink">notes/release-plan.md</span>
        </div>
        <PreviewZone
          regionId="core/files.preview-toolbar"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="inline-flex shrink-0 flex-nowrap items-center gap-0.5"
        >
          {fileToolbarSplit.exposed.map((entry) => (
            <div
              key={entry.item.id}
              data-ui-placement={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/files.preview-toolbar", entry.item.id)}
            >
              <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={26} iconSize={13} onClick={() => {}} />
            </div>
          ))}
          {fileMoreItems.length > 0 && (
            <>
              <IconButton
                icon="more"
                label={t("settings-ui-layout.item_header_more")}
                size={26}
                iconSize={13}
                active={Boolean(fileMoreMenu.anchor)}
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/files.preview-toolbar");
                  fileMoreMenu.open(e);
                }}
              />
              {fileMoreMenu.anchor && (
                <Menu
                  anchor={fileMoreMenu.anchor}
                  onClose={fileMoreMenu.close}
                  align="right"
                  width={196}
                  items={fileMoreItems}
                />
              )}
            </>
          )}
        </PreviewZone>
      </div>

      <PreviewZone
        regionId="core/files.preview"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-4"
      >
        {filePreviewRegion.variant !== "default" && (
          <div className="flex items-center gap-1.5 rounded-control bg-accent-tint px-2.5 py-1 text-submeta font-medium text-accent-ink">
            <Icon name="sparkles" size={12} />
            <span>
              {t(
                filePreviewRegion.variant === "outline"
                  ? "settings-ui-layout.ribbon_preview_outline"
                  : "settings-ui-layout.ribbon_preview_enhanced",
              )}
            </span>
          </div>
        )}
        <h4 className="m-0 text-base font-semibold text-ink">{t("settings-ui-layout.sample_header_title")}</h4>
        <p className="m-0 text-label leading-relaxed text-ink-2">{t("settings-ui-layout.sample_assistant_lead")}</p>
        <div className="flex flex-col gap-2 rounded-card border border-line bg-inset p-3 text-label text-ink">
          <div>1. {t("settings-ui-layout.sample_assistant_bullet_1")}</div>
          <div>2. {t("settings-ui-layout.sample_assistant_bullet_2")}</div>
        </div>
      </PreviewZone>
    </div>
  );

  // ── Inbox Scene Preview (Real InboxBar) ────────────────
  const inboxPane = (
    <div className="uil-real-inbox-pane">
      <PreviewZone
        regionId="core/inbox.list-toolbar"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className={cx(inboxRegion.variant === "compact" && "py-0.5")}
      >
        <div className="flex flex-col gap-2">
          <InboxBar
            entries={SAMPLE_INBOX_ENTRIES}
            chosen={inboxChoice}
            onPick={setInboxChoice}
            grouping="source"
            groupable
            onGrouping={() => {}}
            channels
          />
          <div className="flex flex-wrap items-center gap-1">
            {inboxRegion.items
              .filter((e) => e.visibility !== "hidden" || showHidden)
              .map((entry) => (
                <button
                  key={entry.item.id}
                  type="button"
                  className="uil-preview-action-btn"
                  data-ui-placement={entry.item.id}
                  data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                  data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/inbox.list-toolbar", entry.item.id)}
                >
                  <Icon name={entry.item.icon} size={12} />
                  <span>{t(entry.item.titleKey)}</span>
                </button>
              ))}
          </div>
        </div>
      </PreviewZone>

      <div className="uil-real-inbox-list">
        <div className="uil-real-inbox-card">
          <div className="flex items-center justify-between gap-2">
            <span className="text-meta font-medium text-ink">{t("settings-ui-layout.sample_inbox_title_1")}</span>
            <Pill tone="accent">Mail</Pill>
          </div>
          <span className="text-label text-ink-2">{t("settings-ui-layout.sample_user_msg")}</span>
        </div>
        <div className="uil-real-inbox-card">
          <div className="flex items-center justify-between gap-2">
            <span className="text-meta font-medium text-ink">{t("settings-ui-layout.sample_inbox_title_2")}</span>
            <Pill>Lark</Pill>
          </div>
          <span className="text-label text-ink-2">{t("settings-ui-layout.sample_selection_text")}</span>
        </div>
      </div>
    </div>
  );

  // Desktop Files mirrors real Persona 3-column coexistence: [ Sidebar | Chat | Right FileView SidePanel ].
  const mainScene =
    scene === "files"
      ? formFactor === "regular"
        ? (
          <>
            {chatPane}
            <aside className="uil-real-sidepanel" data-side-panel="" data-testid="uil-real-file-sidepanel">
              {filePanelBody}
            </aside>
          </>
        )
        : <div className="uil-real-phone-file">{filePanelBody}</div>
      : scene === "inbox"
        ? inboxPane
        : chatPane;

  if (formFactor === "regular") {
    return (
      <div className="uil-real-desktop-shell">
        {sidebarPreview}
        {mainScene}
      </div>
    );
  }

  // Phone perspective: authentic 390×844 shell with real PhoneTabBarView.
  const showMessagesTab = phoneTabsRegion.items.some(
    (e) => e.item.id === "core/navigation.phone-messages" && e.visibility === "pinned",
  );
  const showExternalTab = phoneTabsRegion.items.some(
    (e) => e.item.id === "core/navigation.phone-external-chats" && e.visibility === "pinned",
  );

  return (
    <div className="uil-phone-frame">
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">{mainScene}</div>
      <PreviewZone
        regionId="core/navigation.mobile-tab-bar"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className={cx(phoneTabsRegion.variant === "icon-only" && "uil-phone-tabs-icon-only")}
      >
        <div
          onClick={(e) => {
            e.preventDefault();
            e.stopPropagation();
            const link = (e.target as HTMLElement | null)?.closest("a");
            if (!link) {
              onSelectZone("core/navigation.mobile-tab-bar");
              return;
            }
            const hrefVal = link.getAttribute("href") ?? "";
            const mappedId = hrefVal.includes("agent")
              ? "protected/phone.agents"
              : hrefVal.includes("messages")
                ? "core/navigation.phone-messages"
                : hrefVal.includes("external")
                  ? "core/navigation.phone-external-chats"
                  : hrefVal.includes("settings")
                    ? "protected/phone.settings"
                    : "protected/phone.assistant";
            onSelectItem("core/navigation.mobile-tab-bar", mappedId, link);
          }}
        >
          <PhoneTabBarView
            tab="assistant"
            waiting={2}
            showMessages={showMessagesTab}
            showExternal={showExternalTab}
            onNavigate={(e) => e.preventDefault()}
          />
        </div>
      </PreviewZone>
    </div>
  );
}
