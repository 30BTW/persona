package uiplacementscatalog

import "github.com/nwverse/persona/server/internal/assistantwire"

const (
	MobileTabBar  assistantwire.UIPlacementRegionID = "core/navigation.mobile-tab-bar"
	PhoneMessages assistantwire.UIPlacementID       = "core/navigation.phone-messages"
)

// iosAdopted extends a Web declaration with both iOS scopes for a control that already ships on
// iPhone and iPad. The recommendation starts hidden while the pre-adoption mount preserves the
// shipped position until the owner makes a choice (#45619).
func iosAdopted(e entryDecl, shipped assistantwire.UIPlacementVisibility) entryDecl {
	return e.
		recAt("ios:compact", hidden, "ios").
		recAt("ios:regular", hidden, "ios").
		hostPreAdoption("ios", shipped)
}

// NavigationIndentChoices returns the sidebar conversation tree indent choices for Web scopes.
func NavigationIndentChoices() []assistantwire.UIPlacementIndentChoices {
	var choices []assistantwire.UIPlacementIndentChoices
	for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
		choices = append(choices, assistantwire.UIPlacementIndentChoices{
			Scope: scope, RegionID: "core/navigation.sidebar-conversations",
			MinHeadingUnits: 0, MaxHeadingUnits: 4, DefaultHeadingUnits: 3,
			MinRowUnits: 0, MaxRowUnits: 8, DefaultRowUnits: 6,
			Anchors:       []assistantwire.UIPlacementIndentAnchor{assistantwire.UIPlacementIndentAnchorDisclosure, assistantwire.UIPlacementIndentAnchorDot},
			DefaultAnchor: assistantwire.UIPlacementIndentAnchorDisclosure,
		})
	}
	return choices
}

func webSidebarAgentsReleasedOrder() []assistantwire.UIPlacementID {
	// Matches web/src/views/sidebar-placements.ts declaration order (mark-all-seen precedes archives).
	return []assistantwire.UIPlacementID{
		"core/navigation.sidebar-agents-section",
		"core/navigation.sidebar-agents-counts",
		"core/navigation.sidebar-agents-pinned-chip",
		"core/navigation.sidebar-agents-display",
		"core/navigation.sidebar-agents-add",
		"core/navigation.sidebar-history",
		"core/navigation.sidebar-terminal",
		"core/navigation.sidebar-agents-mark-all-seen",
		"core/navigation.sidebar-agents-archives",
		"core/navigation.sidebar-agents-snoozed",
		"core/navigation.sidebar-agents-hidden",
	}
}

func navigationRegionDecls() []regionDecl {
	return []regionDecl{
		{
			id: "core/navigation.sidebar-header", domain: "navigation", countRule: CountRuleOverflow,
			entries: []entryDecl{
				hostedEntry("core/navigation.search-chats", pinned, "web", "android").
					webVariant("icon").
					// Android's pre-adoption search stays shown in place. U6 counts native pre-adoption pinned
					// actions against the sidebar-header android budget (0), so the mount is `more` rather than
					// `pinned`; the hidden recommendation still takes effect once a user adopts it.
					recAtBoth("android", hidden).hostPreAdoption("android", more),
				hostedEntry("core/navigation.quick-palette", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", pinned),
				webEntry("core/navigation.open-split", pinned).webVariant("icon"),
				webEntry("core/navigation.theme", pinned).webBoth(more).webVariant("icon"),
				webEntry("core/navigation.fullscreen", hidden).webVariant("icon"),
			},
		},
		{
			id: "core/navigation.sidebar-conversations", domain: "navigation", countRule: CountRuleContent, globalLimit: limitPtr(5),
			// Web's released default RECENT_DEFAULT is 5; non-Web hosts have no managed limit here.
			releasedLimits: map[assistantwire.UIPlacementScope]*int{
				"web:compact": limitPtr(5),
				"web:regular": limitPtr(5),
			},
			scopedVariants: map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVariantID{
				"web:compact": "default",
				"web:regular": "default",
			},
			orderGroups: [][]assistantwire.UIPlacementID{
				{
					"core/navigation.conversation-display",
					"core/navigation.conversation-create",
				},
				{
					"core/navigation.conversation-pinned-section",
					"core/navigation.conversation-tag-groups",
					"core/navigation.conversation-waiting-section",
					"core/navigation.conversation-recent-section",
				},
			},
			entries: []entryDecl{
				webEntry("core/navigation.conversation-display", pinned),
				webEntry("core/navigation.conversation-create", pinned),
				webEntry("core/navigation.conversation-status-counts", pinned).webBoth(hidden),
				webEntry("core/navigation.conversation-hover-card", pinned),
				webEntry("core/navigation.conversation-view-all", pinned),
				webEntry("core/navigation.conversation-pinned-section", pinned),
				webEntry("core/navigation.conversation-tag-groups", pinned),
				webEntry("core/navigation.conversation-waiting-section", pinned),
				webEntry("core/navigation.conversation-recent-section", pinned),
				webEntry("core/navigation.conversation-direction-todos", pinned),
				webEntry("core/navigation.conversation-direction-details", pinned),
				webEntry("core/navigation.conversation-row-todo-tag", pinned),
				webEntry("core/navigation.conversation-row-machine", hidden),
				webEntry("core/navigation.conversation-row-origin", pinned).webBoth(hidden),
				webEntry("core/navigation.conversation-row-timestamp", pinned),
				webEntry("core/navigation.conversation-row-secondary-hints", pinned),
				hostedEntry("core/navigation.conversation-row-direction-badge", hidden, "web", "android", "harmony", "ios", "macos"),
				webEntry("core/navigation.conversation-create-direction", hidden),
				webEntry("core/navigation.conversation-direction-todo-tree", hidden),
			},
		},
		{
			id: "core/navigation.sidebar-hover-card", domain: "navigation", countRule: CountRuleNone,
			orderGroups: [][]assistantwire.UIPlacementID{
				{
					"core/navigation.hover-activity",
					"core/navigation.hover-machine",
					"core/navigation.hover-workspace",
					"core/navigation.hover-branch",
					"core/navigation.hover-source",
					"core/navigation.hover-todo",
				},
			},
			entries: []entryDecl{
				webEntry("core/navigation.hover-preview", pinned),
				webEntry("core/navigation.hover-chips", pinned),
				webEntry("core/navigation.hover-activity", pinned).webBoth(hidden),
				webEntry("core/navigation.hover-machine", pinned),
				webEntry("core/navigation.hover-workspace", pinned),
				webEntry("core/navigation.hover-branch", pinned),
				webEntry("core/navigation.hover-source", pinned),
				webEntry("core/navigation.hover-todo", pinned),
			},
		},
		{
			id: "core/navigation.sidebar-conversation-menu", domain: "navigation", countRule: CountRuleOverflow,
			webOrder: []assistantwire.UIPlacementID{
				"core/navigation.conversation-mark-read",
				"core/navigation.conversation-rename",
				"core/navigation.conversation-group",
				"core/navigation.conversation-move-direction",
				"core/navigation.conversation-compact",
				"core/navigation.conversation-clear",
				"core/navigation.conversation-new-main",
				"core/navigation.conversation-copy-id",
				"core/navigation.conversation-archive",
				"core/navigation.conversation-delete",
			},
			entries: []entryDecl{
				webEntry("core/navigation.conversation-group", more),
				iosAdopted(webEntry("core/navigation.conversation-mark-read", more), more),
				iosAdopted(webEntry("core/navigation.conversation-compact", more), more),
				iosAdopted(webEntry("core/navigation.conversation-clear", more), more),
				iosAdopted(webEntry("core/navigation.conversation-new-main", more), more),
				webEntry("core/navigation.conversation-move-direction", more),
				iosAdopted(webEntry("core/navigation.conversation-rename", more), more),
				iosAdopted(webEntry("core/navigation.conversation-archive", more), more),
				webEntry("core/navigation.conversation-copy-id", more),
				iosAdopted(webEntry("core/navigation.conversation-delete", more), more),
				// Android's main-conversation title menu (drawer header) shares the menu builder with conversation
				// rows; this leaf is read only at the main-title call site (#45619).
				hostedEntry("core/navigation.main-edit-tags", hidden, "android").
					recAtBoth("android", hidden).hostPreAdoption("android", more),
			},
		},
		{
			id: "core/navigation.sidebar-agents", domain: "navigation", countRule: CountRuleNone,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"web:compact": webSidebarAgentsReleasedOrder(),
				"web:regular": webSidebarAgentsReleasedOrder(),
			},
			entries: []entryDecl{
				webEntry("core/navigation.sidebar-agents-section", pinned),
				webEntry("core/navigation.sidebar-agents-counts", pinned),
				webEntry("core/navigation.sidebar-agents-pinned-chip", pinned).webBoth(hidden),
				webEntry("core/navigation.sidebar-agents-display", pinned),
				webEntry("core/navigation.sidebar-agents-add", pinned),
				webEntry("core/navigation.sidebar-history", pinned).webBoth(hidden),
				webEntry("core/navigation.sidebar-terminal", pinned),
				webEntry("core/navigation.sidebar-agents-archives", hidden).webPreAdoptionMount(pinned),
				webEntry("core/navigation.sidebar-agents-mark-all-seen", hidden).webPreAdoptionMount(pinned),
				webEntry("core/navigation.sidebar-agents-snoozed", hidden),
				webEntry("core/navigation.sidebar-agents-hidden", hidden),
			},
		},
		{
			id: "core/navigation.sidebar-footer", domain: "navigation", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/navigation.sidebar-spaces", pinned).webVariant("icon-label"),
				iosAdopted(hostedEntry("core/navigation.sidebar-new-space", hidden, "ios"), pinned),
				webEntry("core/navigation.sidebar-usage", pinned).webVariant("summary"),
			},
		},
		{
			id: "core/usage.popover", domain: "navigation", countRule: CountRuleNone,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"web:compact": {
					"core/usage.refresh", "core/usage.scale-toggle", "core/usage.view-toggle",
					"core/usage.pinned-bar", "core/usage.reset-timeline", "core/usage.unconnected",
				},
				"web:regular": {
					"core/usage.refresh", "core/usage.scale-toggle", "core/usage.view-toggle",
					"core/usage.pinned-bar", "core/usage.reset-timeline", "core/usage.unconnected",
				},
			},
			entries: []entryDecl{
				webEntry("core/usage.refresh", pinned),
				webEntry("core/usage.view-toggle", pinned),
				webEntry("core/usage.scale-toggle", pinned),
				webEntry("core/usage.pinned-bar", pinned),
				webEntry("core/usage.reset-timeline", pinned),
				webEntry("core/usage.unconnected", pinned),
			},
		},
		{
			id: "core/usage.task-outcomes", domain: "navigation", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/usage.task-outcomes.filter-all", hidden),
				webEntry("core/usage.task-outcomes.filter-upgraded", hidden),
				webEntry("core/usage.task-outcomes.filter-unknown", hidden),
				webEntry("core/usage.task-outcomes.filter-open", hidden),
				webEntry("core/usage.task-outcomes.nature-filter", hidden),
				webEntry("core/usage.task-outcomes.type-filter", hidden),
				webEntry("core/usage.task-outcomes.open-detail", hidden),
				webEntry("core/usage.task-outcomes.project", hidden),
				webEntry("core/usage.task-outcomes.model", hidden),
				webEntry("core/usage.task-outcomes.sort", hidden),
				webEntry("core/usage.task-outcomes.focus", hidden),
				webEntry("core/usage.task-outcomes.search", hidden),
				webEntry("core/usage.task-outcomes.rework", hidden),
				webEntry("core/usage.task-outcomes.order", hidden),
				webEntry("core/usage.task-outcomes.reset", hidden),
				webEntry("core/usage.task-outcomes.original", hidden),
			},
		},
		{
			id: "core/shell.side-workspace", domain: "navigation", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/shell.side-workspace-new-tab", pinned),
			},
		},
		{
			id: "core/navigation.page-pin", domain: "navigation", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/navigation.pin-to-sidebar", pinned).
					releasedAt("web:compact", hidden).
					releasedAt("web:regular", hidden),
			},
		},
		{
			id: MobileTabBar, domain: "navigation", countRule: CountRuleProtectedTotal, globalLimit: limitPtr(4),
			entries: []entryDecl{
				webEntry(PhoneMessages, hidden).recAt("ios:compact", hidden, "ios"),
				webEntry("core/navigation.phone-external-chats", pinned),
			},
		},
		{
			// Harmony spaces drawer shortcut rows that open a sheet. They are a distinct entry point
			// from the sidebar page list, so hiding sidebar pages never hides these shortcuts (#45619).
			id: "core/navigation.drawer-actions", domain: "navigation", countRule: CountRuleNone,
			entries: []entryDecl{
				hostedEntry("core/navigation.drawer-spaces", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", pinned),
				hostedEntry("core/navigation.drawer-directions", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", pinned),
				hostedEntry("core/navigation.drawer-full-search", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", pinned),
				hostedEntry("core/navigation.drawer-standing-auth", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", pinned),
				hostedEntry("core/navigation.drawer-published-pages", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", pinned),
				hostedEntry("core/navigation.drawer-starred", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", pinned),
			},
		},
		{
			// Harmony top peer/space switcher long-press menu (the compact and wide capsule menu).
			id: "core/shell.peer-menu", domain: "navigation", countRule: CountRuleNone,
			entries: []entryDecl{
				hostedEntry("core/shell.peer-notifications", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
				// One leaf governs the whole per-computer group and its header.
				hostedEntry("core/shell.new-chat-machine", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
				hostedEntry("core/shell.search-sessions", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
			},
		},
		{
			// Harmony assistant switcher popup commands. Switching assistants itself stays ungoverned.
			id: "core/spaces.assistant-menu", domain: "navigation", countRule: CountRuleNone,
			entries: []entryDecl{
				hostedEntry("core/spaces.new-assistant", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
				hostedEntry("core/spaces.manage-assistants", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
			},
		},
	}
}
