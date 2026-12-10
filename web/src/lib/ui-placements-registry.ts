import type { SettingsV2Route } from "./settings/compat-routes";

type StableID = `core/${string}` | `module/${string}/${string}`;

type ManagedEntry = {
  id: StableID;
  management: {
    labelKey: string;
    route: SettingsV2Route;
    owner?: "source_manager";
  };
};

type Entry = StableID | ManagedEntry;
type Region = { id: StableID } & (
  | { kind: "grouped_nav"; access: "editable"; owner: "navigation"; field: "pages"; entries: readonly Entry[] }
  | {
    kind: "ordered_items"; access: "editable"; owner: "ui_placements"; entries: readonly Entry[];
    migratedHosts?: readonly string[];
  }
  | { kind: "ordered_items"; access: "editable"; owner: "navigation"; field: "overview"; entries: readonly Entry[] }
  | { kind: "content_surface"; access: "editable"; views: "authorized" }
  | { kind: "content_surface"; access: "host_protected" }
);

function items<const ID extends StableID, const Entries extends readonly Entry[]>(id: ID, ...entries: Entries) {
  return { id, kind: "ordered_items", access: "editable", owner: "ui_placements", entries } as const;
}

function surface<const ID extends StableID>(id: ID) {
  return { id, kind: "content_surface", access: "editable", views: "authorized" } as const;
}

function protectedSurface<const ID extends StableID>(id: ID) {
  return { id, kind: "content_surface", access: "host_protected" } as const;
}

function managed<const ID extends StableID>(
  id: ID, labelKey: string, route: SettingsV2Route, owner?: "source_manager",
) {
  return { id, management: { labelKey, route, owner } } as const;
}

/**
 * The Web composition inventory, keyed by the region rows in scripts/ci/ui_placement_regions.json.
 * Pending regions describe the existing host's composition. Only migratedHosts identifies a live placements consumer.
 * Named entries represent controls or source families, such as conversation references. The host supplies the actual
 * resources, extension contributions and authorized views. Host-protected paths share one policy and stay reachable
 * through the host in both editable chrome and protected surfaces.
 */
export const WEB_UI_PLACEMENT_REGISTRY = {
  "agents.directory-actions": [
    items("core/agents.directory-actions", "core/agents.directory-search", "core/agents.directory-filters",
      "core/agents.directory-grouping", "core/agents.directory-sort", "core/agents.directory-style",
      "core/agents.directory-new-agent", "core/agents.directory-new-terminal", "core/agents.directory-shell",
      "core/agents.directory-terminal-history", "core/agents.directory-new-in-group", "core/agents.directory-group-actions"),
  ],
  "agents.history-archived-and-comparison": [
    items("core/agents.history-actions", "core/agents.history-filter", "core/agents.history-resume", "core/agents.history-refresh",
      "core/agents.history-restore", "core/agents.history-compare-runs"),
    surface("core/agents.history-content"),
  ],
  "agents.launch-and-worktree-actions": [
    surface("core/agents.launch-surface"),
    items("core/agents.worktree-actions", "core/agents.worktree-open", "core/agents.worktree-new-agent",
      "core/agents.worktree-new-child", "core/agents.worktree-rename", "core/agents.worktree-copy-name",
      "core/agents.worktree-copy-path", "core/agents.worktree-parent", "core/agents.worktree-close",
      "core/agents.worktree-delete", "core/agents.worktree-close-space"),
  ],
  "agents.row-menu": [
    items("core/agents.row-menu", "core/agents.row-seen", "core/agents.row-attach", "core/agents.row-open-spatial",
      "core/agents.row-open-split", "core/agents.row-pin", "core/agents.row-rename", "core/agents.row-mute",
      "core/agents.row-hand-off", "core/agents.row-link-todo", "core/agents.row-unlink-todo", "core/agents.row-move-direction",
      "core/agents.row-copy-folder", "core/agents.row-copy-resume", "core/agents.row-archive", "core/agents.row-close", "core/agents.row-delete"),
  ],
  "agents.workspace-board": [
    items("core/agents.workspace-board-toolbar", "core/agents.board-select", "core/agents.board-move", "core/agents.board-pin",
      "core/agents.board-rename", "core/agents.board-reorder"),
    surface("core/agents.workspace-board-content"),
  ],
  "conversation.activity-and-accessories": [
    protectedSurface("core/conversation.activity-status"),
    items("core/conversation.accessory-actions", "core/conversation.activity-session-info",
      "core/conversation.activity-copy-command", "core/conversation.activity-filter-highlights"),
    surface("core/conversation.accessory-content"),
  ],
  "conversation.attachments-menu": [
    items("core/composer.attachments-menu", "core/composer.attach-local", "core/composer.attach-plan",
      "core/composer.reference-file", "core/composer.reference-session", "core/composer.reference-workspace",
      "core/composer.reference-repository", "core/composer.reference-role", "core/composer.reference-skill"),
    surface("core/composer.attachment-tray"),
    items("core/composer.attachment-preview-tools", "core/composer.attachment-annotate-box",
      "core/composer.attachment-annotate-pen", "core/composer.attachment-crop", "core/composer.attachment-undo",
      "core/composer.attachment-redo", "core/composer.attachment-remove-pasted-text"),
  ],
  "conversation.composer-actions": [
    items("core/composer.actions", "core/composer.open-attachments", "core/composer.permission-mode",
      managed("core/composer.model", "settings-v2.cat_models", { category: "models" }, "source_manager"),
      managed("module/voice/dictation", "settings-assistantsettings.dictation_engine",
        { category: "integrations", integrationSub: "builtin_module:voice", anchor: "voice-dictation" }, "source_manager"),
      "core/composer.context-meter", "core/composer.expand", "core/composer.recall-history"),
    protectedSurface("core/composer.input-and-delivery"),
  ],
  "conversation.header-actions": [
    // The overflow row below owns the actions that also appear in the toolbar. Tasks has a single live binding.
    items("core/conversation.header-actions", "core/conversation.locate-in-sidebar", "core/conversation.session-overview",
      "core/conversation.team", "core/conversation.screen", "core/conversation.new-chat", "core/conversation.open-spatial"),
    surface("core/conversation.header-title"),
  ],
  "conversation.header-overflow": [
    items("core/conversation.header-overflow", "core/conversation.panel-open-window", "core/conversation.panel-remove-task",
      "core/conversation.mark-read", "core/conversation.space-agents",
      "core/conversation.assistant-profile",
      managed("core/conversation.knowledge", "settings-v2.cat_knowledge", { category: "knowledge" }, "source_manager"),
      "core/conversation.assistant-info-copy", "core/conversation.compact", "core/conversation.clear",
      "core/conversation.new-main", "core/conversation.share", "core/conversation.manage-reviews",
      "core/conversation.todo-detail", "core/conversation.link-todo", "core/conversation.relink-todo",
      "core/conversation.unlink-todo", "core/conversation.move-direction", "core/conversation.attach-live",
      "core/conversation.side-sessions", "core/conversation.ask-on-side", "core/conversation.terminal",
      "core/conversation.resume-terminal", "core/conversation.take-over", "core/conversation.continue-takeover",
      "core/conversation.files", "core/conversation.git", "core/conversation.review-changes", "core/conversation.review-session",
      "core/conversation.review-session-with", "core/conversation.compare-runs", "core/conversation.preview",
      "core/conversation.open-in-lark", "core/conversation.background-activity", "core/conversation.find",
      "core/conversation.important-turns", "core/conversation.export", "core/conversation.session-info",
      "core/conversation.rename", "core/conversation.rename-space", "core/conversation.mute", "core/conversation.pin",
      "core/conversation.copy-session-id", "core/conversation.copy-folder", "core/conversation.copy-resume-command",
      "core/conversation.archive", "core/conversation.restore", "core/conversation.close", "core/conversation.delete"),
  ],
  "conversation.header-tasks-placement": [
    { ...items("core/conversation.header", "core/conversation.tasks"), migratedHosts: ["web/src/views/chat/ChatHeaderActions.tsx"] },
  ],
  "conversation.interactive-cards": [
    protectedSurface("core/conversation.interactive-cards"),
  ],
  "conversation.message-footer": [
    items("core/message.footer", "core/message.copy", "core/message.quote", "core/message.edit",
      "core/message.translate", "core/message.select-text", "core/message.fork", "core/message.scroll-to-top",
      "core/message.turn-usage"),
  ],
  "conversation.message-overflow": [
    items("core/message.more", "core/message.forward", "core/message.use-as-context", "core/message.share-image",
      "core/message.send-to-parent", "core/message.promote-side-question", "core/message.read-side-threads",
      "core/message.publish-review", "core/message.save-as-prompt", "core/message.star", "core/message.pin",
      "core/message.pick-for-forward", "core/message.rewind-conversation", "core/message.rewind-code",
      "core/message.delete", "core/message.edit-comment", "core/message.remove-comment", "core/message.jump-to-comment"),
  ],
  "conversation.message-selection": [
    items("core/message.selection-toolbar", "core/message.selection-copy", "core/message.selection-comment",
      "core/message.selection-share", "core/message.selection-translate", "core/message.selection-copy-translation",
      "core/message.selection-lookup", "core/message.selection-forward", "core/message.selection-export-image",
      "core/message.selection-jump-to-source", "core/message.selection-ask-on-side", "core/message.selection-add-image",
      "core/message.selection-delete-comment"),
  ],
  "conversation.overlay-and-side-chat": [
    surface("core/conversation.overlay"),
    surface("core/conversation.side-chat"),
    items("core/conversation.side-chat-actions", "core/conversation.side-chat-new", "core/conversation.side-chat-history",
      "core/conversation.derived-chat-search", "core/conversation.derived-chat-filter"),
  ],
  "conversation.reply-attachments": [
    surface("core/message.attachment-preview"),
    items("core/message.attachment-actions", "core/message.attachment-edit", "core/message.attachment-copy",
      "core/message.attachment-download", "core/message.attachment-comment", "core/message.attachment-open-in-files"),
  ],
  "conversation.search-topics-and-pins": [
    surface("core/conversation.search-results"),
    items("core/conversation.search-topics-and-pins", "core/conversation.search-history",
      "core/conversation.topics-toggle", "core/conversation.topics-mainline", "core/conversation.topics-summary",
      "core/conversation.pins-jump", "core/conversation.pins-switch", "core/conversation.pins-copy", "core/conversation.pins-share"),
  ],
  "conversation.session-tabs": [
    items("core/conversation.session-tabs", "core/conversation.all-chats",
      "core/conversation.list-derived-chats", "core/conversation.rail-previous-important",
      "core/conversation.rail-next-important", "core/conversation.rail-filter"),
  ],
  "conversation.sharing-and-review": [
    surface("core/conversation.sharing-and-review"),
  ],
  "devices.actions-and-status": [
    items("core/devices.actions", "core/devices.view-mode", "core/devices.load-definition", "core/devices.add-computer",
      "core/devices.copy-setup", "core/devices.share-setup", "core/devices.connection-details",
      managed("core/devices.paired-devices", "settings-v2.cat_devices", { category: "devices" })),
    protectedSurface("core/devices.status"),
  ],
  "devices.screen-sharing-toolbar": [
    items("core/devices.screen-sharing-toolbar", "core/devices.screen-share-mode"),
    protectedSurface("core/devices.screen-sharing-session"),
  ],
  "execution.pool-studio-actions": [
    items("core/execution.pool-studio-actions", "core/execution.pool-usage", "core/execution.pool-definitions",
      "core/execution.topology-zones", "core/execution.route-check"),
  ],
  "extensions.content-surfaces": [
    surface("core/extensions.native-content"),
    surface("core/extensions.readable-web-surfaces"),
  ],
  "extensions.dashboards-and-published-pages": [
    surface("core/extensions.dashboards"),
    surface("core/extensions.published-page"),
    items("core/extensions.published-pages-toolbar", "core/extensions.published-refresh", "core/extensions.published-filter",
      "core/extensions.published-sign-out", "core/extensions.published-delete"),
  ],
  "files.browser-toolbar-and-menu": [
    items("core/files.browser-toolbar", "core/files.tree", "core/files.hidden-files", "core/files.new-folder",
      "core/files.new-text", "core/files.upload", "core/files.open", "core/files.download", "core/files.rename",
      "core/files.move", "core/files.copy-to", "core/files.copy-path", "core/files.delete"),
  ],
  "files.preview-surface": [
    surface("core/files.preview"),
    items("core/files.preview-toolbar", "core/files.view-mode", "core/files.edit", "core/files.review-comments",
      "core/files.publish-review", "core/files.preview-reload", "core/files.preview-history",
      "core/files.preview-port", "core/files.archive-entry-download", "core/files.archive-filter"),
  ],
  "files.workspace-tabs-and-git": [
    items("core/files.workspace-tabs", "core/files.workspace-browser", "core/files.workspace-git", "core/files.workspace-changes",
      "core/files.workspace-review", "core/files.git-refresh", "core/files.git-history", "core/files.diff-scope",
      "core/files.diff-view", "core/files.review-commit", "core/files.worktree-menu"),
  ],
  "inbox.detail-toolbar-and-reply": [
    items("core/inbox.detail-toolbar", "core/inbox.link-task", "core/inbox.create-todo", "core/inbox.open-source",
      "core/inbox.hand-off", "core/inbox.knowledge", "core/inbox.detail-status", "core/inbox.reply-quote",
      "core/inbox.reply-attachment", "core/inbox.reply-mention"),
    protectedSurface("core/inbox.reply-delivery"),
  ],
  "inbox.list-toolbar-and-selection": [
    items("core/inbox.list-toolbar", "core/inbox.search", "core/inbox.filters", "core/inbox.folders",
      "core/inbox.source-scopes", "core/inbox.history", "core/inbox.history-refresh", "core/inbox.selection-actions"),
  ],
  "knowledge.browser-toolbar-and-content": [
    items("core/knowledge.toolbar", "core/knowledge.search", "core/knowledge.filter-kind", "core/knowledge.map",
      "core/knowledge.map-view", "core/knowledge.map-zoom", "core/knowledge.ask", "core/knowledge.open-agent",
      "core/knowledge.move-project", "core/knowledge.rename-project", "core/knowledge.add-milestone", "core/knowledge.show-lessons"),
    surface("core/knowledge.document"),
  ],
  "media.health-and-intake": [
    items("core/media.health-intake-toolbar", "core/media.health-refresh", "core/media.health-edit-items",
      "core/media.health-chat-history", "core/media.health-new-chat"),
    surface("core/media.health-intake-surface"),
  ],
  "media.recording-and-voice": [
    items("core/media.voice-and-recording-toolbar",
      managed("module/voice/voice-menu", "settings-assistantsettings.dictation_service",
        { category: "integrations", integrationSub: "builtin_module:voice" }, "source_manager"),
      "module/voice/type-line", "module/voice/captions", "module/voice/picture-in-picture",
      managed("module/recording/meeting-quick-start", "settings-assistantsettings.meetings_title",
        { category: "integrations", integrationSub: "builtin_module:recording", anchor: "meetings" }, "source_manager")),
    protectedSurface("core/media.live-call-and-recording"),
  ],
  "messages.workspace-toolbar": [
    items("core/messages.workspace-toolbar", "core/messages.pin", "core/messages.refresh", "core/messages.new-collaboration",
      managed("core/messages.settings", "messages.messages_settings", { category: "notifications" }),
      "core/messages.collaboration-mentions", "core/messages.collaboration-quarantine"),
    surface("core/messages.thread"),
  ],
  "navigation.mobile-tab-bar": [
    items("core/navigation.mobile-tab-bar", "core/navigation.phone-messages", "core/navigation.phone-external-chats"),
  ],
  "navigation.sidebar-conversation-content": [
    surface("core/navigation.sidebar-conversations"),
  ],
  "navigation.sidebar-conversation-menu": [
    items("core/navigation.sidebar-conversation-menu", "core/navigation.conversation-create", "core/navigation.conversation-archive",
      "core/navigation.conversation-compact", "core/navigation.conversation-clear", "core/navigation.conversation-new-main",
      "core/navigation.conversation-copy-id", "core/navigation.conversation-mark-read", "core/navigation.conversation-rename",
      "core/navigation.conversation-group", "core/navigation.conversation-move-direction", "core/navigation.conversation-reorder",
      "core/navigation.conversation-delete", "core/navigation.conversation-direction-detail", "core/navigation.conversation-leader",
      "core/navigation.conversation-display", "core/navigation.conversation-filters", "core/navigation.conversation-space-actions",
      "core/navigation.conversation-todo-stage"),
  ],
  "navigation.sidebar-header": [
    items("core/navigation.sidebar-header", "core/navigation.switch-assistant", "core/navigation.new-assistant",
      managed("core/navigation.manage-assistants", "sidebar.manage_assistants", { category: "assistant", anchor: "managers" }),
      "core/navigation.search-chats", "core/navigation.open-split", "core/navigation.theme", "core/navigation.fullscreen"),
  ],
  "navigation.sidebar-pages": [
    { id: "core/navigation.sidebar-pages", kind: "grouped_nav", access: "editable", owner: "navigation", field: "pages", entries: [
      "core/navigation.overview", "core/navigation.inbox", "core/navigation.messages", "core/navigation.starred",
      "core/navigation.workspace-board", "core/navigation.todos", "core/navigation.tasks", "core/navigation.routines",
      managed("core/navigation.knowledge", "settings-v2.cat_knowledge", { category: "knowledge" }, "source_manager"),
      "core/navigation.computers", "core/navigation.reviews", "core/navigation.published-pages",
      managed("module/personal-todos/page", "settings-labs.personal_todos_module_title",
        { category: "integrations", integrationSub: "builtin_module:personal-todos" }, "source_manager"),
    ] },
  ],
  "overview.cards-and-sections": [
    { id: "core/overview.cards-and-sections", kind: "ordered_items", access: "editable", owner: "navigation", field: "overview", entries: [
      "core/overview.computers", "core/overview.tokens", "core/overview.knowledge", "core/overview.persona",
    ] },
    surface("core/overview.card-content"),
  ],
  "overview.header-and-arrangement": [
    items("core/overview.header", "core/overview.follow-all"),
    protectedSurface("core/overview.arrangement-editor"),
  ],
  "projects-and-spaces.actions": [
    items("core/projects.spaces-actions", "core/projects.space-history", "core/projects.space-new-chat",
      "core/projects.space-refresh", "core/projects.space-pin", "core/projects.space-mute", "core/projects.space-edit-readme",
      "core/projects.space-archive", "core/projects.space-link-todo", "core/projects.space-unlink-todo"),
    surface("core/projects.space-entries"),
  ],
  "reviews.center-and-weekly-review": [
    surface("core/reviews.center"),
    surface("core/reviews.weekly-review"),
    protectedSurface("core/reviews.live-call"),
  ],
  "schedules.automation-toolbar": [
    items("core/schedules.automation-toolbar", "core/schedules.new-routine", "core/schedules.run-routine",
      "core/schedules.skip-next", "core/schedules.edit-routine", "core/schedules.delete-routine",
      "core/schedules.remove-watch", "core/schedules.refresh-subscriptions", "core/schedules.filter-sources"),
  ],
  "settings.directory-and-extension-placements": [
    protectedSurface("core/settings.directory"),
    surface("core/settings.extension-detail"),
    surface("core/settings.web-shell"),
  ],
  "settings.navigation-and-layout-editors": [
    protectedSurface("core/settings.navigation-editor"),
    protectedSurface("core/settings.appearance-editor"),
  ],
  "shell.desktop-and-spatial-chrome": [
    items("core/shell.desktop-and-spatial-chrome", "core/shell.desktop-search", "core/shell.split-stage-presets"),
    surface("core/shell.sidebar-peek"),
  ],
  "shell.overlays-panels-and-widget-surfaces": [
    surface("core/shell.side-panel"),
    surface("core/shell.split-stage"),
    surface("core/shell.assistant-tray"),
    surface("core/shell.usage-popover"),
    surface("core/shell.widget-surface"),
    protectedSurface("core/shell.navigation-and-connection"),
  ],
  "shell.search-and-command-palette": [
    items("core/shell.search-and-command-palette", "core/shell.palette-places", "core/shell.palette-files",
      "core/shell.palette-runtime-search", "core/shell.palette-ai-search", "core/shell.palette-shortcuts"),
  ],
  "tasks.board-toolbar-and-modes": [
    items("core/tasks.board-toolbar", "core/tasks.board-find", "core/tasks.open-detail",
      managed("module/task-workspace/board-mode", "settings-labs.task_workspace_module_title",
        { category: "integrations", integrationSub: "builtin_module:task-workspace" }, "source_manager"),
      "module/task-workspace/select-workspace", "module/task-workspace/select-branch", "module/task-workspace/open-window"),
    surface("core/tasks.board-content"),
  ],
  "tasks.detail-toolbar-and-handoff": [
    items("core/tasks.detail-toolbar", "core/tasks.done-check", "core/tasks.quiet", "core/tasks.refresh",
      "core/tasks.delete", "core/tasks.open-deliverables", "core/tasks.handoff", "core/tasks.watch-info"),
    surface("core/tasks.detail-content"),
  ],
  "terminal.history-and-pane-actions": [
    items("core/terminal.history-and-pane-actions", "core/terminal.new", "core/terminal.history", "core/terminal.rename-tab",
      "core/terminal.close-tab", "core/terminal.shortcuts", "core/terminal.wrap", "core/terminal.files",
      "core/terminal.settings", "core/terminal.reconnect", "core/terminal.pane-actions"),
    protectedSurface("core/terminal.active-pane"),
  ],
  "todos.detail-and-selection-actions": [
    items("core/todos.detail-and-selection-actions", "core/todos.set-stage", "core/todos.resend-ask",
      "module/personal-todos/complete", "module/personal-todos/someday"),
    surface("core/todos.detail"),
  ],
  "todos.list-board-and-calendar": [
    items("core/todos.list-board-and-calendar", "core/todos.calendar-all-day", "core/todos.calendar-visible-hours",
      "core/todos.timeline-toggle", "module/personal-todos/search", "module/personal-todos/board-view",
      "module/personal-todos/rename-section", "module/personal-todos/remove-empty-section"),
    surface("core/todos.list-board-calendar-content"),
  ],
  "web-and-document-preview.toolbar": [
    items("core/web-and-document-preview.toolbar", "core/web-and-document-preview.copy-link",
      "core/web-and-document-preview.reload", "core/web-and-document-preview.outline",
      "core/web-and-document-preview.open-tab", "core/web-and-document-preview.summarize",
      "core/web-and-document-preview.comments"),
    surface("core/web-and-document-preview.content"),
  ],
} as const satisfies Record<string, readonly [Region, ...Region[]]>;

export type WebUIPlacementInventoryID = keyof typeof WEB_UI_PLACEMENT_REGISTRY;
export type WebUIPlacementRegion = (typeof WEB_UI_PLACEMENT_REGISTRY)[WebUIPlacementInventoryID][number];
export type WebUIPlacementRegionID = WebUIPlacementRegion["id"];
type WebUIPlacementEntry = Extract<WebUIPlacementRegion, { entries: readonly Entry[] }>["entries"][number];
export type WebUIPlacementEntryID = Exclude<WebUIPlacementEntry, ManagedEntry> | Extract<WebUIPlacementEntry, ManagedEntry>["id"];
