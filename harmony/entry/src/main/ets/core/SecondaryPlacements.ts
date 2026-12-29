import { harmonyPlacementRows, harmonyPlacementScope, nativeActionOrder, nativePlacementActions, placementResetPatch,
  placementVisibilityPatch, projectUIPlacements, resolveUIPlacementBuckets, scopedOverride } from './UIPlacementProjection';
import { applyResolvedCountRule, findResolvedRegion, resolveRegionWithFallback } from './UIPlacementResolve';
import { releasedHarmonyRegion } from './UIPlacementsReleasedGen';
import type { NativePlacementActions, UIPlacementChoice, UIPlacementFormFactor, UIPlacementOption, UIPlacementRegion,
  UIPlacementRow } from './UIPlacementProjection';
import type { UIPlacementRead } from './UIPlacementsLegacyCompat';
import type { UIPlacementEditorStatus } from './UIPlacementReads';
import type { UIPlacementBucket, UIPlacementID, UIPlacementOp, UIPlacementPatch, UIPlacementResolvedBucket, UIPlacementResolvedEntry, UIPlacementTarget, UIPlacementVariantChoices, UIPlacementVisibility } from '../models/UIPlacementsWire';

export type SecondaryPlacementGroup = 'sidebar' | 'inbox' | 'tasks' | 'agents' | 'terminal' | 'files' | 'headerMenu' | 'shell' | 'devices';
export type SecondaryPlacementSection = 'sidebarConversations' | 'inboxList' | 'inboxDetail' | 'taskBoard' | 'taskDetail' |
  'agentDirectory' | 'agentRow' | 'worktree' | 'agentHistory' | 'terminal' | 'filePreview' | 'fileBrowser' | 'workspaceTabs' |
  'headerOverflow' | 'headerActions' | 'sidebarHeader' | 'drawerActions' | 'peerMenu' | 'assistantMenu' |
  'knowledgeToolbar' | 'deviceActions';

interface SecondaryOption extends UIPlacementOption {
  regular?: UIPlacementVisibility;
  compactOnly?: boolean;
}

interface SecondaryRegion {
  section: SecondaryPlacementSection;
  group: SecondaryPlacementGroup;
  label: string;
  region: UIPlacementRegion;
  options: SecondaryOption[];
}

function option(id: UIPlacementID, label: string, defaultVisibility: UIPlacementVisibility = 'pinned',
  regular?: UIPlacementVisibility, compactOnly: boolean = false,
  unboundVisibility?: UIPlacementVisibility, visibilityOnly: boolean = false): SecondaryOption {
  return {
    id, label, defaultVisibility, regular, compactOnly, unboundVisibility,
    fixedOrder: visibilityOnly || undefined, visibilityOnly: visibilityOnly || undefined,
  };
}

function region(section: SecondaryPlacementSection, group: SecondaryPlacementGroup, id: string, label: string,
  options: SecondaryOption[]): SecondaryRegion {
  const variants = section === 'sidebarConversations' ? ['default', 'three-column'] : [];
  return { section, group, label, region: { id, entries: options.map((action: SecondaryOption) => action.id), variants },
    options };
}

// Bundled positions keep the native arrangement before a Hub accepts the catalog binding.
// The Manager recommendation supplies the live binding inventory and accepted edits.
const regions: SecondaryRegion[] = [
  region('sidebarConversations', 'sidebar', 'core/navigation.sidebar-conversations', 'conversation_layout_conversation_list', [
    option('core/navigation.conversation-row-direction-badge', 'conversation_layout_direction_badge', 'hidden'),
  ]),
  region('inboxList', 'inbox', 'core/inbox.list-toolbar', 'conversation_layout_inbox_list', [
    option('core/inbox.filters', 'agent_filter_button'),
    option('core/inbox.search', 'search'),
    option('core/inbox.folders', 'inbox_folder_settings_title'),
    option('core/inbox.source-scopes', 'source'),
    option('core/inbox.history', 'inbox_tab_history'),
    option('core/inbox.history-refresh', 'inbox_history_refresh'),
    option('core/inbox.selection-actions', 'batch_select_toggle'),
    option('core/inbox.sources', 'phone_inbox_sources', 'hidden', undefined, false, 'more', true),
    option('core/inbox.compose', 'mail_compose', 'hidden', undefined, false, 'more', true),
  ]),
  region('inboxDetail', 'inbox', 'core/inbox.detail-toolbar', 'conversation_layout_inbox_detail', [
    option('core/inbox.create-todo', 'inbox_add_to_todos'),
    option('core/inbox.hand-off', 'handoff'),
    option('core/inbox.detail-status', 'process'),
    option('core/inbox.reply-quote', 'reply'),
  ]),
  region('taskBoard', 'tasks', 'core/tasks.board-toolbar', 'conversation_layout_task_list', [
    option('core/tasks.board-find', 'search'),
    option('core/tasks.open-detail', 'conversation_layout_open_task'),
    option('core/tasks.create', 'create', 'hidden', undefined, false, 'pinned', true),
    option('core/tasks.board-refresh', 'refresh', 'hidden', undefined, false, 'pinned', true),
  ]),
  region('taskDetail', 'tasks', 'core/tasks.detail-toolbar', 'conversation_layout_task_detail', [
    option('core/tasks.done-check', 'todo_complete'),
    option('core/tasks.quiet', 'core_tasks_quiet'),
    option('core/tasks.delete', 'delete'),
    option('core/tasks.open-deliverables', 'conversation_layout_task_links'),
    option('core/tasks.handoff', 'core_tasks_hand_to_agent'),
    option('core/tasks.external-run', 'core_tasks_external_run', 'hidden', undefined, false, 'more', true),
    option('core/tasks.add-gate', 'core_tasks_blocker_add', 'hidden', undefined, false, 'more', true),
    option('core/tasks.mark-seen', 'core_tasks_mark_seen', 'hidden', undefined, false, 'pinned', true),
  ]),
  region('agentDirectory', 'agents', 'core/agents.directory-actions', 'conversation_layout_agent_directory', [
    option('core/agents.directory-search', 'search_sessions', 'more', 'pinned'),
    option('core/agents.directory-filters', 'agent_filter_button'),
    option('core/agents.directory-grouping', 'grouping', 'pinned', 'more'),
    option('core/agents.directory-style', 'phone_agent_display_title', 'more', undefined, true),
    option('core/agents.directory-new-agent', 'new_agent'),
    option('core/agents.directory-new-in-group', 'project_start_here', 'more'),
    option('core/agents.directory-group-actions', 'conversation_layout_agent_group_actions', 'more'),
  ]),
  region('agentRow', 'agents', 'core/agents.row-menu', 'conversation_layout_agent_row', [
    option('core/agents.row-seen', 'agent_mark_seen', 'more'),
    option('core/agents.row-pin', 'agent_pin', 'more'),
    option('core/agents.row-rename', 'rename', 'more'),
    option('core/agents.row-mute', 'mute', 'more'),
    option('core/agents.row-close', 'close', 'more'),
    option('core/agents.row-delete', 'delete', 'more'),
  ]),
  region('worktree', 'agents', 'core/agents.worktree-actions', 'tree_actions', [
    option('core/agents.worktree-open', 'project_view_worktree', 'more'),
    option('core/agents.worktree-new-agent', 'project_start_here', 'more'),
    option('core/agents.worktree-new-child', 'tree_create', 'more'),
    option('core/agents.worktree-rename', 'tree_rename', 'more'),
    option('core/agents.worktree-copy-name', 'project_copy_name', 'more'),
    option('core/agents.worktree-copy-path', 'project_copy_path', 'more'),
    option('core/agents.worktree-parent', 'project_open_parent', 'more'),
    option('core/agents.worktree-delete', 'tree_cleanup', 'more'),
    option('core/agents.worktree-close-space', 'close_space_menu', 'more'),
  ]),
  region('agentHistory', 'agents', 'core/agents.history-actions', 'archived_chats', [
    option('core/agents.history-filter', 'search'),
    option('core/agents.history-restore', 'unarchive'),
  ]),
  region('terminal', 'terminal', 'core/terminal.history-and-pane-actions', 'home_terminal_my_terminals', [
    option('core/terminal.new', 'home_terminal_new_shell'),
    option('core/terminal.history', 'terminals_title'),
    option('core/terminal.rename-tab', 'rename'),
    option('core/terminal.close-tab', 'close'),
    option('core/terminal.shortcuts', 'home_terminal_saved_commands'),
  ]),
  region('filePreview', 'files', 'core/files.preview-toolbar', 'conversation_layout_file_preview', [
    option('core/files.view-mode', 'conversation_layout_file_mode'),
    option('core/files.edit', 'edit'),
    option('core/files.preview-port', 'conversation_layout_preview_port'),
    option('core/files.archive-entry-download', 'download'),
    option('core/files.archive-filter', 'search'),
  ]),
  region('fileBrowser', 'files', 'core/files.browser-toolbar', 'conversation_layout_file_browser', [
    option('core/files.hidden-files', 'session_show_hidden', 'more'),
    option('core/files.new-folder', 'file_edit_new_folder', 'more'),
    option('core/files.new-text', 'file_edit_new_file', 'more'),
    option('core/files.upload', 'upload', 'more'),
    option('core/files.open', 'open', 'more'),
    option('core/files.download', 'download', 'more'),
    option('core/files.rename', 'rename', 'more'),
    option('core/files.move', 'session_tools_move', 'more'),
    option('core/files.copy-to', 'file_copy_to', 'more'),
    option('core/files.copy-path', 'project_copy_path', 'more'),
    option('core/files.delete', 'delete', 'more'),
  ]),
  region('workspaceTabs', 'files', 'core/files.workspace-tabs', 'workspace', [
    option('core/files.workspace-browser', 'files', 'more', 'pinned'),
    option('core/files.workspace-git', 'git', 'more', 'pinned'),
    option('core/files.git-refresh', 'refresh', 'more'),
    option('core/files.git-history', 'session_git_history'),
  ]),
  region('headerOverflow', 'headerMenu', 'core/conversation.header-overflow', 'conversation_layout_header', [
    option('core/conversation.review-session', 'session_review_this_work', 'hidden', undefined, false, 'more', true),
    option('core/conversation.review-session-with', 'session_review_with', 'hidden', undefined, false, 'more', true),
  ]),
  region('headerActions', 'headerMenu', 'core/conversation.header-actions', 'conversation_layout_header', [
    option('core/conversation.screen', 'in_chat_screen_open', 'hidden', undefined, false, 'pinned', true),
  ]),
  region('sidebarHeader', 'headerMenu', 'core/navigation.sidebar-header', 'conversation_layout_header', [
    option('core/navigation.quick-palette', 'quick_palette_title', 'hidden', undefined, false, 'pinned', true),
  ]),
  region('drawerActions', 'shell', 'core/navigation.drawer-actions', 'spaces_title', [
    option('core/navigation.drawer-spaces', 'spaces_title', 'hidden', undefined, false, 'pinned', true),
    option('core/navigation.drawer-directions', 'directions_title', 'hidden', undefined, false, 'pinned', true),
    option('core/navigation.drawer-full-search', 'assistant_full_search_title', 'hidden', undefined, false, 'pinned', true),
    option('core/navigation.drawer-standing-auth', 'standing_auth_title', 'hidden', undefined, false, 'pinned', true),
    option('core/navigation.drawer-published-pages', 'web_publish_title', 'hidden', undefined, false, 'pinned', true),
    option('core/navigation.drawer-starred', 'starred_messages', 'hidden', undefined, false, 'pinned', true),
  ]),
  region('peerMenu', 'shell', 'core/shell.peer-menu', 'conversation_layout_peer_menu', [
    option('core/shell.peer-notifications', 'inbox_history_link_label', 'hidden', undefined, false, 'more', true),
    option('core/shell.new-chat-machine', 'launch_computer_new_chat_on', 'hidden', undefined, false, 'more', true),
    option('core/shell.search-sessions', 'search_sessions', 'hidden', undefined, false, 'more', true),
  ]),
  region('assistantMenu', 'shell', 'core/spaces.assistant-menu', 'conversation_layout_assistant_switcher', [
    option('core/spaces.new-assistant', 'phone_new_assistant', 'hidden', undefined, false, 'more', true),
    option('core/spaces.manage-assistants', 'phone_manage_assistants', 'hidden', undefined, false, 'more', true),
  ]),
  region('knowledgeToolbar', 'shell', 'core/knowledge.toolbar', 'knowledge', [
    option('core/knowledge.map', 'ks_map_title', 'hidden', undefined, false, 'more', true),
  ]),
  region('deviceActions', 'devices', 'core/devices.actions', 'phone_machines', [
    option('core/devices.remove-machine', 'removal_remove_machine_action', 'hidden', undefined, false, 'pinned', true),
  ]),
];

function regionFor(section: SecondaryPlacementSection): SecondaryRegion {
  return regions.find((value: SecondaryRegion) => value.section === section)!;
}

function optionsFor(value: SecondaryRegion, formFactor: UIPlacementFormFactor): UIPlacementOption[] {
  if (formFactor === 'compact') return value.options;
  return value.options.filter((entry: SecondaryOption) => !entry.compactOnly).map((entry: SecondaryOption) => ({
    ...entry,
    defaultVisibility: entry.regular ?? entry.defaultVisibility,
  }));
}

export function secondaryPlacementSections(group: SecondaryPlacementGroup): SecondaryPlacementSection[] {
  return regions.filter((value: SecondaryRegion) => value.group === group).map((value: SecondaryRegion) => value.section);
}

export function secondarySectionLabel(section: SecondaryPlacementSection): string { return regionFor(section).label; }

export function compactWorkspacePlacementID(identity: string): string {
  if (identity === 'workspace.mode.files') return 'core/files.workspace-browser';
  if (identity === 'workspace.mode.git') return 'core/files.workspace-git';
  return '';
}

interface SecondaryProjection {
  bucket: UIPlacementResolvedBucket;
  fromServerResolved: boolean;
}

/** Both content and controls use the host's resolved bucket. Older Hubs and
 * receipt previews inherit active bindings and valid limits from the accepted layout. */
function secondaryProjection(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  region: UIPlacementRegion): SecondaryProjection | undefined {
  if (!read) return undefined;
  const released = releasedHarmonyRegion(region.id, formFactor === 'compact' ? 'harmony:compact' : 'harmony:regular');
  if (!released) return undefined;
  const scope = released.scope;
  let fallback: UIPlacementBucket | undefined;
  if (!findResolvedRegion(read.resolved, scope, region.id)) {
    fallback = read.effective?.find((bucket: UIPlacementBucket) => bucket?.scope === scope && bucket.region_id === region.id);
    if (!fallback) {
      const projected = projectUIPlacements(read.layout, read.recommendation, region, formFactor);
      if (projected.limit === undefined) return undefined;
      fallback = projected;
    }
  }
  return resolveRegionWithFallback(read, scope, released, fallback);
}

export function sidebarRecentLimit(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor): number | undefined {
  const bucket = secondaryProjection(read, formFactor, regionFor('sidebarConversations').region)?.bucket;
  return bucket?.count_rule === 'content' ? bucket.limit : undefined;
}

/** Editors inspect saved visibility. On a page, each toolbar or message row
 * has its own capacity. Returning an empty mount excludes an unavailable action. */
export function secondaryPlacementLayout(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  section: SecondaryPlacementSection, mountFor?: (id: UIPlacementID) => string): NativePlacementActions {
  const value = regionFor(section);
  const layout = nativePlacementActions(read, value.region, formFactor, optionsFor(value, formFactor), false);
  if (!mountFor) return layout;
  const resolved = secondaryProjection(read, formFactor, value.region);
  if (!resolved) return layout;
  const mounts = new Map<string, Set<UIPlacementID>>();
  for (const entry of resolved.bucket.entries) {
    const mount = mountFor(entry.id);
    if (!mount) continue;
    let ids = mounts.get(mount);
    if (!ids) { ids = new Set<UIPlacementID>(); mounts.set(mount, ids); }
    ids.add(entry.id);
  }
  const order: UIPlacementID[] = [];
  for (const ids of mounts.values()) {
    const applied = applyResolvedCountRule(resolved.bucket, resolved.fromServerResolved, {
      isAvailable: (entry: UIPlacementResolvedEntry): boolean => ids.has(entry.id),
    });
    for (const entry of applied.entries) layout.visibility.set(entry.id, 'hidden');
    for (const entry of applied.pinned) {
      layout.visibility.set(entry.id, 'pinned');
      order.push(entry.id);
    }
    for (const entry of applied.more) {
      layout.visibility.set(entry.id, 'more');
      order.push(entry.id);
    }
  }
  layout.orders = [order];
  return layout;
}

export function showDirectionBadges(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  orthogonalPins: boolean): boolean {
  return orthogonalPins && secondaryPlacementLayout(read, formFactor, 'sidebarConversations')
    .visibility.get('core/navigation.conversation-row-direction-badge') === 'pinned';
}

export function secondaryPlacementRows(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  status: UIPlacementEditorStatus, section: SecondaryPlacementSection): UIPlacementRow[] {
  const value = regionFor(section);
  const layout = secondaryPlacementLayout(read, formFactor, section);
  return harmonyPlacementRows(read, value.region, formFactor, status, optionsFor(value, formFactor), layout);
}

export function secondaryPlacementPatch(read: UIPlacementRead, formFactor: UIPlacementFormFactor,
  section: SecondaryPlacementSection, id: UIPlacementID, choice: UIPlacementChoice): UIPlacementPatch | undefined {
  return placementVisibilityPatch(read, regionFor(section).region, formFactor, id, choice, true);
}

export type SidebarConversationVariant = 'default' | 'three-column';
export type SidebarConversationVariantChoice = SidebarConversationVariant | 'restore';

export interface SidebarConversationVariantEditor {
  variant: SidebarConversationVariant;
  choices: SidebarConversationVariantChoice[];
}

function sidebarConversationScopes(formFactor: UIPlacementFormFactor): string[] {
  return ['global', formFactor, harmonyPlacementScope(formFactor)];
}

/**
 * Resolve the effective HarmonyOS sidebar conversation layout (#41320):
 * 1. An explicit `ui_placements` override (`default` / `compact` / `three-column`) always wins.
 * 2. Otherwise, if the retired `sidebar_derived_nav` lab was enabled (server `true` or legacy local storage `"1"`),
 *    preserve `three-column`.
 * 3. Otherwise default to single-column (`default`).
 */
export function sidebarConversationsVariant(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
  legacyServerOptIn?: boolean,
  legacyLocalOptIn?: boolean,
): SidebarConversationVariant {
  const sidebarRegion = regionFor('sidebarConversations').region;
  const scopes = sidebarConversationScopes(formFactor);
  if (read) {
    let explicitVariant: string | undefined = undefined;
    for (const scope of scopes) {
      const bucket: UIPlacementBucket | undefined = read.layout.overrides.find(
        (candidate: UIPlacementBucket) => candidate?.scope === scope && candidate.region_id === sidebarRegion.id,
      );
      if (bucket?.variant !== undefined) explicitVariant = bucket.variant;
    }
    if (explicitVariant === 'three-column') return 'three-column';
    if (explicitVariant === 'default' || explicitVariant === 'compact') return 'default';
  }
  if (legacyServerOptIn === true || legacyLocalOptIn === true) {
    return 'three-column';
  }
  return 'default';
}

export function isSidebarThreeColumnActive(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
  legacyServerOptIn?: boolean,
  legacyLocalOptIn?: boolean,
): boolean {
  return sidebarConversationsVariant(read, formFactor, legacyServerOptIn, legacyLocalOptIn) === 'three-column';
}

export function sidebarConversationsVariantEditor(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
  legacyServerOptIn?: boolean,
  legacyLocalOptIn?: boolean,
): SidebarConversationVariantEditor | undefined {
  if (!read?.recommendation.digest || !Array.isArray(read.recommendation.variant_choices)) return undefined;
  const sidebarRegion = regionFor('sidebarConversations').region;
  const scopes = sidebarConversationScopes(formFactor);
  let offered: string[] | undefined = undefined;
  for (const scope of scopes) {
    const choice: UIPlacementVariantChoices | undefined = read.recommendation.variant_choices.find(
      (candidate: UIPlacementVariantChoices) => candidate?.scope === scope && candidate.region_id === sidebarRegion.id,
    );
    if (Array.isArray(choice?.variants)) offered = choice!.variants;
  }
  if (!offered) return undefined;
  const choices: SidebarConversationVariantChoice[] = [];
  if (offered.includes('default')) choices.push('default');
  if (offered.includes('three-column')) choices.push('three-column');
  if (choices.length < 2) return undefined;
  const local = scopedOverride(read, sidebarRegion, formFactor);
  if (local?.variant === 'default' || local?.variant === 'three-column') {
    choices.push('restore');
  }
  return {
    variant: sidebarConversationsVariant(read, formFactor, legacyServerOptIn, legacyLocalOptIn),
    choices,
  };
}

export function sidebarConversationsVariantPatch(
  read: UIPlacementRead,
  formFactor: UIPlacementFormFactor,
  choice: SidebarConversationVariantChoice,
): UIPlacementPatch | undefined {
  if (!sidebarConversationsVariantEditor(read, formFactor)?.choices.includes(choice)) return undefined;
  const sidebarRegion = regionFor('sidebarConversations').region;
  const target: UIPlacementTarget = { scope: harmonyPlacementScope(formFactor), region_id: sidebarRegion.id };
  const operations: UIPlacementOp[] = choice === 'restore'
    ? [{ op: 'clear_override', target, leaf: 'variant' }]
    : [{ op: 'set_variant', target, variant: choice }];
  return { owner: read.layout.owner, revision: read.layout.revision, operations };
}

export function secondaryPlacementReset(read: UIPlacementRead, formFactor: UIPlacementFormFactor,
  group: SecondaryPlacementGroup): UIPlacementPatch | undefined {
  const operations: UIPlacementOp[] = [];
  for (const section of secondaryPlacementSections(group)) {
    const reg = regionFor(section).region;
    const patch = placementResetPatch(read, reg, formFactor);
    if (patch) operations.push(...patch.operations);
    if (section === 'sidebarConversations') {
      const local = scopedOverride(read, reg, formFactor);
      if (local?.variant !== undefined && resolveUIPlacementBuckets(reg, formFactor, read.recommendation.baseline)) {
        operations.push({ op: 'clear_override', target: { scope: harmonyPlacementScope(formFactor), region_id: reg.id }, leaf: 'variant' });
      }
    }
  }
  return operations.length > 0 ? { owner: read.layout.owner, revision: read.layout.revision, operations } : undefined;
}

export interface SecondaryAction {
  id: UIPlacementID;
  label: string;
  enabled: boolean;
  identity: string;
  selected?: boolean;
  danger: boolean;
}

export function secondaryAction(id: UIPlacementID, label: string, enabled: boolean = true, identity: string = '',
  selected?: boolean, danger: boolean = false): SecondaryAction {
  return { id, label, enabled, identity, selected, danger };
}

/** Include every captured value so ArkUI replaces an item when its native presentation changes. */
export function secondaryActionKey(item: SecondaryAction): string {
  return JSON.stringify([item.id, item.label, item.enabled, item.identity, item.selected, item.danger]);
}

export function secondaryActions(layout: NativePlacementActions, position: UIPlacementVisibility,
  items: SecondaryAction[]): SecondaryAction[] {
  const ids = nativeActionOrder(items.filter((item: SecondaryAction) => layout.visibility.get(item.id) === position)
    .map((item: SecondaryAction) => item.id), layout);
  return ids.map((id: UIPlacementID) => items.find((item: SecondaryAction) => item.id === id)!);
}
