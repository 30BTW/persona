import BeautifulUI
import OSLog
import PersonaModuleAPI
import SwiftUI
import PersonaWire

/// Develop: every agent across machines, grouped by repository (default), space, todo, state or machine. The navigation
/// and the toolbar are here; the list is `AgentsList`, the view that follows the hub. A toolbar declared by the view the
/// hub's pushes redraw is handed to UIKit again on each of them, and the ⋯ menu open over the list jumped back to its
/// top (2026-10-31): nothing here reads the sessions.
struct ChatsView: View {
    @Environment(AppModel.self) var model
    /// The shell (docs/apple/ios.md「New shell」): its ☰ and Assistant | Agents switch take the navigation bar.
    @Environment(\.shell) var shell
    /// The Sidebar layout (#6332): this list is the sidebar's, the Persona sidebar's rows over it, and the page beside it
    /// starts at the Persona conversation (`UnifiedSidebarColumn`); nil in the Separate layout.
    @Environment(\.unifiedSidebar) var unified
    @State var path = NavigationPath()
    /// Which space page sits at which depth of `path` (only this view pushes them), so a chat opened from a space
    /// page goes back to it instead of stacking another copy.
    @State var spaceAt: [Int: String] = [:]
    /// Opens a space's page from a chat on this page (`\.openSpace`): the same object for the page's life (#10303).
    @State var spaceOpener = SpaceOpener()
    /// Opens a parent session focused on Session Overview's Subagents section from a row's rollup subtitle (P5).
    @State var subagentsOpener = SubagentsOverviewOpener()
    @State var query = ""
    @State var searching = false
    /// What was searched for when a result was opened: closing the search empties the system field (our text stays,
    /// so nothing writes it back), and on coming back the list showed the results under an empty field (2026-10-31).
    /// The system's search only: beside the split (`AgentsHeader` on a phone keeps its text).
    @State var searchedBeforePush: String?
    /// Regular width (the split, iPhone Duo open): the list is a sidebar column with the system's search.
    @Environment(\.horizontalSizeClass) var widthClass
    /// The top on a phone: its own search field and layout (#2478).
    @State var header = AgentsHeader()
    var ownsTop: Bool { widthClass != .regular && unified == nil }
    #if os(iOS)
    /// The Separate layout's tab at regular width, the system's tab bar across the top: the split makes the tab bar's
    /// room once (`TabBarRoomOnce`, #8596). iOS only, as `TabBarRoomOnce` and the side bars are (#9310).
    var tabSplit: Bool {
        widthClass == .regular && !splitSideBars && (unified?.part == .persona || unified?.part == .agents)
    }
    @Environment(\.splitSideBars) var splitSideBars
    #endif
    /// This page opens the Agents' chats asked for from outside: all but the Persona tab's (the Separate layout's new
    /// look, #4206), whose column has no Agents; the Agents tab's takes them.
    var takesAgents: Bool { unified?.part != .persona }
    /// Where the list column's shown state is kept (`SplitListMemory`): each tab's own as before, the Sidebar layout's.
    var listKey: String {
        switch unified?.part {
        case nil, .agents: "agents.list"
        case .persona: "assistant.list"
        case .whole: "sidebar.list"
        }
    }
    /// Every page beside the one sidebar's column (#8359, docs/design/sidebar-navigation.md option 3): the Sidebar layout's,
    /// the Persona tab's and the Agents tab's (#8603). The list picks the page's root (`UnifiedSidebar.roots`), and the path
    /// holds only what is opened inside it. The Agents tab shows "Choose an Agent" while nothing is picked.
    var rootsMode: Bool { unified != nil }
    /// Laid out for searching (`AgentsHeader.compact`).
    var headerCompact: Bool { header.compact }
    /// Where the shell's bar is and how far it has faded for the rising field, read apart from this body (`AgentsTopBarPlace`).
    var topBarPlace: AgentsTopBarPlace { AgentsTopBarPlace(header: header) }
    @State var showNew = false
    /// New Session's sheet: RootView's on iOS, which outlives the tree a fold or an unfold builds again (#2836: the sheet
    /// closed with what was typed in it), this page's elsewhere.
    @Environment(\.newAgentShown) var hostedNewSession
    var newSession: Binding<Bool> { hostedNewSession ?? $showNew }
    @Environment(\.shownTree) var shownTree
    @Environment(\.builtTree) var builtTree
    @Environment(\.foldNavigation) var foldNav
    @Environment(\.agentConsoleMode) var agentConsoleMode
    /// This page's tree is not the one the window shows: one built before, on its way out after a fold or an unfold (or a
    /// new look), which lives on a moment (#2836). The chats asked for are the shown tree's page's to open, and what the
    /// app remembers is left alone: this page took the chat the new one opened again, and opened it where no one saw it.
    var leaving: Bool {
        guard let builtTree, let shown = shownTree?.tree else { return false }
        return shown !== builtTree
    }
    #if os(iOS)
    @State var personalEntry = PersonalAgentEntryModel()
    var showsPersonalEntry: Bool { personalEntry.isAvailable(for: model.api) }
    var personalCount: Int? { personalEntry.count(for: model.api) }
    var listedBotChats: Set<SessionKey> { personalEntry.botChats(for: model.api) }
    #else
    var showsPersonalEntry: Bool { true }
    var personalCount: Int? { nil }
    var listedBotChats: Set<SessionKey> { [] }
    #endif
    /// The ⋯ menu's actions, kept current by the list (not observed: see `AgentsListMenu`).
    @State var menuActions = AgentsListMenu.Actions()
    @StoredValue("dev.machineFilter") var machineFilter = ""

    /// The list has appeared once: pushes made before that are held back (`model.openChat`, #2061).
    @State var rootShown = false
    /// Whether the stack is in the middle of a push or a pop: a chat opened from outside waits for it (#1941).
    @State var stackStill = StackStillWatcher()
    /// The list under the stack has been shown once (#8467): from then on it stays in the tree.
    @State var listBuilt = false
    /// A launch onto a chat (`-openSession`, a notification, the chat open last time) on a phone leaves the list out
    /// until it could be seen (`AgentsListPending`): the chat goes over it at once, and building the list's view types
    /// took ~150 ms of the launch's main thread before the chat started. A chat on its way or open over it, and the list
    /// not shown yet; dropped, the list comes in.
    var listWaits: Bool {
        !listBuilt && (model.openChat != nil || model.openPersonalAgent != nil || !path.isEmpty)
    }

    /// An active search keeps the system navigation bar up over what is pushed (the chat showed it over its own
    /// header; closing the search once pushed is too late): opening something from the results closes the search
    /// first and pushes on the next turn of the run loop. The search's text and results stay for coming back.
    var pushing: Binding<NavigationPath> {
        Binding(get: { path }, set: { new in
            guard new.count > path.count else { return path = new }
            if ownsTop, searching || header.floating {
                // The custom field holds no navigation bar up: close it and push in the same turn.
                header.closeSearchForPush(wasSearching: searching)
                searching = false
                return path = new
            }
            guard searching else { return path = new }
            searchedBeforePush = query
            searching = false
            DispatchQueue.main.async { path = new }
        })
    }

    /// Programmatic list opens close the custom field just like a NavigationLink. System search keeps its own closing.
    var listPushPath: Binding<NavigationPath> { ownsTop ? pushing : $path }

    private var agentsSplitPlaceholder: some View {
        SplitPlaceholder(
            symbol: Theme.Icon.agents,
            title: String(localized: "Choose an Agent"),
            message: String(localized: "Click an agent in the list on the left to open its chat here.")
        )
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("ChatsView")
        #endif
        // Closing the search before a push from its results redraws the navigation with it, as when the list was
        // drawn here: drawn by the list alone, the chat came up under the system navigation bar again (SearchOpenTests).
        let _ = searching
        SplitNavigation(path: pushing, listKey: listKey,
                        destinations: AgentsDestinations(path: pushing, unifiedPath: unified == nil ? nil : pushing),
                        columnColor: unified == nil ? nil : UnifiedSidebar.columnColor,
                        rootsSwap: rootsMode, selection: rootsMode ? unified.map { AnyHashable($0.root) } : nil) {
            listColumn
        } empty: {
            if rootsMode, let unified, unified.part == .agents {
                // The Agents tab (#8603): the Agent picked in the list (or a space, a computer…) is the root, replaced
                // at once; nothing picked, "Choose an Agent".
                Group {
                    if let value = unified.root.value {
                        SidebarAgentsRootPage(value: value, path: pushing)
                            .id(value)
                            .sidebarRootPage(ownsBack: value.base is SessionKey)
                    } else {
                        agentsSplitPlaceholder
                    }
                }
                #if DEBUG && os(iOS)
                // On the page itself: on the tab's outer background the tab's badge count took the probe's value.
                .background { if ScreenProbe.enabled { SidebarPageProbe(root: unified.root, path: path.count, name: "sidebar-page-agents") } }
                #endif
            } else if rootsMode {
                // The Sidebar layout (#6332) and the Persona tab's (#4206): the page beside the sidebar. `AssistantView`
                // (embedded) draws the root the sidebar picked, the conversation or another page (#8359).
                AssistantView()
            } else {
                agentsSplitPlaceholder
            }
        }
        .environment(\.unifiedPath, unified == nil ? nil : pushing)
        #if os(iOS)
        // On a phone the sidebar is the drawer, the Persona conversation the page under everything it opens (#6332).
        .environment(\.splitDrawer, unified?.drawer)
        #endif
        .modifier(UnifiedFront(unified: unified, atRoot: rootsMode ? unified?.atRoot == true && path.isEmpty : path.isEmpty))
        #if DEBUG && os(iOS)
        .background { if rootsMode, ScreenProbe.enabled, let unified, unified.part != .agents { SidebarPageProbe(root: unified.root, path: path.count) } }
        #endif
        #if os(iOS)
        .tabActiveTask(id: model.api.map { PersonalAgentEntryModel.Connection($0) }) {
            await personalEntry.watch(model.api)
        }
        #endif
        // While searching the field rises into the bar the shell's floats over: the bar makes way (the field has its
        // own Cancel), as a system search takes the navigation bar, and comes back when the search closes (TestFlight 70:
        // the field was drawn under ☰, the switch and New Session). A result opened closes the search before the push
        // (`searchedBeforePush` set): the bar stays away rather than flash back for that moment.
        .overlay(alignment: .top) {
            ZStack {
                if let shell, path.isEmpty, ownsTop, !headerCompact {
                    // Fades with the field coming up into its row (`AgentsTopBarFade`), from the same animation. Gone
                    // once the field is up (`compact`: set when the rise ends, cleared before the way down): faded out,
                    // its controls were still in the accessibility tree over the field, ☰ found there and tappable.
                    AgentsTopBar(shell: shell, menuActions: menuActions) { newSession.wrappedValue = true }
                        .equatable()
                        .searchTraceMark("topbar")
                        .modifier(topBarPlace)
                        .allowsHitTesting(!searching)
                        .accessibilityHidden(searching)
                        .transition(.opacity)
                } else if let shell, path.isEmpty, !searching, searchedBeforePush == nil {
                    AgentsTopBar(shell: shell, menuActions: menuActions) { newSession.wrappedValue = true }
                        .equatable()
                        .transition(.opacity)
                }
            }
            .animation(Theme.Motion.state, value: ownsTop ? false : searching) // the bar only: not the list under it
        }
        .overlay {
            if ownsTop, path.isEmpty, SecondaryLayout<AgentDirectoryPlacement>(model.hub).choice(.search) != .hidden {
                AgentsSearchOverlay(header: header, shell: shell != nil, query: $query, begin: beginSearch,
                                    focused: riseSearch, cancel: endSearch)
            }
        }
        .animation(Theme.Motion.state, value: path.isEmpty)
        .environment(\.openSpace, spaceOpener.set { space in
            if spaceAt[path.count - 2] == space { path.removeLast() } else { pushSpace(space) }
        })
        .environment(\.openSubagentsOverview, subagentsOpener.set { key in
            #if os(iOS)
            AgentMenuRouting.shared.open(.subagents, at: key)
            #endif
            if searching { searching = false }
            openFromList(key)
        })
    }

    /// The list column: its own property, so Xcode 26.0 type-checks it apart from the split around it (#5333, #7173).
    /// Erased at its base (#6735): unoptimized, this getter reserves a stack slot for every modifier below, each holding
    /// the whole column (`MainPagesStackTests`).
    ///
    /// All of its modifiers in one chain are more than Xcode 26.0 type-checks as one expression (#9379, #7292: again after
    /// #7302 moved it here). So the chain is cut into four stages, each a function of the one before it that returns
    /// `some View`, and Swift types each apart. What a closure does is a method below the stages, not statements inside
    /// the chain, and the operator expressions that feed it are typed `let`s. The stages add the modifiers in the order the
    /// chain had, so the type built, its identity and what this getter reads are what they were. A stage that grows past a
    /// handful of modifiers is cut again.
    private var listColumn: some View {
        let column = AnyView(agentsColumn)
        let probed = listColumnProbes(column)
        let barred = listColumnBar(probed)
        let following = listColumnFollowing(barred)
        return listColumnOpening(following)
    }

    /// Stage 1 of `listColumn`: the header it hands the list, what it puts behind the list and the way back from a search.
    private func listColumnProbes(_ column: some View) -> some View {
        let clearsShellBar: Bool = shell != nil && !ownsTop && !searching
        return column
            .environment(header)
            // The shell's top bar floats over the navigation bar: beside the split this page's own bar makes room
            // for it (not the navigation container: a chat pushed on it must not move, nor the list on the way
            // back, #340). On a phone the room is the list's first row's (`AgentsHeader`).
            .background { ShellNavigationClearance(active: clearsShellBar) }
            .background { StackStillProbe(watcher: stackStill) }
            #if os(iOS)
            .background { if tabSplit { TabBarRoomOnce() } }
            #endif
            .onChange(of: path.isEmpty) { _, atList in backAtList(atList) }
    }

    /// Stage 2: the bar's items (on the Mac, buttons in the list column's own title row) and New Session's sheet.
    private func listColumnBar(_ column: some View) -> some View {
        withBarItems(column)
            .sheet(isPresented: $showNew) { NewChatView { session in newSessionStarted(session) } }
    }

    @ViewBuilder private func withBarItems(_ column: some View) -> some View {
        if columnHidesBar {
            column
        } else if #available(iOS 26.0, *) {
            column.pageToolbar { barItems }
        } else {
            column.pageToolbar { barItemsBeforeGlass }
        }
    }

    /// Stage 3: following the stack: the shell told where the page is, the path, the sidebar's pick and the Agents tab
    /// chosen again.
    private func listColumnFollowing(_ column: some View) -> some View {
        let workAtRoot: Bool = path.isEmpty && !searching
        let pickedRoot: SidebarPageRoot? = rootsMode ? unified?.root : nil
        return column
            // Searching is not the root either: the drawer would slide the page with the keyboard up and the field open.
            .onChange(of: workAtRoot, initial: true) { _, root in shell?.workAtRoot = root }
            .onChange(of: path) { _, p in stackPathChanged(to: p) }
            .onChange(of: pickedRoot) { _, root in sidebarRootPicked(root) }
            .background { AgentsRevealWatch { request in revealAgentsList(request) } }
    }

    /// Stage 4: taking what is asked for from outside, the list's first appearance and the assistant's switches.
    private func listColumnOpening(_ column: some View) -> some View {
        column
            .onChange(of: model.openChat, initial: true) { _, _ in openChatAsked() }
            .onChange(of: model.openPersonalAgent) { _, _ in openPersonalAgentAsked() }
            .onAppear { listAppeared() }
            .onChange(of: model.assistantSwitches) { assistantSwitched() }
    }

    /// The list column's bar items (`listColumnBar`): an empty middle while the shell's own bar floats over this one,
    /// else the page's own.
    @available(iOS 26.0, *)
    @ToolbarContentBuilder private var barItems: some ToolbarContent {
        if barFloatsOver {
            emptyMiddle.sharedBackgroundVisibility(.hidden)
        } else {
            pageItems
            #if os(iOS)
            // Where the system's Hide Sidebar was, in a glass circle of its own as that one: the column is slid
            // by a finger now (#4206).
            if showsHideList {
                ToolbarSpacer(.fixed, placement: .topBarTrailing)
                hideListItem
            }
            #endif
        }
    }

    /// `barItems` before iOS 26 (#6730): the bar has no glass behind its items to hide or to keep apart.
    @ToolbarContentBuilder private var barItemsBeforeGlass: some ToolbarContent {
        if barFloatsOver {
            emptyMiddle
        } else {
            pageItems
            #if os(iOS)
            if showsHideList { hideListItem }
            #endif
        }
    }

    /// The one sidebar's column hides its navigation bar (`agentsColumn`); its head and its Agents heading have the bar's
    /// buttons. Handed to the hidden bar all the same, UIKit was given them anew, their images looked up again, each time
    /// the column came back into the window: about a fifth of the main thread of every switch between the tabs of the
    /// open iPhone Duo or the iPad (#10303).
    private var columnHidesBar: Bool {
        #if os(iOS)
        unified != nil
        #else
        false
        #endif
    }

    /// The shell's own bar floats over this one (AgentsTopBar). Searching on a phone the field takes the bar's row: no
    /// title under it either.
    private var barFloatsOver: Bool { shell != nil || (ownsTop && header.up) }

    private var emptyMiddle: some ToolbarContent {
        ToolbarItem(placement: .principal) { Color.clear.frame(width: Theme.Size.hairline) }
    }

    @ToolbarContentBuilder private var pageItems: some ToolbarContent {
        // Not on the Mac (#907): the connection state is at the foot of the window's sections column (and
        // the page's while that is hidden), and holding the bar's middle this empty item pushed New Session
        // out of the list column, an empty stretch to its left over the conversation. Without it the
        // button sits at the list column's trailing edge, by the conversation, as Mail's compose does.
        ToolbarItem(placement: .principal) { ConnectionTitle() }
        // On the Mac the shell shows it, next to its sidebar button (MacShell).
        ToolbarItem(placement: .topBarLeading) { AgentsListMenu(actions: menuActions) }
        if showsPersonalEntry {
            ToolbarItem(placement: .topBarTrailing) {
                Button { openFromList(PersonalAgentsRoute()) } label: { Label("Bots", systemImage: Theme.Icon.personalAgents) }
                    .accessibilityIdentifier("agents.personal")
            }
        }
        if SecondaryLayout<AgentDirectoryPlacement>(model.hub).shows(.newAgent) {
            ToolbarItem(placement: .topBarTrailing) {
                Button { newSession.wrappedValue = true } label: { Label("New Session [Chats View 58e21b]", systemImage: Theme.Icon.compose) }
            }
        }
    }

    #if os(iOS)
    private var showsHideList: Bool { widthClass == .regular && unified == nil }
    private var hideListItem: some ToolbarContent { ToolbarItem(placement: .topBarTrailing) { SplitHideListButton() } }
    #endif

    /// The list column: the Agents list, or in the Sidebar layout the whole sidebar around it (#6332).
    @ViewBuilder private var agentsColumn: some View {
        #if os(iOS)
        if let unified {
            UnifiedSidebarColumn(state: unified) { rows in agentsList(rows: rows) }
                .toolbarVisibility(.hidden, for: .navigationBar)
        } else if ownsTop, listWaits {
            AgentsListPending { listBuilt = true }
        } else if let agentConsoleMode {
            VStack(spacing: 0) {
                AgentConsoleModePicker(mode: agentConsoleMode)
                agentsList(rows: nil).onAppear { listBuilt = true }
            }
        } else {
            agentsList(rows: nil).onAppear { listBuilt = true }
        }
        #else
        agentsList(rows: nil)
        #endif
    }

    private func agentsList(rows: AssistantSidebar?) -> AgentsList {
        #if os(iOS)
        let refreshPersonal: (() async -> Void)? = { [personalEntry, model] in
            if let api = model.api { await personalEntry.refresh(api) }
        }
        #else
        let refreshPersonal: (() async -> Void)? = nil
        #endif
        return AgentsList(path: listPushPath, spaceAt: $spaceAt, query: $query, searching: $searching,
                          searchedBeforePush: $searchedBeforePush, showNew: newSession, menuActions: menuActions, ownsTop: ownsTop,
                          showsPersonalEntry: showsPersonalEntry, personalCount: personalCount, listedBotChats: listedBotChats,
                          refreshPersonalEntry: refreshPersonal, beginSearch: beginSearch, sidebarRows: rows)
    }
}

/// The pages the Agents list opens, in either layout (`SplitNavigation`).
private struct AgentsDestinations: ViewModifier {
    @Binding var path: NavigationPath
    /// The Sidebar layout (#6332): the Persona page's places (Inbox, To-dos, Machines, extension pages) open on the same
    /// path, registered here with the Agents' own; nil elsewhere. `path` stays present in both layouts for task lineage.
    var unifiedPath: Binding<NavigationPath>? = nil

    func body(content: Content) -> some View {
        #if os(iOS)
        if let unifiedPath {
            agents(content).modifier(ShellDestinations(path: unifiedPath, enabled: true, agentRoutes: false))
        } else {
            agents(content)
        }
        #else
        agents(content)
        #endif
    }

    private func agents(_ content: Content) -> some View {
        content.modifier(AgentRouteDestinations(
            path: $path,
            style: .splitDetail,
            includesAgentsCatalog: true
        ))
    }
}

// MARK: Governed interactive controls shared by AgentsList / TopBar / SlotRows / BySpace / ByRepo / ByState

extension AgentsList {
    // MARK: Governed directory layout & visibility provenance (Core UI Governance)

    var directoryLayout: SecondaryLayout<AgentDirectoryPlacement> { SecondaryLayout(model.hub) }

    var showsDirectorySearch: Bool {
        directoryLayout.shows(.search) || (directoryLayout.choice(.search) == .more && directorySearchRequested)
    }

    var unifiedShowsDirectorySearch: Bool {
        unified != nil && !ownsTop && directoryLayout.choice(.search) != nil && showsDirectorySearch
    }

    var directorySearchChoice: UIPlacementVisibility? { directoryLayout.choice(.search) }
    var directoryFiltersChoice: UIPlacementVisibility? { directoryLayout.choice(.filters) }
    var showsDirectoryFilters: Bool { directoryLayout.shows(.filters) }
    var showsUnifiedNewAgent: Bool { directoryLayout.shows(.newAgent) }

    /// Filters live unpinned sessions once per `body` evaluation for groupings that display live sessions only.
    func liveSessionsForGrouping(_ grouping: DevGrouping, unpinned: [Session]) -> [Session] {
        switch grouping {
        case .todo: unpinned.filter { $0.state.isLive }
        case .direction: unpinned.filter { $0.state.isLive }
        case .state: unpinned.filter { $0.state.isLive }
        case .machine: unpinned.filter { $0.state.isLive }
        case .repo, .space, .app, .recent: []
        }
    }

    func liveUnpinnedSessions(_ unpinned: [Session]) -> [Session] {
        unpinned.filter { $0.state.isLive }
    }

    func keptSessions(for f: AgentFilter, in base: [Session]) -> Set<SessionKey> {
        Set(base.filter { f != .all && f.matches($0, muted: model.isMuted($0), hideAgentIntroducedUnread: f == .unread && !showHiddenAgentIntroduced && model.hidesAgentIntroducedUnread(for: $0)) }.map(\.key))
    }

    func agentsMarkAllSeenTrigger<Label: View>(_ unreadShown: [SessionKey], @ViewBuilder label: () -> Label) -> some View {
        Button {
            model.markSeen(unreadShown)
            kept = []
        } label: { label() }
    }

    func agentsLoadMoreTrigger<Label: View>(@ViewBuilder label: () -> Label) -> some View {
        Button { Task { await model.sessionLists.next() } } label: { label() }
    }

    func agentsMachineFilterChipTrigger<Label: View>(@ViewBuilder label: () -> Label) -> some View {
        Button {
            Haptics.tap()
            withAnimation(Theme.Motion.standard) { machineFilter = "" }
        } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsHighlightsFoldTrigger<Label: View>(
        title: String,
        groupID: String,
        folded: Bool,
        count: Int,
        topPadding: CGFloat,
        bottomPadding: CGFloat,
        @ViewBuilder label: () -> Label
    ) -> some View {
        FoldButton(title: title, folded: folded, detail: String(localized: "\(count) [Chats View cb60bd]"),
                   topPadding: topPadding, bottomPadding: bottomPadding) {
            Haptics.tap()
            feed.reader.keep("highlights:" + groupID)
            withAnimation(Theme.Motion.standard) { highlightsFolded[groupID] = !folded }
        } label: { label() }
    }

    #if os(iOS)
    func agentsSeenRowsSettingsTrigger<Label: View>(@ViewBuilder label: () -> Label) -> some View {
        Button {
            Haptics.tap()
            model.revealSeenRowsSetting = true
            model.settingsPath = NavigationPath([SettingsPage.appearance, SettingsPage.layout])
            model.showSettings()
        } label: { label() }
    }

    @ViewBuilder func agentsUnifiedPersonalTrigger<Label: View>(@ViewBuilder label: () -> Label) -> some View {
        if showsPersonalEntry {
            Button { openFromList(PersonalAgentsRoute()) } label: { label() }
                .buttonStyle(.plain)
                .accessibilityLabel("Bots")
                .accessibilityIdentifier("agents.personal")
        }
    }

    func agentsUnifiedNewTrigger<Label: View>(@ViewBuilder label: () -> Label) -> some View {
        Button { showNew = true } label: { label() }
            .buttonStyle(.plain)
            .accessibilityLabel("New Session [Chats View 58e21b]")
            .accessibilityIdentifier("sidebar-agents-new")
    }
    #endif

    func agentsSessionlessCardTrigger<Label: View>(_ ix: Interaction, @ViewBuilder label: () -> Label) -> some View {
        Button { answering = ix } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsSubtasksToggleTrigger<Label: View>(parent: SessionKey, hasFound: Bool, @ViewBuilder label: () -> Label) -> some View {
        Button {
            Haptics.tap()
            withAnimation(Theme.Motion.standard) {
                if !hasFound {
                    if expandedTasks.remove(parent) == nil { expandedTasks.insert(parent) }
                } else if foldedFound.remove(parent) == nil {
                    foldedFound.insert(parent)
                }
            }
        } label: { label() }
            .buttonStyle(.plain)
    }

    @ViewBuilder func agentsSearchResultTrigger<Label: View>(key: SessionKey, @ViewBuilder label: () -> Label) -> some View {
        if searching {
            Button { openFromSearch(key) } label: { label() }
                .buttonStyle(.plain)
        }
    }

    /// A split sidebar's value link owns selection outside the bound detail path. Use the path on iOS so tab
    /// selection can clear every Agent detail, without rebuilding the list and losing its state.
    @ViewBuilder func agentNavigationLink<Content: View>(_ key: SessionKey, @ViewBuilder content: () -> Content) -> some View {
        #if os(iOS)
        // A split's sidebar can read compact: use the parent page's layout, not the column's width class.
        if !ownsTop {
            Button { openFromList(key) } label: { content() }
                .buttonStyle(.plain)
        } else {
            NavigationLink(value: key, label: content)
        }
        #else
        NavigationLink(value: key, label: content)
        #endif
    }

    func agentsFoldTrigger<Label: View>(id: String, @ViewBuilder label: () -> Label) -> some View {
        Button { toggleFold(id) } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsSectionFold<Label: View, Accessory: View>(
        title: String,
        foldID: String,
        folded: Bool,
        detail: String,
        identifier: String? = nil,
        topPadding: CGFloat = Theme.Space.flush,
        bottomPadding: CGFloat = Theme.Space.flush,
        shown: Bool? = nil,
        @ViewBuilder label: () -> Label,
        @ViewBuilder accessory: () -> Accessory
    ) -> some View {
        FoldButton(title: title, folded: folded, detail: detail, identifier: identifier,
                   topPadding: topPadding, bottomPadding: bottomPadding,
                   action: { if let shown { toggleFold(foldID, shown: shown) } else { toggleFold(foldID) } },
                   label: label, accessory: accessory)
    }

    func agentsSectionFold<Label: View>(
        title: String,
        foldID: String,
        folded: Bool,
        detail: String,
        topPadding: CGFloat = Theme.Space.flush,
        bottomPadding: CGFloat = Theme.Space.flush,
        shown: Bool? = nil,
        @ViewBuilder label: () -> Label
    ) -> some View {
        FoldButton(title: title, folded: folded, detail: detail,
                   topPadding: topPadding, bottomPadding: bottomPadding) {
            if let shown { toggleFold(foldID, shown: shown) } else { toggleFold(foldID) }
        } label: {
            label()
        }
    }

    func agentsBadgeCount(_ count: Int, tone: StatusTone) -> some View {
        CountBadge(count: count, look: .tone(tone))
    }

    #if os(iOS)
    func agentsWorktreeCatalogControl<Label: View, MenuContent: View>(
        _ w: RepoTree.Worktree,
        @ViewBuilder label: () -> Label,
        @ViewBuilder actions: () -> MenuContent
    ) -> some View {
        WorkspaceSidebarControl(open: { openWorktree(w) }, label: label, actions: actions)
    }
    #endif

    func agentsWorktreeOpen<Label: View>(_ w: RepoTree.Worktree, @ViewBuilder label: () -> Label) -> some View {
        Button { openWorktree(w) } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsWorktreeToggle<Label: View>(_ w: RepoTree.Worktree, @ViewBuilder label: () -> Label) -> some View {
        Button { toggleWorktree(w) } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsTodoSpaceItem(group: SpaceGroup) -> some View {
        TodoSpaceMenuItem(group: group) { todoID in openFromList(TodoDetailRoute(id: todoID)) }
    }

    func agentsOpenTodoTrigger<Label: View>(id: String, @ViewBuilder label: () -> Label) -> some View {
        Button { openFromList(TodoDetailRoute(id: id)) } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsOpenSessionTrigger<Label: View>(key: SessionKey, @ViewBuilder label: () -> Label) -> some View {
        Button { openFromList(key) } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsQuietToggle<Label: View>(id: String, open: Bool, @ViewBuilder label: () -> Label) -> some View {
        Button {
            withAnimation(Theme.Motion.standard) {
                if open { expandedQuiet.remove(id) } else { expandedQuiet.insert(id) }
            }
        } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsShowAllTrigger<Label: View>(key: String, open: Bool, @ViewBuilder label: () -> Label) -> some View {
        Button {
            Haptics.tap()
            withAnimation(Theme.Motion.standard) {
                if open { _ = expandedIdle.remove(key) } else { _ = expandedIdle.insert(key) }
            }
        } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsExpandIdleTrigger<Label: View>(key: String, @ViewBuilder label: () -> Label) -> some View {
        Button {
            Haptics.tap()
            withAnimation(Theme.Motion.standard) { _ = expandedIdle.insert(key) }
        } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsCollapseIdleTrigger<Label: View>(key: String, @ViewBuilder label: () -> Label) -> some View {
        Button {
            withAnimation(Theme.Motion.standard) { _ = expandedIdle.remove(key) }
        } label: { label() }
    }

    func agentsMarkSeenMenuItem(_ rows: [Session]) -> some View {
        Button { model.markSeen(rows.map(\.key)) } label: {
            Label(StateName.markAllSeen(), systemImage: Theme.Icon.success)
        }
    }

    /// A section's Clear Seen (N) (#12514): the rows read during this visit and kept there leave it, as a pull to refresh
    /// lets every one of them go; under a quick filter they leave the list, as its Mark All as Seen's do.
    func clearSeenButton(_ keys: [SessionKey]) -> some View {
        Button {
            Haptics.tap()
            withAnimation(Theme.Motion.standard) {
                model.releaseSeen(keys)
                kept.subtract(keys)
            }
        } label: {
            Text(SeenRows.clearTitle(keys.count))
                .font(Theme.Font.secondary)
                .foregroundStyle(Theme.accent)
                .textCase(nil)
                .lineLimit(1)
                .fixedSize()
                .tapTargetHeight(alignment: .bottom)
                .contentShape(.rect)
        }
        .buttonStyle(.borderless)
        .accessibilityHint(SeenRows.clearHint)
        .accessibilityIdentifier("agents.clearSeen")
    }

    @ViewBuilder func agentsSpaceHeaderActions(_ g: SpaceGroup) -> some View {
        if SecondaryLayout<AgentDirectoryPlacement>(model.link(g.group)).shows(.newInGroup),
           let folder = availableProjectFolder(g) {
            Button {
                startingProject = folder
            } label: {
                ThemedIcon(Theme.Icon.add).font(Theme.Font.label).foregroundStyle(.secondary)
                    .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("agents.project.new")
            .accessibilityLabel("New Agent in \(g.headingLabel)")
        }
        let groupLayout = SecondaryLayout<AgentDirectoryPlacement>(model.link(g.group))
        if g.workspaceGroupID == nil, groupLayout.choice(.groupActions) != .hidden {
            Menu {
                if groupLayout.choice(.newInGroup) == .more { newInGroupAction(g) }
                spaceMenu(g)
            } label: {
                headerMenuLabel
            }
            // Compact List: as quiet as the counts beside it (a Menu's label takes the accent otherwise).
            .tint(compact ? Color.secondary : nil)
            .labelOnlyMenu()
            .accessibilityLabel("More actions for \(g.name) [Chats View 661d12]")
        }
    }

    /// The long press on a space's header or on its Idle Spaces row (#19119): New Agent there, then the ⋯'s items. It
    /// had only New Agent, and only while that could start, so most idle rows took a long press without a menu.
    @ViewBuilder func spaceLongPressMenu(_ g: SpaceGroup) -> some View {
        let layout = SecondaryLayout<AgentDirectoryPlacement>(model.link(g.group))
        if layout.choice(.newInGroup) != .hidden { newInGroupAction(g) }
        if layout.choice(.groupActions) == .more, g.workspaceGroupID == nil {
            Menu("Group Actions") { spaceMenu(g) }
        } else if layout.choice(.groupActions) != .hidden {
            spaceMenu(g)
        }
    }

    @ViewBuilder func newInGroupAction(_ g: SpaceGroup) -> some View {
        if let folder = availableProjectFolder(g) {
            Button {
                startingProject = folder
            } label: {
                Label("New Agent in \(g.headingLabel)", systemImage: Theme.Icon.add)
            }
        }
    }
}

extension QuickFilterBar {
    @ViewBuilder func quickFilterHighlightsTrigger<Label: View>(@ViewBuilder label: () -> Label) -> some View {
        if highlightsOffered {
            let on = highlightsSelected
            Button { if !on { chooseHighlights() } } label: { label() }
                .buttonStyle(.plain)
                .accessibilityIdentifier("agents.filter." + AgentHighlightsTab.id)
                .accessibilityLabel(AgentHighlightsTab.title)
                .accessibilityAddTraits(on ? .isSelected : [])
        }
    }

    func quickFilterChoiceTrigger<Label: View>(_ f: AgentFilter, on: Bool, @ViewBuilder label: () -> Label) -> some View {
        Button { if !on { choose(f) } } label: { label() }
            .buttonStyle(.plain)
            .accessibilityIdentifier("agents.filter." + f.rawValue)
            .accessibilityLabel(counts[f].map { "\(f.title) \($0)" } ?? f.title)
            .accessibilityAddTraits(on ? .isSelected : [])
    }
}

extension SlotRow {
    @MainActor @ViewBuilder func slotRowStateIndicator(indented: Bool) -> some View {
        if dot {
            AgentStateBadge(state: session.state, waiting: session.waitsInBackground, justFinished: session.showsJustFinished(muted: muted))
                .padding(.leading, indented ? Theme.Space.l : 0)
        }
    }
}

extension CompactSlotRow {
    @MainActor var compactSlotStateIndicator: some View {
        AgentStateBadge(state: session.state, waiting: session.waitsInBackground, justFinished: session.showsJustFinished(muted: muted))
            .scaleEffect(0.8)
    }
}

extension AgentsTopBar {
    @ViewBuilder var topBarNewTrigger: some View {
        if SecondaryLayout<AgentDirectoryPlacement>(model.hub).shows(.newAgent) {
            ShellCircleButton(symbol: Theme.Icon.compose, label: String(localized: "New Session [Chats View 58e21b]"), id: "agents-new", action: newSession)
        }
    }

    var topBarDrawerTrigger: some View {
        ShellPersonaButton(id: "work-sidebar-button") { shell.drawer.open() }
    }
}

extension RenameSpaceAlert {
    @ViewBuilder var renameSpaceAlertActions: some View {
        Button("Cancel", role: .cancel) {}
        Button("Save") {
            if let g = group { Task { await model.renameSpace(g, to: name) } }
        }
    }
}

extension RenameSessionAlert {
    @ViewBuilder var renameSessionAlertActions: some View {
        Button("Cancel", role: .cancel) {}
        Button("Save") {
            guard let s = session else { return }
            let body = SessionRenameForm.body(s, tab: tab, title: title, unified: unified)
            guard body.tabName != nil || body.title != nil else { return }
            Task { await model.renameSession(s.key, tab: body.tabName, title: body.title) }
        }
    }
}

@MainActor func agentsFoldActionTrigger<Label: View>(action: @escaping () -> Void, @ViewBuilder label: () -> Label) -> some View {
    Button(action: action) { label() }
        .buttonStyle(.plain)
}

/// Agents' Needs your input: every card but the assistant's, on the machine and hub picked. A card on no session (`personad
/// ask` outside herdr) or on one not listed yet is here too, as the tab's badge counts it (#4059).
enum AgentsNeedsYou {
    static func cards(_ all: [Interaction], session: (SessionKey) -> Session?, machine: String = "", hub: String? = nil,
                      excluding: Set<SessionKey> = []) -> [Interaction] {
        let matched = all.filter { ix in
            session(ix.sessionKey)?.assistant != true && session(ix.sessionKey)?.hiddenByDirectory != true && (machine.isEmpty || ix.machineRef.path == machine)
                && (hub.map { HubFilter.matches($0, ix.group) } ?? true)
        }
        return BotHomeChats.visibleCards(matched, excluding: excluding)
    }
}

extension SectionHeader {
    func sectionCountPill(_ count: Int) -> some View {
        CountBadge(count: count, look: .tone(tone))
    }
}

extension SourceLabel {
    func sourceLinkTrigger<Label: View>(link: URL, @ViewBuilder label: () -> Label) -> some View {
        Button { openURL(link) } label: { label() }
            .buttonStyle(.plain)
    }
}

extension SpaceMenuItems {
    @ViewBuilder var spaceMenuActionItems: some View {
        if let open {
            Button(action: open) { Label("Open Space", systemImage: Theme.Icon.openSpace) }
        }
        let unread = group.sessions.filter { $0.needsSeen(muted: model.isMuted($0)) }.map(\.key)
        if !unread.isEmpty {
            Button { model.markSeen(group.sessions.map(\.key)) } label: {
                Label(StateName.markAllSeen(unread.count), systemImage: Theme.Icon.success)
            }
        }
        if let rename, group.spaceID != "-", !group.isHomeSpace {
            Button(action: rename) { Label("Rename Space", systemImage: Theme.Icon.edit) }
        }
        if let linkTodo {
            SpaceTodoMenu(group: group, link: linkTodo)
        }
        Button { model.togglePin(group) } label: {
            Label(model.isPinned(group) ? String(localized: "Unpin Space") : String(localized: "Pin Space"), systemImage: model.isPinned(group) ? Theme.Icon.unpin : Theme.Icon.pin)
        }
        Button { model.toggleMute(group) } label: {
            Label(model.isMuted(group) ? String(localized: "Unmute Space") : String(localized: "Mute Space"), systemImage: model.isMuted(group) ? Theme.Icon.unmute : Theme.Icon.mute)
        }
    }
}
