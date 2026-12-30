import BeautifulUI
import PersonaKit
import PersonaModuleAPI
import SwiftUI
import UIKit
import PersonaWire
import PersonaExtensionWire
#if os(iOS) && canImport(PersonaNavigationSchedules)
import PersonaNavigationSchedules
#endif

extension AssistantSidebar {
    // MARK: Spaces (#13500)

    /// The assistant has tracks and this sidebar opens spaces.
    var showsSpaces: Bool { openSpace != nil && SpaceStore.shared.showsSidebar }

    /// The whole sidebar's Spaces: a heading over the spaces' rows and New space, under the places.
    @ViewBuilder var spacesSection: some View {
        if showsSpaces {
            heading(String(localized: "Spaces [Assistant Sidebar]")) { EmptyView() }
            spaceRows
        }
    }

    /// One row per space (`SpaceStore.sidebar`, worked out when the tracks change), then New space. Health keeps its own
    /// row among the places.
    @ViewBuilder var spaceRows: some View {
        let footerLayout = SecondaryLayout<SidebarFooterPlacement>(envModel.hub)
        if let openSpace {
            VStack(alignment: .leading, spacing: 0) {
                ForEach(SpaceStore.shared.sidebar) { track in
                    AssistantSidebarSpace(track: track, hub: envModel.hub?.group ?? "", live: envModel.spaceConversations,
                                          home: { openSpace(track.slug) }) { session in
                        row(session)
                    }
                    .id(SpaceSidebarDisclosure.key(track.slug, hub: envModel.hub?.group ?? ""))
                }
                if let openNewSpace, footerLayout.isVisible(.newSpace) {
                    action(String(localized: "New space"), Theme.Icon.add, id: "sidebar-new-space", place: .newSpace, run: openNewSpace)
                }
            }
        }
    }

    // MARK: What to start

    var showsInbox: Bool {
        #if os(iOS)
        !envModel.hiddenNavigationPages.contains(.inbox)
        #else
        true
        #endif
    }

    var showsTodos: Bool {
        #if os(iOS)
        if envModel.hiddenNavigationPages.contains(.todos) { return false }
        #endif
        return TodoStore.shared.isSupported
    }

    var showsRoutines: Bool {
        #if os(iOS)
        !envModel.hiddenNavigationPages.contains(.routines)
        #else
        true
        #endif
    }

    @ViewBuilder func actions(_ all: [Session]) -> some View {
        if let openInbox, let onMachines {
            // The shell's: the places to go (the main conversation is the row above them, `mainItem`).
            #if os(iOS) && canImport(PersonaNavigationSchedules)
            // Each its own row of the host's list (#24252): a page's long press lifts that page, not every place at once
            // (one row's context menu belongs to the whole row, with the first page's preview).
            meetingRow
            publishedPagesRow
            shellSyncedPages(openInbox: openInbox, onMachines: onMachines)
            terminalRow
            #else
            VStack(alignment: .leading, spacing: 0) {
                meetingRow
                publishedPagesRow
                if showsInbox {
                    action(String(localized: "Inbox"), Theme.Icon.inbox, id: "sidebar-inbox", count: InboxStore.shared.unreadCount,
                           badgeLook: .needs, place: .inbox, run: openInbox)
                }
                if let openMessages {
                    action(String(localized: "Messages [Quote Views 4da199]"), Theme.Icon.messages, id: "sidebar-messages", place: .messages, run: openMessages)
                }
                starredRow
                if showsTodos {
                    todosRow { (openTodos ?? openInbox)() }
                }
                if showsRoutines {
                    action(String(localized: "Scheduled Tasks"), Theme.Icon.schedule, place: .routines, run: openRoutines)
                }
                action(String(localized: "Knowledge"), Theme.Icon.knowledge, place: .knowledge, run: openKnowledge)
                if let openHealth, hasHealthPlace { action(String(localized: "Health"), Theme.Icon.health, id: "sidebar-health", place: .health, run: openHealth) }
                action(String(localized: "Resources"), Theme.Icon.machines, id: "sidebar-machines", place: .machines, run: onMachines)
                terminalRow
                #if os(iOS)
                WorkspaceAvailability(link: envModel.hub) { group in
                    action(String(localized: "Workspace"), Theme.Icon.workspaceHost, id: "sidebar-workspace") {
                        drawer?.close()
                        WorkspaceStore.shared.open(group)
                    }
                }
                #endif
                extensionRows
            }
            #endif
        } else {
            phoneActions
        }
    }

    #if os(iOS) && canImport(PersonaNavigationSchedules)
    @ViewBuilder func shellSyncedPageRow(
        _ id: NavigationPageID,
        openInbox: @escaping () -> Void,
        onMachines: @escaping () -> Void,
        extensionByID: [NavigationPageID: ExtensionUIPlace]
    ) -> some View {
        switch id {
        case SidebarNavigationCatalog.inbox:
            action(String(localized: "Inbox"), Theme.Icon.inbox, id: "sidebar-inbox", count: InboxStore.shared.unreadCount,
                   badgeLook: .needs, place: .inbox, iconTint: Theme.Hue.blue, run: openInbox)
        case SidebarNavigationCatalog.messages:
            if let openMessages {
                action(String(localized: "Messages [Quote Views 4da199]"), Theme.Icon.messages, id: "sidebar-messages",
                       place: .messages, iconTint: Theme.Hue.green, run: openMessages)
            }
        case SidebarNavigationCatalog.starred:
            starredRow
        case SidebarNavigationCatalog.todos:
            todosRow { (openTodos ?? openInbox)() }
        // To-dos split (#24893): each side of the To-dos place, lit while it is the one shown
        case SidebarNavigationCatalog.personalTodos:
            action(String(localized: "Personal To-dos [Tasks Kernel]"), Theme.Icon.todo, id: "sidebar-personal-todos",
                   place: TodosSurfaceRequest.shared.surface == .personal ? .todos : nil, iconTint: Theme.Hue.amber) {
                SidebarNavigationCatalog.openTodosSide(id) { (openTodos ?? openInbox)() }
            }
        case SidebarNavigationCatalog.tasks:
            action(String(localized: "Tasks [Tasks Kernel]"), Theme.Icon.goal, id: "sidebar-tasks", count: envModel.todoNavigationCount,
                   badgeLook: .needs, place: TodosSurfaceRequest.shared.surface == .core ? .todos : nil, iconTint: Theme.Hue.purple) {
                SidebarNavigationCatalog.openTodosSide(id) { (openTodos ?? openInbox)() }
            }
        case SidebarNavigationCatalog.routines:
            action(String(localized: "Scheduled Tasks"), Theme.Icon.schedule, place: .routines, iconTint: Theme.Hue.orange, run: openRoutines)
        case SidebarNavigationCatalog.knowledge:
            action(String(localized: "Knowledge"), Theme.Icon.knowledge, place: .knowledge, iconTint: Theme.Hue.teal, run: openKnowledge)
        case SidebarNavigationCatalog.health:
            if let openHealth, hasHealthPlace {
                action(String(localized: "Health"), Theme.Icon.health, id: "sidebar-health", place: .health, iconTint: Theme.Hue.pink, run: openHealth)
            }
        case SidebarNavigationCatalog.machines:
            action(String(localized: "Resources"), Theme.Icon.machines, id: "sidebar-machines", place: .machines, iconTint: Theme.Hue.indigo, run: onMachines)
        default:
            if let onOpenExtension, let place = extensionByID[id], let route = ExtensionSlots.shared.route(for: place) {
                extensionRow(place, route: route) { onOpenExtension(route) }
            }
        }
    }
    #endif

    /// Whether this hub offers a fixed place at all (`SidebarPlaceAvailability`); `showsEntry` is the user's own choice.
    func offersPlace(_ key: String) -> Bool {
        #if os(iOS) && canImport(PersonaNavigationSchedules)
        SidebarPlaceAvailability.current.offers(key)
        #else
        true
        #endif
    }

    /// Extension places this sidebar exposes: all of them when it can open extension routes, otherwise only the
    /// official Health home slot backing the merged Health row.
    var sidebarExtensionPlaces: [ExtensionUIPlace] {
        if onOpenExtension != nil { return ExtensionSlots.shared.pages }
        guard openHealth != nil, hasHealthPlace else { return [] }
        return ExtensionSlots.shared.pages.filter { HealthPlaceRouteResolver.isHealthExtensionHomeSlot($0) }
    }

    /// Fixed rows and the compact drawer live outside the editable page catalog.
    func showsEntry(_ key: String) -> Bool {
        #if os(iOS) && canImport(PersonaNavigationSchedules)
        let nav = SidebarNavigationController.shared
        return SidebarNavigationCatalog.showsEntry(
            key,
            omitting: nav.effectiveSidebarOmitted(features: envModel.hubFeatures),
            enabling: nav.effectiveSidebarEnabled(features: envModel.hubFeatures),
            healthExtensionBacked: SidebarNavigationCatalog.hasHealthExtensionHomeSlot(in: sidebarExtensionPlaces),
            arrangement: nav.confirmedArrangement,
            legacySidebar: nav.usesLegacySidebarVisibility(features: envModel.hubFeatures)
        )
        #else
        true
        #endif
    }

    /// Whether a fixed Health row is offered, honoring extension-backed defaults and explicit hidden placements.
    func showsHealth() -> Bool {
        #if os(iOS) && canImport(PersonaNavigationSchedules)
        guard showsEntry("health") else { return false }
        let nav = SidebarNavigationController.shared
        if SidebarNavigationCatalog.hasHealthExtensionHomeSlot(in: sidebarExtensionPlaces) {
            return SidebarNavigationCatalog.healthExtensionVisibility(in: nav.confirmedArrangement) != .hidden
        }
        return nav.confirmedArrangement.visibility(of: SidebarNavigationCatalog.health) != .hidden
        #else
        true
        #endif
    }

    var phoneActions: some View {
        VStack(alignment: .leading, spacing: 0) {
            if !usesDrawerFoot {
                action(String(localized: "New Chat [Quick Actions ea4b29]"), Theme.Icon.conversation, id: "sidebar-new", run: newConversation)
            }
            meetingRow
            publishedPagesRow
            starredRow
            if showsRoutines, showsEntry("routines") {
                action(String(localized: "Scheduled Tasks"), Theme.Icon.schedule, run: openRoutines)
            }
            if showsEntry("kb") { action(String(localized: "Knowledge"), Theme.Icon.knowledge, run: openKnowledge) }
            if let openHealth, hasHealthPlace, showsHealth() { action(String(localized: "Health"), Theme.Icon.health, id: "sidebar-health", run: openHealth) }
            extensionRows
        }
    }

    @ViewBuilder var terminalRow: some View {
        if let openTerminal, envModel.supportsHomeTerminal, showsEntry("terminal") {
            action(String(localized: "Terminal"), Theme.Icon.terminal, id: "sidebar-terminal", place: .terminal, run: openTerminal)
        }
    }

    @ViewBuilder var starredRow: some View {
        #if os(iOS)
        if let openStarred, let count = StarredStore.shared.count, showsEntry("starred") {
            action(String(localized: "Starred"), Theme.Icon.starredMessage, id: "sidebar-starred", count: count,
                   badgeLook: .neutral, place: .starred, run: openStarred)
        }
        #endif
    }

    @ViewBuilder var publishedPagesRow: some View {
        if let openPublishedPages, WebPublishingAvailability.shared.isEnabled, showsEntry("published-pages") {
            action(String(localized: "Published Pages [Web Publishing]"), Theme.Icon.web,
                   id: "sidebar-published-pages", place: .publishedPages, run: openPublishedPages)
        }
    }

    /// First among the places: Meetings (#8731; Recordings before), a place like the rows under it, so a tap opens the page
    /// and its Start Meeting starts one (#5517: as Record, the tap recorded at once). While something records, the row says
    /// what (`MeetingWords.running`) and opens it. Not there while the hub grants no recording, there are no
    /// meetings to read (`RecordingModule.showsLibrary`) and nothing records (`SidebarPlaceAvailability`).
    @ViewBuilder var meetingRow: some View {
        #if os(iOS)
        if let openRecordingsPage, offersPlace("recordings"), showsEntry("recordings") {
            action(MeetingWords.running ?? MeetingWords.place,
                   Theme.Icon.meeting, id: "sidebar-meeting-recording", place: .recordings, run: openRecordingsPage)
        }
        #endif
    }

    /// The extensions' pages on the main navigation (nav_page, docs/extensions/extensions.md「UI slots」): one row each, its icon,
    /// title and badge, in the hub's order. Nothing with a hub without slots.
    var visiblePhoneExtensionPages: [ExtensionUIPlace] {
        let suppressHealthHome = openHealth != nil && hasHealthPlace
        return ExtensionSlots.shared.pages.filter { place in
            !(suppressHealthHome && HealthPlaceRouteResolver.isHealthExtensionHomeSlot(place))
        }
    }

    @ViewBuilder var extensionRows: some View {
        if let onOpenExtension, let scope = ExtensionSlots.shared.scope {
            ForEach(visiblePhoneExtensionPages, id: \.scopedID) { p in
                if showsEntry("p:\(p.owner)/\(p.id)") {
                    let route = ExtensionNavRoute(p, scope: scope)
                    extensionRow(p, route: route) { onOpenExtension(route) }
                }
            }
        }
    }

    nonisolated static func isExtensionSelected(_ candidate: ExtensionNavRoute, shown: ShellPage?) -> Bool {
        guard case .extensionPage(let route) = shown else { return false }
        return route.id == candidate.id
    }


    /// The Tab Bar layout's places over the chats (#24480, variant B): the same list the bar holds, in the same order
    /// (`ShellTabBar.Item.places`), with the pages pinned to the bar between Agents and More as the bar has them
    /// (`TabPins`, #24480's third batch). Assistant is this drawer's route to the main conversation.
    @ViewBuilder func tabPlaceRows(_ all: [Session]) -> some View {
        if let shell = envShell {
            let places = ShellTabBar.Item.places(messages: ShellTabBar.showsMessages(on: envModel))
            ForEach(places.filter { $0 != .more && showsEntry(ShellTabBar.id($0)) }, id: \.self) { item in
                if item == .assistant, let tree = envModel.sidebarConversationTree,
                   let node = tree.secretary(envModel.assistantMain?.sessionID) {
                    let selected = inFront(item, shell: shell) && current != nil && current == envModel.assistantMain
                    mainItem(all, tree: tree, node: node, selected: selected) {
                        pickAssistantPlace(shell)
                    }
                } else {
                    placeRow(item, shell: shell)
                }
            }
            ForEach(TabPins.shown(model: envModel).filter { showsEntry($0.id) }) { pin in
                tabPlaceRow(symbol: pin.symbol, title: pin.title, selected: shell.pinShown == pin.id,
                            id: "pin-" + pin.id) {
                    drawer?.close()
                    shell.showPin(pin.id)
                }
            }
            if places.contains(.more) { placeRow(.more, shell: shell) }
        }
    }

    func placeRow(_ item: ShellTabBar.Item, shell: ShellState) -> some View {
        tabPlaceRow(symbol: ShellTabBar.symbol(item), title: ShellTabBar.title(item), selected: inFront(item, shell: shell),
                    id: ShellTabBar.id(item)) {
            if item != .assistant { drawer?.close() }
            switch item {
            case .agents: shell.leaveMore(); shell.select(1)
            case .assistant: pickAssistantPlace(shell)
            case .messages: shell.leaveMore(); shell.select(2)
            case .more: shell.showMore()
            }
        }
    }

    func pickAssistantPlace(_ shell: ShellState) {
        drawer?.close()
        shell.leaveMore()
        shell.select(0)
        if let key = envModel.assistantMain { open(key) }
    }


    /// Whether a place of the bar is the one in front, for the drawer's shade. None of them while a pin is.
    func inFront(_ item: ShellTabBar.Item, shell: ShellState) -> Bool {
        if shell.pinShown != nil { return false }
        if shell.moreShown { return item == .more }
        switch item {
        case .agents: return shell.page == 1
        case .assistant: return shell.page == 0
        case .messages: return shell.page == 2
        case .more: return false
        }
    }

    /// The sidebar's first row in every layout: the main conversation, as "Main Chat" with the main conversation's symbol
    /// in the places' symbol column (#9973). The assistant's face and name are the head's right above it; this row had
    /// them too (#2004, #3203, #6401) and the iPad showed the same face three times. Its state
    /// (working, waiting, unread) on the right, as on a conversation's row. It shows while its session is not in the
    /// list too (not loaded yet, or listed by no machine now, #4606): it still opens it, or with no main conversation
    /// yet the new-conversation page, whose first one becomes it. Off until the hub's assistant config came: a
    /// conversation started before would not become the main one. No swipe: it cannot be archived.
    @ViewBuilder func mainItem(_ all: [Session]) -> some View {
        let key = envModel.assistantMain
        let selected = key != nil && key == current
        if let tree = envModel.sidebarConversationTree, let node = tree.secretary(key?.sessionID) {
            mainItem(all, tree: tree, node: node, selected: selected)
        } else {
            mainButton(all.first { $0.key == key }, key: key, selected: selected)
        }
    }

    func mainItem(_ all: [Session], tree: DirectionTree, node: DirectionTree.Direction, selected: Bool,
                          pick: (() -> Void)? = nil) -> some View {
        let key = envModel.assistantMain
        let main = all.first { $0.key == key }
        let name = String(localized: "Main Chat")
        let shown = SidebarConversationTaskPresentation.hasChildren(node) ? node : nil
        let counts = SidebarConversationTaskPresentation.mainCounts(node, conversations: tree.conversations,
            requests: key.map { envModel.interactions(for: $0) } ?? [], pending: main?.pendingInteractions ?? 0)
        return AssistantSidebarDirection(direction: shown, id: node.id, name: name, isShell: isShellLayout,
                                         openAgent: openDirectionAgent, selected: selected, selectedFill: Self.selectedFill,
                                         home: .main, openChat: open, fixedHeader: part == .main,
                                         regularTreeStyle: isDuoRegular,
                                         activeTodoID: isDuoRegular ? shownTodoID : nil,
                                         activeAgentKey: isDuoRegular ? shownAgentKey : nil,
                                         openTodo: isDuoRegular ? openDirectionTodo : nil,
                                         openTaskAgent: isDuoRegular ? openDirectionTaskAgent : nil) { shades in
            mainButton(main, key: key, selected: selected, drawsShade: shades, treeCounts: counts, treeRunning: node.running,
                       pick: pick)
        }
    }

    /// Morning Overview (#23301): pinned right below Main Chat in the sidebar.
    @ViewBuilder var overviewItem: some View {
        if let onOverview, showsEntry("home") {
            action(
                String(localized: "Overview [Sidebar]", defaultValue: "Overview", comment: "Sidebar entry for the morning overview page"),
                Theme.Icon.overview,
                id: "sidebar-overview",
                place: .overview,
                run: onOverview
            )
        }
    }

    /// To-dos entry in the sidebar.
    @ViewBuilder func todosRow(run: @escaping () -> Void) -> some View {
        action(String(localized: "To-dos"), Theme.Icon.todo, id: "sidebar-todos", count: envModel.todoNavigationCount,
               badgeLook: .needs, place: .todos, iconTint: Theme.Hue.amber, run: run)
    }
}
