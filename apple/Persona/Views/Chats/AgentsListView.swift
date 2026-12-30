import BeautifulUI
import OSLog
import PersonaModuleAPI
import PersonaWire
import SwiftUI

/// The Agents list itself: what follows the hub's pushes (`ChatsView` holds the navigation and the toolbar).
struct AgentsList: View {
    @State var workspaceCatalog = WorkspaceCatalog()
    @State var openedWorkspace: String? = nil
    @State var creatingChild: HostWorkspace? = nil
    @State var createdWorktree: HostWorkspace? = nil
    @State var startingWorktree: HostWorkspace? = nil
    @State var startingProject: AgentProjectFolder? = nil
    @State var renamingWorktree: HostWorkspace? = nil
    /// The Orca worktree whose Delete Worktree… sheet is open (#17056).
    @State var deletingWorktree: WorktreeDeletionTarget? = nil
    /// iPhone Duo's bars down the side: the shell's bar is the side rail, and the list needs no room for it at its top.
    @Environment(\.shellRailEdge) var railEdge
    static let emptyMessage = String(localized: "Start an agent on any of your computers, then follow it live and take over from your phone.")
    /// No computer yet (a hub with machines_add): as the machines page says it (docs/assistant/onboarding.md 4.5「Rewriting empty states」).
    static let emptyNoComputerTitle = String(localized: "No computers yet")
    static let emptyNoComputerMessage = String(localized: "Add one and Persona can work on it for you.")
    @Environment(AppModel.self) var model
    @Environment(\.shell) var shell
    @Environment(\.agentConsole) var agentConsole
    /// The list's own column: regular beside the iPad's split; on a phone's split (iPhone Duo open) the sidebar column
    /// reads compact while the page is regular (#1971). `pushedOver` goes by `ownsTop` instead (#3680).
    @Environment(\.horizontalSizeClass) var widthClass
    @Binding var path: NavigationPath
    @Binding var spaceAt: [Int: String]
    @Binding var query: String
    @Binding var searching: Bool
    @Binding var searchedBeforePush: String?
    @Binding var showNew: Bool
    var menuActions: AgentsListMenu.Actions
    /// A phone: the page's own top (`AgentsHeader`), not the system's search.
    var ownsTop: Bool
    var showsPersonalEntry: Bool
    /// How many personal agent conversations there are, for their group's heading (nil while unknown).
    var personalCount: Int?
    /// Open Home Chats of bots that currently have a visible row in Bots (#42034).
    var listedBotChats: Set<SessionKey> = []
    var refreshPersonalEntry: (() async -> Void)? = nil
    var beginSearch: () -> Void
    /// The Sidebar layout (#6332): the Persona sidebar's rows (the pages, Persona's chats), held above the Agents, which
    /// get a heading of their own with the list's ⋯, Bots and New Session (`UnifiedSidebarColumn`).
    var sidebarRows: AssistantSidebar? = nil
    @Environment(\.unifiedSidebar) var unified
    /// The split it is in (the Sidebar layout on a phone: the drawer's, `SplitDetail.drawer`).
    @Environment(\.splitDetail) var split

    @State var searchClose = SearchCloseWatcher()
    @Environment(AgentsHeader.self) var header
    /// Laid out for searching (`AgentsHeader.compact`).
    var compactTop: Bool { ownsTop && header.compact }
    // What the list keeps is read by the keys and rules Forward To reads it by too (`AgentListSettings`, #28723); the
    // machine menu and Search In are read here as well, for the controls that show them.
    @StoredValue(AgentListSettings.machineKey) var machineFilter = ""
    /// What the search reads (#7443; the ⋯ menu's Search In), applied only while something is searched.
    @StoredValue(AgentSearchScope.key) var searchScope: AgentSearchScope = .all
    /// The group the list shows when narrowed: the current hub's (`HubFilter.shown`, #11657).
    var hubFilter: String { AgentListSettings.hubFilter(model) }
    /// The grouping in use (`DevGrouping.resolved`), by repository first (#2108).
    var grouping: DevGrouping { AgentListSettings.grouping(console: agentConsole) }
    /// The order in use: the hub's where it keeps one (#21953), else this device's (`AgentSort`).
    var sort: AgentSort { AgentListSettings.sort(model) }
    /// Compact List: one line per agent.
    @StoredValue("dev.compact") var compact = false
    /// How a row with the agent's latest words is drawn otherwise (#2530, Settings › Appearance › Layout).
    @StoredValue(AgentRowStyle.key) var rowStyle: AgentRowStyle = .standard
    /// Folded sections (spaces, machines, states), one id per line.
    @StoredValue("dev.folded") var foldedList = ""
    /// The notice that read rows now stay (`seenRowsNotice`, #12514) was closed, or the choice made in Settings.
    @StoredValue(SeenRows.noticedKey) var seenRowsNoticed = false
    /// Whether the user manually picked the experimental Highlights tab (#18803, #18885); never auto-enabled.
    @StoredValue(AgentHighlightsTab.storedSelectionKey) var storedHighlightsSelected = false
    @State var quick: AgentFilter = .all
    @State var directorySearchRequested = false

    @State var highlights = AgentHighlightsStore()
    @State var highlightsFolded: [String: Bool] = [:]
    @State var highlightsFocusedExpanded = false
    @State var showHiddenDirectories = false
    @State var paginationArmed = false

    var highlightsOffered: Bool {
        model.agentsHighlightsEnabled && !highlights.isUnsupported && !agentConsole
    }

    var showingHighlights: Bool {
        AgentHighlightsTab.isShowing(enabled: model.agentsHighlightsEnabled,
                                     unsupported: highlights.isUnsupported,
                                     selected: storedHighlightsSelected,
                                     agentConsole: agentConsole)
    }

    var selectedHub: String? { AgentListSettings.selectedHub(model) }

    /// What this open list holds on top of what it keeps (`AgentListSettings.Live`).
    var live: AgentListSettings.Live {
        .init(console: agentConsole, quick: quick, query: query, scope: appliedScope, kept: kept, includeHidden: showHiddenDirectories,
              revealAgentIntroducedUnread: showHiddenAgentIntroduced,
              botsShown: showsPersonalEntry, listedBotChats: listedBotChats)
    }

    var listQuery: SessionListQuery { AgentListSettings.listQuery(model, live: live) }
    /// Under a quick filter, the agents it showed stay until it is chosen again: one opened from Unread is seen now
    /// but keeps its place, so the next one is still right below it.
    @State var kept = Set<SessionKey>()
    /// Per-visit inline toggle inside Unread to temporarily reveal hidden agent-introduced sessions.
    @State var showHiddenAgentIntroduced = false
    @State var expandedQuiet = Set<String>()
    @State var expandedIdle = Set<String>()
    /// The agents whose Subtasks are open (`CodexTasks`), and, searching, those whose found subtasks were folded.
    @State var expandedTasks = Set<SessionKey>()
    @State var foldedFound = Set<SessionKey>()
    @State var renamingSpace: SpaceGroup? = nil
    @State var renamingSession: Session? = nil
    @State var closingSession: Session? = nil
    @State var deletingSession: Session? = nil
    @State var linkingSession: Session? = nil
    @State var linkingSpace: SpaceGroup? = nil
    /// A card on no session, open in a sheet of its own (#4059): it has no chat to go to.
    @State var answering: Interaction? = nil
    /// The long-press menu's actions on a row (not observed: see `AgentRowMenu`).
    @State var rowActions = AgentMenuHandlers()
    /// Opens an unread folded side session in one tap (`\.openUnreadSide`): the same object for the list's life (#13524).
    @State var sideOpener = SideSessionOpener()
    @State var takeoverCoordinator = CodexTakeoverCoordinator()
    /// The agents, the questions and the machines the list shows (`AgentsFeed`): held still while it is scrolled or
    /// out of sight.
    @State var feed = AgentsFeed()
    #if DEBUG && os(iOS)
    @State var sortShadow = AgentSortShadowObserver()
    #endif

    /// The machines and agents the rows name, as the body last saw them (`Lookup`).
    @State var lookup = Lookup()
    /// Machines whose herdr does not run: a row with Start each (#1916).
    @State var herdr = HerdrWatch()

    /// A page pushed over the list. Whether it is out of sight for another reason (the shell's other page, another tab)
    /// is `AgentsCoverWatch`'s to read, not this body's (#5438). Goes by the page's layout (`ownsTop`), not this column's
    /// width class: the split's sidebar column reads compact on a phone (#1971), and on iPhone Duo open the list beside
    /// a chat opened in code (the one remembered at launch, a card, New Session, a worktree line) was held as out of
    /// sight: its last lines, order and new agents stopped coming in (#3680).
    var pushedOver: Bool {
        ownsTop && !path.isEmpty
    }

    var sessions: [Session] { feed.following ? feed.sessions : model.sessionLists.sessions }

    var machines: [Machine] { feed.following ? feed.machines : model.scopedMachines() }
    /// What the rows read (a machine's name, an agent's label), filled by each run of the body and not observed. SwiftUI
    /// tracks what each row of a `List` read when it was last drawn: a row that asked the model for its machine went on
    /// following the machines while the list was held, was drawn again by the next push, and the `List` measured its
    /// rows anew mid-glide (the content jumped by the difference from its estimate).
    final class Lookup {
        var machines: [MachineRef: Machine] = [:]
        var sessions: [SessionKey: Session] = [:]
        var scopes: [String: RuntimeSessionLists.Scope] = [:]
        var projection: AgentListProjection?
        /// The Needs You section's rows (`AgentsNeedsYou`), which its filter counts too: sessions, not cards.
        var needsYou: Int?
        /// Cached parsed set for `dev.folded` so `isFolded(_:)` avoids per-call `.split` + `Set` rebuilds.
        var foldedCache: AgentsFoldedCache?

        func update(_ projection: AgentListProjection) {
            guard self.projection?.identity != projection.identity else { return }
            self.projection = projection
            machines = projection.machinesByRef
            sessions = projection.sessionsByKey
            scopes = projection.scopes
        }

        func foldedSet(for raw: String) -> Set<String> {
            if foldedCache == nil { foldedCache = AgentsFoldedCache() }
            return foldedCache!.foldedSet(for: raw)
        }
    }

    func machine(_ ref: MachineRef) -> Machine? { lookup.machines[ref] }

    var showsHerdrNotices: Bool { query.isEmpty && model.connection.shown == .online && (!herdrStopped.isEmpty || !orcaStopped.isEmpty) }

    /// Beside the split (the Mac): the 「herdr 没在运行」 rows under the filter bar, not as the list's first section, which
    /// a grouped list pads above for a header (an empty band between the bar and the row; `docs/lessons/macos.md`).
    var herdrNoticesAbove: some View {
        VStack(spacing: 0) {
            ForEach(herdrStopped) { m in
                HerdrNoticeRow(machine: m, watch: herdr)
                    .padding(.horizontal, Theme.Space.page)
                    .padding(.vertical, Theme.Space.s)
                Divider().padding(.leading, Theme.Space.page)
            }
            ForEach(orcaStopped) { machine in
                OrcaNoticeRow(machine: machine)
                    .padding(.horizontal, Theme.Space.page)
                    .padding(.vertical, Theme.Space.s)
                Divider().padding(.leading, Theme.Space.page)
            }
        }
    }

    var orcaStopped: [Machine] {
        machines.filter { machine in
            OrcaNoticeRow.stopped(machine) && (machineFilter.isEmpty || machine.ref.path == machineFilter) &&
                (!model.isMultiHub || HubFilter.matches(hubFilter, machine.group))
        }
    }

    /// The machines with a 「herdr 没在运行」 row, under the machine menu and the group of hubs shown.
    var herdrStopped: [Machine] {
        machines.filter { m in
            herdr.stopped.contains(m.ref) && HerdrWatch.watched(m) && (machineFilter.isEmpty || m.ref.path == machineFilter) &&
                (!model.isMultiHub || HubFilter.matches(hubFilter, m.group))
        }
    }
    func session(_ key: SessionKey) -> Session? { lookup.sessions[key] }

    /// The scope the list applies. The Sidebar layout's field (chats and Agents) names no scope: Full Text there
    /// (`AgentsListMenu`).
    var appliedScope: AgentSearchScope {
        unified == nil ? searchScope.applied(query: query, searching: searching) : .all
    }

    /// Small value inputs, not a fingerprint of the inventory. Paging counts and preferences remain partitioned.
    func projectionSettings() -> AgentListProjection.Settings { AgentListSettings.projection(model, live: live) }

    func listProjection() -> AgentListProjection {
        let settings = projectionSettings()
        let partitions = AgentListProjectionCache.partitions(model)
        let follows = feed.following && feed.hasPartitions(partitions)
        let asks = ChildSessions.asks(model.aggregatePendingInteractions)
        let key = AgentListProjectionCache.Key(revision: feed.revision, partitions: partitions, settings: settings,
                                               workspaceRevision: workspaceCatalog.revision, asks: asks)
        return feed.projection.resolve(key, immediate: !follows || feed.immediateRevision == key.revision,
            input: { .init(sessions: follows ? feed.sessions : model.sessionLists.sessions,
                           machines: follows ? feed.machines : model.scopedMachines(), settings: settings,
                           workspaces: workspaceCatalog.workspaces, asks: asks) },
            valid: { key in
                key.revision >= feed.immediateRevision && AgentListProjectionCache.partitions(model) == key.partitions &&
                    projectionSettings() == key.settings && workspaceCatalog.revision == key.workspaceRevision &&
                    key.asks == asks
            },
            canPublish: { key in feed.mayPublish(key.revision) },
            willPublish: { feed.reader.willChange() })
    }

    @discardableResult
    func shadowSubmit(active: [SpaceGroup], quiet: [SpaceGroup]) -> Int {
        #if DEBUG && os(iOS)
        guard sortShadow.enabled else { return 0 }
        let snapshot = shadowPresentation(active + quiet)
        sortShadow.submit(feed: feed, settings: projectionSettings(), presentation: snapshot)
        return 0
        #else
        return 0
        #endif
    }

    #if DEBUG && os(iOS)
    func shadowPresentation(_ groups: [SpaceGroup]) -> AgentSortPresentation {
        guard sortShadow.enabled else { return .init() }
        var result = AgentSortPresentation(folded: folded, expandedIdle: expandedIdle,
                                           expandedQuiet: expandedQuiet, compact: compact)
        let settings = projectionSettings()
        for group in groups where group.bounded {
            result.bounded.insert(group.id)
            if let counts = model.sessionLists.aggregate(AgentListProjection.aggregateScope(group, settings: settings)) {
                result.aggregate[group.id] = counts
            }
        }
        return result
    }
    #endif

    func withAggregate(_ group: SpaceGroup) -> SpaceGroup {
        guard group.bounded, let scope = lookup.scopes[group.id] else { return group }
        var group = group
        group.aggregate = model.sessionLists.aggregate(scope)
        return group
    }

    /// The agents the machine menu and the search leave, as the current publication last derived them.
    var base: [Session] { listProjection().base }

    /// Cached parsed set of folded section IDs (avoids re-splitting `foldedList` on every `isFolded(_:)` call).
    var folded: Set<String> { lookup.foldedSet(for: foldedList) }

    /// Folded as shown: a search opens every folded section, so no match hides behind a fold (folded spaces showed
    /// only their header, and the agent searched for was not there to open; quiet spaces and idle rows already open).
    /// Sections that start folded: By Status's Seen is the long tail. For them the saved list holds "!<id>" once opened.
    static let foldedByDefault: Set<String> = ["state/idle"]
    /// Sections whose default depends on what they hold (Started Manually and Unassigned, `TodoAgentGroup.folded`): the
    /// saved list holds "<id>" or "!<id>" once the user chose, nothing until then (#1836, #6458).
    static let foldedByChoice: Set<String> = ["todo:none", "todo:manual"]

    /// Starts folded: `foldedByDefault`, and a working tree's「N 个子项」(#3075).
    static func foldsByDefault(_ id: String) -> Bool {
        foldedByDefault.contains(id) || id.hasSuffix(RepoTree.childFoldSuffix) || id.hasSuffix(RepoTree.agentsFoldSuffix)
    }

    func isFolded(_ id: String, otherwise fallback: Bool = false) -> Bool {
        AgentsFoldedCache.isFolded(
            id,
            in: folded,
            queryEmpty: query.isEmpty,
            otherwise: fallback,
            foldedByChoice: Self.foldedByChoice,
            foldsByDefault: Self.foldsByDefault
        )
    }

    func setFolded(_ ids: Set<String>) { foldedList = ids.sorted().joined(separator: "\n") }

    /// `ids` folded (true) or open, on top of what is saved.
    func folding(_ ids: some Sequence<String>, _ fold: Bool, in f: Set<String>) -> Set<String> {
        var f = f
        for id in ids {
            if Self.foldedByChoice.contains(id) {
                f.remove(id)
                f.remove("!" + id)
                f.insert(fold ? id : "!" + id)
                continue
            }
            let key = Self.foldsByDefault(id) ? "!" + id : id
            let marks = Self.foldsByDefault(id) ? !fold : fold // a default-folded section marks being open
            if marks { f.insert(key) } else { f.remove(key) }
        }
        return f
    }

    /// `shown`: whether it is folded on screen when that is not `isFolded(id)` alone (Unassigned's own default), so a
    /// tap always flips what is seen.
    func toggleFold(_ id: String, shown: Bool? = nil) {
        Haptics.tap()
        feed.reader.keep(id)
        let f = folding([id], !(shown ?? isFolded(id)), in: folded)
        if shown ?? isFolded(id), let scope = lookup.scopes[id] { Task { await model.sessionLists.expand(scope) } }
        withAnimation(Theme.Motion.standard) { setFolded(f) }
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AgentsList")
        #endif
        let projection = listProjection()
        let _ = lookup.update(projection)
        let base = projection.base
        let matching = projection.matching
        let filtered = projection.filtered
        let unpinned = projection.unpinned
        // Paging counts arrive per header: overlaid here (O(sections)), not a reason to derive the inventory again.
        let active = projection.active.map(withAggregate)
        let quiet = projection.quiet.map(withAggregate)
        let _ = shadowSubmit(active: active, quiet: quiet)
        let pinnedAgents = projection.pinnedAgents
        // One row per session that waits for the user, its cards under it (`AgentsNeedsYou`): the section, the Needs
        // You filter and the tab's badge count these rows.
        let cardSession = model.cardSessionResolver() // the same row for a card here as in the counts
        let waiting = AgentsNeedsYou.rows(
            cards: AgentsNeedsYou.cards(feed.following ? feed.interactions : model.scopedInteractions, session: { cardSession($0) ?? session($0) },
                                        machine: machineFilter, hub: model.isMultiHub ? hubFilter : nil,
                                        excluding: projection.omittedBotHomeKeys),
            waiting: AgentsNeedsYou.waiting(base)) // a folded child's card sits under its parent; a subtask the hub did not fold stays its own row
        let _ = (lookup.needsYou = waiting.count)
        let needsYou = quick == .all || quick == .needsYou ? waiting : []
        let interactions = needsYou.flatMap(\.cards)
        let unreadShown = projection.unread
        let byHost = projection.byHost
        let tree = projection.tree

        // Compute live unpinned sessions, By To-do groups, and By Pinned direction layout at most once per body run so
        // both the ⋯ menu's Collapse All sections and the list sections reuse the same derived result.
        let liveUnpinned = liveSessionsForGrouping(grouping, unpinned: unpinned)
        let resolvedDirectionLayout: DirectionAgentSections? = grouping == .direction ? directionLayout(liveUnpinned) : nil
        let resolvedTodoGroups: [TodoAgentGroup]? = {
            guard grouping == .todo || (grouping == .direction && resolvedDirectionLayout == nil) else { return nil }
            let keepEmpty = query.isEmpty && quick == .all && !liveUnpinned.isEmpty
            return TodosLogic.buildTodoAgentGroups(
                sessions: liveUnpinned,
                todos: TodoStore.shared.todos,
                isMuted: model.isMuted,
                keepEmpty: keepEmpty
            )
        }()

        // What the ⋯ menu's actions act on, kept current without making the open menu a function of the list. Split by
        // machine, Collapse All still folds the spaces and repositories, not the machines: every one of them a line, the overview.
        let sectionsForMenu: [String] = {
            if grouping == .todo, let groups = resolvedTodoGroups {
                return groups.filter { !$0.sessions.isEmpty }.map(\.key)
            }
            if grouping == .direction, let layout = resolvedDirectionLayout { return layout.foldIDs }
            return projection.menuSections
        }()
        // The ⋯ menu's and the rows' actions are made in functions of their own (#25592): unoptimized, each closure made
        // here held a copy of this view on the stack, and the body's frame took the page past its budget.
        let _ = updateMenuActions(sections: sectionsForMenu)
        let _ = updateRowActions()

        #if os(iOS)
        let _ = bindAgentMenuActions()
        #endif

        // The list and the chain below are erased in a few places (#6735). Unoptimized, a function reserves a stack slot on
        // entry for every opaque intermediate of a modifier chain, each holding everything before it: ~45 modifiers
        // over the List made `observedAgentList` reserve 422 KB, and a Debug build on an iPhone (a 1 MB main-thread
        // stack, the simulator's is 8 MB) overflowed on every launch into Agents. An erased type is the same on every
        // update, so the list keeps its identity and state. `MainPagesStackTests` measures the page.
        observedAgentList(
            AnyView(agentList(base: base, filtered: filtered, unpinned: unpinned, liveUnpinned: liveUnpinned,
                              todoGroups: resolvedTodoGroups, directionLayout: resolvedDirectionLayout,
                              pinnedAgents: pinnedAgents, needsYou: needsYou, unreadShown: unreadShown,
                              agentIntroducedUnreadCount: projection.agentIntroducedUnreadCount,
                              hiddenAgentIntroducedUnreadCount: projection.hiddenAgentIntroducedUnreadCount,
                              active: active, quiet: quiet,
                              tree: tree, byHost: byHost, hasSearchResults: projection.hasSearchResults,
                              holdsSeen: !projection.heldSeen.isEmpty)),
            base: base, interactions: interactions, quiet: quiet, matching: matching, needsSeen: projection.needsSeen)
            .codexTakeoverDialogs(coordinator: takeoverCoordinator) { adopted in
                model.adopt(adopted)
                openFromList(adopted.key)
            }
    }

    @inline(never) func updateMenuActions(sections: [String]) {
        menuActions.update(sections: sections,
                           foldAll: {
                               if showingHighlights {
                                   var next = highlightsFolded
                                   for group in highlights.displayedGroups where group.kind != .needsYou {
                                       next[group.id] = true
                                   }
                                   highlightsFolded = next
                               } else {
                                   setFolded(folding($0, true, in: folded)); expandedQuiet = []
                               }
                           },
                           unfoldAll: {
                               if showingHighlights {
                                   var next = highlightsFolded
                                   for group in highlights.displayedGroups where group.kind != .needsYou {
                                       next[group.id] = false
                                   }
                                   highlightsFolded = next
                               } else {
                                   setFolded(Set(Self.foldedByDefault.union(Self.foldedByChoice).map { "!" + $0 }))
                               }
                           },
                           onMachines: { openFromList(MachineListRoute(section: .computers)) },
                           onHomeTerminal: { openFromList(HomeTerminalRoute()) },
                           onTerminals: { openFromList(TerminalsRoute()) },
                           onArchived: { openFromList(ArchivedAgentsRoute()) },
                           showingHidden: showHiddenDirectories,
                           toggleHidden: { showHiddenDirectories.toggle() },
                           onFind: { directorySearchRequested = true },
                           onNew: { showNew = true },
                           onFilter: { choose($0, base) })
    }

    @inline(never) func updateRowActions() {
        rowActions.update(rename: { renamingSession = $0 }, close: { closingSession = $0 }, linkTodo: { linkingSession = $0 },
                          delete: { deletingSession = $0 }, takeover: { session in
                              Task {
                                  if let adopted = await takeoverCoordinator.takeOver(session, model: model) {
                                      model.adopt(adopted)
                                      openFromList(adopted.key)
                                  }
                              }
                          }, continueInNewSession: { session in
                              Task {
                                  if let adopted = await takeoverCoordinator.continueInNewSession(session, model: model) {
                                      model.adopt(adopted)
                                      openFromList(adopted.key)
                                  }
                              }
                          })
    }

    #if os(iOS)
    func bindAgentMenuActions() {
        rowActions.navigate = { current, destination in
            switch destination {
            case .space:
                if let space = current.spaceKey { openFromList(SpaceRoute(id: space)) }
            default:
                AgentMenuRouting.shared.open(destination, at: current.key)
                openFromList(current.key)
            }
        }
        rowActions.openTodo = { session in
            if let id = session.todo?.id { openFromList(TodoDetailRoute(id: id)) }
        }
    }
    #endif

    // Nominal View boundaries keep the same List/modifier tree while preventing
    // Swift from merging every grouping mode and section into one giant generic type.
    func agentList(base: [Session], filtered: [Session], unpinned: [Session], liveUnpinned: [Session],
                   todoGroups: [TodoAgentGroup]?, directionLayout: DirectionAgentSections?,
                   pinnedAgents: [Session], needsYou: [AgentsNeedsYou.Row], unreadShown: [SessionKey],
                   agentIntroducedUnreadCount: Int, hiddenAgentIntroducedUnreadCount: Int,
                   active: [SpaceGroup], quiet: [SpaceGroup],
                   tree: [RepoTree.Host], byHost: Bool, hasSearchResults: Bool, holdsSeen: Bool) -> some View {
        let host = AgentsListBox(self)
        return List {
            AgentsListTopSectionsView(host: host, base: base)
            if showingHighlights {
                AgentsHighlightsListView(host: host, base: base)
            } else {
                // By Status draws it after its Error section, in the phases' order (#19617); every other grouping first.
                if grouping != .state { AgentsNeedsYouSectionView(host: host, needsYou: needsYou) }

                AgentsListUnreadSectionsView(
                    host: host,
                    unreadShown: unreadShown,
                    agentIntroducedUnreadCount: agentIntroducedUnreadCount,
                    hiddenAgentIntroducedUnreadCount: hiddenAgentIntroducedUnreadCount
                )

                if !pinnedAgents.isEmpty {
                    AgentsPinnedSectionView(host: host, pinnedAgents: pinnedAgents)
                }

                #if os(iOS)
                // The shell's way to the personal agents (#140): a group of its own above the computers' (#16769), only
                // over the whole list (not a quick filter's or a search's results, which it is not one of).
                if shell != nil, showsPersonalEntry, quick == .all, query.isEmpty {
                    AgentsPersonalEntrySectionView(host: host)
                }
                #endif

                if grouping == .recent {
                    AgentsByRecentListView(host: host, unpinned: unpinned)
                } else if grouping == .todo {
                    AgentsByTodoListView(host: host, liveUnpinned: liveUnpinned, todoGroups: todoGroups)
                } else if grouping == .direction {
                    AgentsByDirectionListView(host: host, liveUnpinned: liveUnpinned, directionLayout: directionLayout, todoGroups: todoGroups)
                } else if grouping == .state {
                    AgentsByStateListView(host: host, liveUnpinned: liveUnpinned, needsYou: needsYou)
                } else if grouping == .machine {
                    AgentsByMachineListView(host: host, liveUnpinned: liveUnpinned)
                } else if grouping == .app {
                    AgentsByAppListView(host: host, unpinned: unpinned) // offline ones too, as the apps' sidebars list them
                } else if grouping == .repo {
                    AgentsByRepoListView(host: host, tree: tree, byHost: byHost)
                } else {
                    AgentsBySpaceListView(host: host, active: active, quiet: quiet, byHost: byHost)
                }

                AgentsListFooterSectionsView(host: host, base: base, filtered: filtered, hasSearchResults: hasSearchResults)
            }
        }
        #if os(iOS)
        // The one sidebar's column (#18438): what runs on down to its foot (the Needs You jump, the usage, New Chat) fades
        // out into the column's color instead of stopping flush against it, where the jump read as laid over the rows.
        // Here under the notice below, which floats at the list's foot over it; the fog's room at the list's end lets
        // the last row scroll clear of it. Elsewhere the list's own margin, as before.
        .overlay(alignment: .bottom) { if unified != nil { ListEdgeFog(edge: .bottom, color: UnifiedSidebar.columnColor) } }
        .contentMargins(.bottom, unified != nil ? ListEdgeFog.height : nil, for: .scrollContent)
        .contentMargins(.horizontal, sidebarRows?.alignedColumn == true ? Theme.Space.flush : nil, for: .scrollContent)
        // The changed default said once (#12514, PRINCIPLES 1), when a read row first stays, with the way to change it
        // back: floating at the list's foot, not in the list, so no row moves when it comes or goes. A section at the
        // list's top, put in while the chat was open over it, moved the rows ~570 pt on the way back.
        .floatingFooter(over: listPage, shown: holdsSeen && !seenRowsNoticed && model.seenRows == .stay && query.isEmpty) {
            seenRowsNotice
                .padding(.horizontal, Theme.Space.page)
                .padding(.bottom, Theme.Space.sm)
        }
        #endif
    }

    func styledAgentList<Content: View>(_ list: Content, base: [Session], interactions: [Interaction]) -> some View {
        list
        .modifier(AgentsListStyle(capsules: floating || sidebarRows?.alignedColumn == true, room: ownsTop && shell != nil && railEdge == nil && !compactTop, ownsTop: ownsTop))
        // Between the two layouts, slid with the field (`AgentsHeader.compact`); the page's color behind it.
        .modifier(ListShift(progress: ownsTop && header.up ? 1 : 0, compact: ownsTop && header.compact,
                            shift: AgentsHeader.shift(shell: shell != nil)) { [header] in
            // Up: laid out for searching, where it is drawn already.
            if header.rising, searching { header.setCompact(true) }
        })
        // Keep the phone's first row close to the bar: the grouped list's default first-section margin otherwise. The
        // room between the search field and the filters is the row's own (`AgentsHeader.filtersMargin`). The split's
        // sidebar keeps its native content margins.
        .contentMargins(.top, widthClass == .regular ? nil : 0, for: .scrollContent)
        #if os(iOS)
        // Every row a finger taps is at least its height, in every grouping and display (#3753).
        .environment(\.defaultMinListRowHeight, Theme.Size.tapTarget)
        #else
        .environment(\.defaultMinListRowHeight, grouping == .repo ? Theme.Size.wellXS : compact ? 30 : 44)
        #endif
        .environment(\.compactList, compact)
        #if DEBUG || PERF_SIGNPOST
        .overlay { if ScreenProbe.enabled { AgentsListProbe(feed: feed, sessions: base, asks: interactions, page: shell == nil ? nil : "agents") } }
        #endif
        .listSectionSpacing(repoTree ? .custom(Theme.Space.m) : compact ? .compact : .default)
        .modifier(AgentsListPage(capsules: floating, workspaceSidebar: grouping == .repo && !repoTree,
                                 column: unified == nil ? nil : UnifiedSidebar.columnColor))
        // In the split's sidebar column (iPhone Duo open) the bar sits above the list; on a phone it is the list's
        // first row (above).
        .modifier(TopBar(abovePage: widthClass == .regular && unified == nil) {
            filterBar(base)
            if showsHerdrNotices { herdrNoticesAbove } // beside the split: over the list, not its first section
        })
        .navigationTitle("Agents")
        // No title over the list (the tab says it); the name stays for the back button. The principal item (ChatsView)
        // takes the title's place: empty while all is well, Connecting… and the like while the hub is out of reach
        // (toolbar(removing: .title) would hide that too).
        .navigationBarTitleDisplayMode(.inline)
        .modifier(AgentsTop(ownsTop: ownsTop, searchClose: searchClose,
                            retainsQuery: AgentsSearchVisibility.retained(query: query)))
        #if (DEBUG || PERF_SIGNPOST) && (os(iOS) || os(visionOS))
        .background { if ScreenProbe.enabled { AgentsScrollProbe(page: shell == nil ? nil : "agents") } }
        #endif
        // Beside the split and on the Mac: the system's search (a phone has its own, `AgentsHeader`). The filter bar is
        // not pinned in the safe area under a folding field: pinned, it stayed under the folded field (TestFlight 35,
        // ~120 pt of blurred list). On the list itself, before the alerts, as it always was.
        .modifier(AgentsSystemSearch(enabled: !ownsTop && unified == nil && showsDirectorySearch, query: $query, searching: $searching))
    }

    func observedAgentList<Content: View>(_ content: Content, base: [Session], interactions: [Interaction],
                                          quiet: [SpaceGroup], matching: Set<SessionKey>,
                                          needsSeen: [SessionKey: AgentListOrder.Held]) -> some View {
        // What this visit showed as Unread or Just finished: each keeps that place once seen, here or elsewhere (#12514);
        // noted again when rows that are read stay is chosen once more (the list's rows have not changed since).
        let noted: [SessionKey: AgentListOrder.Held] = model.seenRows == .stay ? needsSeen : [:]
        let decorated = styledAgentList(content, base: base, interactions: interactions)
            // A pull is a refresh: the rows read during the visit go where their state puts them (#12514).
            .refreshable {
                releaseSeenRows()
                if showingHighlights { await highlights.refresh(force: true) }
                if let refreshPersonalEntry { await refreshPersonalEntry() }
                await model.sessionLists.reload()
                await model.refresh()
            }
            // Both stop while the list is out of sight; `AgentsCoverWatch` reads that and carries them.
            .background {
                AgentsCoverWatch(pushedOver: pushedOver, herdr: herdr, herdrKey: HerdrWatch.key(machines),
                                 catalog: workspaceCatalog, catalogEnabled: grouping == .repo,
                                 covered: { [feed, highlights] covered in
                                     feed.hold.set(.outOfSight, covered)
                                     highlights.setHeld(covered)
                                 },
                                 chatShown: { openedWorkspace = nil })
                if showingHighlights {
                    AgentHighlightsWatcher(store: highlights)
                } else if model.agentsHighlightsEnabled {
                    AgentHighlightsScopeResetWatch(store: highlights)
                }
            }
            #if DEBUG
            // `-openQuietSpaces YES` (with `-tab dev`): every quiet space opened, for screenshots (`-dev.folded` folds spaces).
            .task(id: quiet.map(\.id)) { if UserDefaults.standard.bool(forKey: "openQuietSpaces") { expandedQuiet.formUnion(quiet.map(\.id)) } }
            #endif
            .modifier(AgentsListSheetsCoordinator(
                workspaceCatalog: workspaceCatalog,
                renamingSpace: $renamingSpace,
                renamingSession: $renamingSession,
                renamingWorktree: $renamingWorktree,
                deletingWorktree: $deletingWorktree,
                closingSession: $closingSession,
                deletingSession: $deletingSession,
                creatingChild: $creatingChild,
                createdWorktree: $createdWorktree,
                startingWorktree: $startingWorktree,
                startingProject: $startingProject,
                linkingSession: $linkingSession,
                linkingSpace: $linkingSpace,
                answering: $answering,
                selectEmptyWorktree: selectEmptyWorktree,
                openFromList: { openFromList($0) }
            ))
            .modifier(AgentsListObservationCoordinator(
                listQuery: listQuery,
                selectedHub: selectedHub,
                hubFilter: hubFilter,
                matching: matching,
                noted: noted,
                quick: quick,
                grouping: grouping,
                queryEmpty: query.isEmpty,
                searching: searching,
                query: query,
                showHiddenAgentIntroduced: showHiddenAgentIntroduced,
                directorySearchChoice: directorySearchChoice,
                directoryFiltersChoice: directoryFiltersChoice,
                feed: feed,
                highlights: highlights,
                paginationArmed: $paginationArmed,
                kept: $kept,
                machineFilter: $machineFilter,
                queryText: $query,
                isSearching: $searching,
                directorySearchRequested: $directorySearchRequested,
                storedHighlightsSelected: $storedHighlightsSelected,
                chooseAll: { choose(.all, base) },
                releaseSeenRows: releaseSeenRows
            ))
            .onAppear {
                #if DEBUG && os(iOS)
                sortShadow.enable()
                #endif
                feed.follow(model)
                // The list rests with the field folded, a band down from its top: that is still the top (`atTop`); counted
                // as read down, a change at launch kept a row and threw the list ~350 pt down (SearchOpenTests).
                if ownsTop { Self.keepReader(feed.reader, top: Theme.Size.searchBand) { [weak header] in header?.listScrollView } }
                else { Self.keepReader(feed.reader) { [weak searchClose] in searchClose?.listScrollView } }
            }
            .onScrollPhaseChange { _, phase in
                #if (os(iOS) || os(visionOS)) && (DEBUG || PERF_SIGNPOST)
                PerfScroll.mark("Agents list \(phase)")
                #endif
                if phase != .idle { feed.reader.cancel(); paginationArmed = true }
                if ownsTop, phase == .idle { header.settle() }
                feed.hold.set(.scrolling, phase != .idle)
                if showingHighlights { highlights.setHeld(phase != .idle) }
            }
            // Another section in front (the page stays in the window behind it, `MacPageStack`).
            .background { PageFrontWatcher { front in feed.hold.set(.behind, !front) } }
        // The row being read, brought back when a change took it off screen (`ReaderAnchor.reveal`).
        return ScrollViewReader { proxy in
            decorated.onAppear {
                feed.reader.reveal = { id, at in proxy.scrollTo(id, anchor: UnitPoint(x: 0.5, y: at)) }
                // The Sidebar layout's jumps (#6332): to the Agents' Needs You section, and to the Agents' heading.
                unified?.scrollToNeeds = { withAnimation(Theme.Motion.layout) { proxy.scrollTo(UnifiedSidebar.needsAnchor, anchor: .top) } }
                unified?.scrollToAgents = { withAnimation(Theme.Motion.layout) { proxy.scrollTo(UnifiedSidebar.agentsAnchor, anchor: .top) } }
            }
        }
        .environment(feed) // a quiet space's line reads its agents' times from the rows (`SpaceGroup.updatedAt(_:)`)
        .environment(\.openUnreadSide, sideOpener.set { parent, side in openUnreadSide(parent: parent, side: side) })
    }

    @ViewBuilder func filterBar(_ base: [Session]) -> some View {
        if unifiedShowsDirectorySearch {
            SearchCapsuleField(
                prompt: String(localized: "Search Agents"),
                text: $query,
                surface: .chip(height: Theme.Size.wellL),
                font: Theme.Font.secondary,
                iconFont: Theme.Font.secondaryMedium
            )
            .padding(.horizontal, Theme.Space.page)
        }
        if showsDirectoryFilters {
            QuickFilterBar(selection: quick, counts: model.sessionLists.paged ? [:] : filterCounts,
                           countsUnknown: model.sessionLists.paged, pageAligned: ownsTop,
                           highlightsOffered: highlightsOffered, highlightsSelected: showingHighlights,
                           choose: { choose($0, self.base) }, chooseHighlights: { chooseHighlights() }).equatable()
                .searchTraceMark("filter")
        }
        AgentsListMenu(actions: menuActions, pinnedControls: true)
    }

    /// The states' counts, with Needs You counting the section's rows (`AgentsNeedsYou`): sessions, as the badge does.
    var filterCounts: [AgentFilter: Int] {
        var counts = lookup.projection?.filterCounts ?? [:]
        if let n = lookup.needsYou { counts[.needsYou] = n }
        return counts
    }

    /// The machine the list is narrowed to, in the shell: its menu sits behind the selected Agents switch and says
    /// nothing while closed, so a machine chosen once hid every other computer's agents with no trace (#1659). A tap
    /// shows every machine again.
    @ViewBuilder var machineFilterChip: some View {
        if shell != nil, !machineFilter.isEmpty, let chosen = model.machineChoices.first(where: { $0.id == machineFilter }) {
            agentsMachineFilterChipTrigger {
                Chip(text: String(localized: "Only \(chosen.name)"), symbol: Theme.Icon.clear, look: .tint(Theme.accent))
            }
            .padding(.horizontal, Theme.Space.page)
            .padding(.bottom, Theme.Space.sm)
            .accessibilityIdentifier("agents.machineFilter")
            .accessibilityLabel("Only \(chosen.name)")
            .accessibilityHint("Shows all machines")
        }
    }

    /// A quick filter chosen (again): it starts from what matches now, without the rows read during the visit (#12514).
    func choose(_ f: AgentFilter, _ base: [Session]) {
        Haptics.tap()
        storedHighlightsSelected = false
        quick = f
        if f != .unread { showHiddenAgentIntroduced = false }
        kept = keptSessions(for: f, in: base)
        releaseSeenRows()
    }

    /// Manually switches into the experimental Agents Highlights tab and remembers the choice (#18803, #18885).
    func chooseHighlights() {
        Haptics.tap()
        storedHighlightsSelected = true
        releaseSeenRows()
    }

    func exitHighlights() {
        Haptics.tap()
        storedHighlightsSelected = false
    }

    func resolveHighlightLive(_ key: SessionKey) -> Session? {
        lookup.sessions[key] ?? model.session(key)
    }

    /// Server-ranked three-tier Highlights view (`needs_you`, `focused`, `recent_quiet`, #18803, #18885).
    @ViewBuilder func highlightsContent(base: [Session]) -> some View {
        let hubGroup = model.hub?.group ?? ""
        let live: (SessionKey) -> Session? = { resolveHighlightLive($0) }
        let groups = AgentsHighlights.filterGroups(highlights.displayedGroups, query: query, hubGroup: hubGroup,
                                                   excluding: lookup.projection?.omittedBotHomeKeys ?? [], live: live)
        let now = highlights.renderedAt ?? highlights.data?.generatedAt ?? Date()
        let showOffline = (model.connection.shown != .online || highlights.error != nil) && highlights.data != nil

        if showOffline {
            Section {
                AgentHighlightsOfflineRow()
                    .listRowInsets(EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.page, bottom: Theme.Space.xs, trailing: Theme.Space.page))
                    .listRowBackground(Color.clear)
                    .listRowSeparator(.hidden)
            }
        }

        if highlights.data == nil && (highlights.loading || highlights.error == nil) {
            Section {
                AgentHighlightsLoadingRow()
            }
            .listRowBackground(floating ? Color.clear : nil)
        } else if !highlights.loading && highlights.data == nil, let err = highlights.error {
            Section {
                AgentHighlightsErrorView(message: err, onRetry: { Task { await highlights.refresh(force: true) } }, onViewAll: exitHighlights)
            }
            .listRowBackground(Color.clear)
            .listRowSeparator(floating ? .hidden : .automatic)
        } else if highlights.data != nil, query.isEmpty, groups.isEmpty {
            if base.isEmpty && query.isEmpty {
                if machineFilter.isEmpty, machines.isEmpty, model.canAddComputer {
                    Section {
                        EmptyStateView(symbol: Theme.Icon.machines, title: Self.emptyNoComputerTitle, message: Self.emptyNoComputerMessage,
                                       action: (String(localized: "Add Computer"), { model.openAddComputer() }))
                    }
                    .listRowBackground(Color.clear)
                    .listRowSeparator(floating ? .hidden : .automatic)
                } else {
                    Section {
                        EmptyStateView(symbol: Theme.Icon.agents,
                                       title: machineFilter.isEmpty ? String(localized: "Start Your First Session") : String(localized: "No Sessions on This Machine"),
                                       message: Self.emptyMessage,
                                       action: (String(localized: "New Session [Chats View 58e21b]"), { showNew = true }))
                    }
                    .listRowBackground(Color.clear)
                    .listRowSeparator(floating ? .hidden : .automatic)
                }
            } else {
                Section {
                    AgentHighlightsEmptyView(onViewAll: exitHighlights)
                }
                .listRowBackground(Color.clear)
                .listRowSeparator(floating ? .hidden : .automatic)
            }
        } else if !query.isEmpty && groups.isEmpty {
            Section {
                EmptyStateView(symbol: Theme.Icon.search, title: String(localized: "No Results for “\(query)”"),
                               message: String(localized: "You can search space, tab and session titles and content. Try another word."))
            }
            .listRowBackground(Color.clear)
        } else {
            ForEach(groups) { group in
                highlightsGroupSection(group, hubGroup: hubGroup, now: now)
            }
        }
    }

    @ViewBuilder func highlightsGroupSection(_ group: AgentsHighlights.Group, hubGroup: String, now: Date) -> some View {
        let title = AgentsHighlights.groupTitle(group)
        let count = AgentsHighlights.headerCount(for: group, hubGroup: hubGroup, live: { resolveHighlightLive($0) })
        let searchingNow = !query.isEmpty
        let folded = AgentsHighlights.isFolded(group, overrides: highlightsFolded, searching: searchingNow)
        let preview = AgentsHighlights.visibleItems(in: group, expandedFocused: highlightsFocusedExpanded, searching: searchingNow)
        let canCap = group.kind == .focused && !searchingNow && group.items.count > AgentsHighlights.focusedPreviewLimit

        if group.kind == .needsYou {
            listSection {
                ForEach(group.items) { item in
                    highlightItemRow(item, hubGroup: hubGroup, inStateSection: true, now: now)
                }
            } header: {
                SectionHeader(title: title, count: count, tone: StatusPalette.needsYou)
                    .accessibilityIdentifier("agents.highlights.section.needs_you")
            }
        } else {
            let topPadding = floating ? Theme.Space.l : Theme.Space.s
            let bottomPadding = floating ? Theme.Space.xs : Theme.Space.s
            listSection(foldable: true) {
                if !folded {
                    ForEach(preview.items) { item in
                        highlightItemRow(item, hubGroup: hubGroup, inStateSection: false, now: now)
                    }
                    if canCap {
                        AgentHighlightsShowMoreRow(expanded: highlightsFocusedExpanded, hiddenCount: preview.hiddenCount,
                                                   total: preview.items.count + preview.hiddenCount,
                                                   compact: compact, floating: floating) {
                            withAnimation(Theme.Motion.standard) { highlightsFocusedExpanded.toggle() }
                        }
                        .listRowInsets(rowInsets(level: 0))
                        .listRowBackground(floating ? AgentRowBackground.clear : nil)
                        .listRowSeparator(floating ? .hidden : .automatic)
                    }
                }
            } header: {
                agentsHighlightsFoldTrigger(title: title, groupID: group.id, folded: folded, count: count,
                                            topPadding: topPadding, bottomPadding: bottomPadding) {
                    SectionHeader(title: title, count: count, tone: StatusPalette.idle)
                }
                .accessibilityIdentifier("agents.highlights.section." + group.kind.rawValue)
            }
            .listSectionSpacing(folded ? .custom(0) : .default)
        }
    }

    @ViewBuilder func highlightItemRow(_ item: AgentsHighlights.Item, hubGroup: String, inStateSection: Bool, now: Date) -> some View {
        let resolved = AgentsHighlights.resolveSession(for: item, hubGroup: hubGroup, live: { resolveHighlightLive($0) })
        let reason = AgentsHighlights.formatReason(item, now: now)
        slotRow(resolved, context: true, inStateSection: inStateSection,
                highlightReason: reason.isEmpty ? nil : reason,
                highlightPinned: item.pinned,
                hideTodoTag: item.reasonCode == .todo,
                forHighlights: true)
    }

    /// The list starts again (#12514): the rows read during the visit go where their state puts them, and the ones it
    /// shows unseen now are this visit's (the projection the body last published).
    func releaseSeenRows() {
        model.releaseAllSeen(keeping: lookup.projection?.needsSeen ?? [:])
    }

    #if os(iOS)
    /// Says once that a read row now stays where it was (#12514), with the way to the setting; closed for good with ✕.
    var seenRowsNotice: some View {
        NoticeBanner(text: SeenRows.notice, tone: .neutral, dismiss: {
            withAnimation(Theme.Motion.standard) { seenRowsNoticed = true }
        }) {
            agentsSeenRowsSettingsTrigger {
                Text(String(localized: "Change in Settings"))
                    .tapTargetHeight()
                    .contentShape(.rect)
            }
            .accessibilityIdentifier("agents.seenNotice.settings")
        }
        .accessibilityIdentifier("agents.seenNotice")
    }

    /// The color behind the list (`AgentsListPage`), which what floats over its foot is washed back to.
    var listPage: Color {
        if unified != nil { return UnifiedSidebar.columnColor }
        return grouping == .repo && !repoTree ? Theme.WorkspaceSidebar.background : Theme.groupedPage
    }
    #endif

    /// One row of the Needs You section (`AgentsNeedsYou.Row`): a session's only card as it always was; several cards of
    /// one session under its name, each answering itself; a session waiting in its terminal, a row that opens it.
    @ViewBuilder func needsYouRow(_ row: AgentsNeedsYou.Row) -> some View {
        if row.cards.count == 1, let ix = row.cards.first {
            cardRow(ix)
        } else if let first = row.cards.first {
            if compact {
                agentNavigationLink(first.sessionKey) {
                    CompactInteractionRow(interaction: first, machine: machine(first.machineRef)?.title, more: row.cards.count - 1)
                }
                .listRowInsets(CompactList.rowInsets)
                .accessibilityIdentifier("agents.interaction")
            } else if floating {
                VStack(alignment: .leading, spacing: 0) { stackedCards(row.cards, dividers: true) }
                    .card()
                    .listRowInsets(Self.capsuleInsets)
                    .listRowBackground(Color.clear)
                    .listRowSeparator(.hidden)
            } else {
                VStack(alignment: .leading, spacing: 0) { stackedCards(row.cards, dividers: false) }
                    .alignmentGuide(.listRowSeparatorLeading) { _ in 0 } // rows of different shapes: one line
            }
        } else {
            waitingRow(row)
        }
    }

    /// One pending card as its own row.
    @ViewBuilder func cardRow(_ ix: Interaction) -> some View {
        let titleOverride = interactionSessionTitleOverride(for: ix)
        if compact && ix.isSessionless {
            agentsSessionlessCardTrigger(ix) {
                CompactInteractionRow(interaction: ix, machine: machine(ix.machineRef)?.title)
                    .modifier(ButtonRowLabel(edges: CompactList.rowInsets))
            }
            .modifier(ButtonRowInsets(edges: CompactList.rowInsets))
            .accessibilityIdentifier("agents.interaction")
        } else if compact {
            // Compact List: one row like an agent's; the chat answers it.
            agentNavigationLink(ix.sessionKey) {
                CompactInteractionRow(interaction: ix, machine: machine(ix.machineRef)?.title, sessionTitleOverride: titleOverride)
            }
            .listRowInsets(CompactList.rowInsets)
            .accessibilityIdentifier("agents.interaction")
        } else if floating {
            // A card of its own on the page, as the agents' cards. The capsules: several groups of hubs,
            // the card says whose (one group: as it always was, no machine); State Cards: as the
            // grouped list's card says, the machine and the agent.
            let cardSession = session(ix.sessionKey)
            InteractionPreviewCard(interaction: ix, machine: capsules && !model.isMultiHub ? nil : machine(ix.machineRef)?.title,
                                   agentLabel: capsules ? "Claude" : cardSession?.agentLabel ?? "Claude",
                                   inCell: false, sessionTitleOverride: titleOverride,
                                   blocked: ix.answerBlock(session: cardSession)) { openCard(ix) }
                .listRowInsets(Self.capsuleInsets)
                .listRowBackground(Color.clear)
                .listRowSeparator(.hidden)
                .accessibilityIdentifier("agents.interaction")
        } else {
            let cardSession = session(ix.sessionKey)
            InteractionPreviewCard(interaction: ix, machine: machine(ix.machineRef)?.title,
                                   agentLabel: cardSession?.agentLabel ?? "Claude", inCell: true,
                                   sessionTitleOverride: titleOverride,
                                   blocked: ix.answerBlock(session: cardSession)) { openCard(ix) }
                .alignmentGuide(.listRowSeparatorLeading) { _ in 0 } // rows of different shapes: one line
                .accessibilityIdentifier("agents.interaction")
        }
    }

    /// A session's cards, oldest first, in one cell: its place over the first only. Inside a card of its own a line
    /// parts them; in the list's cell only room does, so the list's lines keep marking where a session ends.
    @ViewBuilder func stackedCards(_ cards: [Interaction], dividers: Bool) -> some View {
        ForEach(Array(cards.enumerated()), id: \.element.uid) { i, ix in
            if i > 0 && dividers { Divider().padding(.vertical, Theme.Space.s) }
            let cardSession = session(ix.sessionKey)
            InteractionPreviewCard(interaction: ix, machine: capsules && !model.isMultiHub ? nil : machine(ix.machineRef)?.title,
                                   agentLabel: capsules ? "Claude" : cardSession?.agentLabel ?? "Claude",
                                   inCell: true, showsPlace: i == 0,
                                   sessionTitleOverride: interactionSessionTitleOverride(for: ix),
                                   blocked: ix.answerBlock(session: cardSession)) { openCard(ix) }
                .padding(.top, i > 0 && !dividers ? Theme.Space.m : 0)
                .accessibilityIdentifier("agents.interaction")
        }
    }

    func interactionSessionTitleOverride(for ix: Interaction) -> String? {
        guard !ix.isSessionless, let s = session(ix.sessionKey) else { return nil }
        return s.displayTabName(preferTab: model.prefersHerdrTabName(for: s))
    }

    /// A session that waits in its terminal, no card read: a row that opens it.
    @ViewBuilder func waitingRow(_ row: AgentsNeedsYou.Row) -> some View {
        let s = session(row.key)
        let place = s.flatMap { machine($0.machineRef)?.title }
        let preferTab = s.map { model.prefersHerdrTabName(for: $0) } ?? model.prefersHerdrTabName(for: row.key.group)
        if compact {
            agentNavigationLink(row.key) {
                CompactWaitingRow(session: s, machine: place, since: row.since, preferHerdrTabName: preferTab)
            }
            .listRowInsets(CompactList.rowInsets)
            .accessibilityIdentifier("agents.waiting")
        } else if floating {
            NeedsYouWaitingCard(session: s, machine: capsules && !model.isMultiHub ? nil : place, inCell: false, preferHerdrTabName: preferTab) { openFromList(row.key) }
                .listRowInsets(Self.capsuleInsets)
                .listRowBackground(Color.clear)
                .listRowSeparator(.hidden)
                .accessibilityIdentifier("agents.waiting")
        } else {
            NeedsYouWaitingCard(session: s, machine: place, preferHerdrTabName: preferTab) { openFromList(row.key) }
                .alignmentGuide(.listRowSeparatorLeading) { _ in 0 }
                .accessibilityIdentifier("agents.waiting")
        }
    }

    /// A card's chat, where it is answered; a card on no session opens by itself (#4059).
    func openCard(_ ix: Interaction) {
        if ix.isSessionless { answering = ix } else { openFromList(ix.sessionKey) }
    }

    /// Something the list opens: in the split it replaces the detail column; in one stack the list is at the root, so
    /// this is the same as pushing it.
    func openFromList(_ value: some Hashable) {
        openedWorkspace = nil
        #if os(iOS)
        if let unified {
            // The page beside the one sidebar (#8359, #8603): its root replaced, not pushed. A space at the root is index -1 (`openSpace`).
            spaceAt = (value as? SpaceRoute).map { [-1: $0.id] } ?? [:]
            unified.select(.page(AnyHashable(value)), path: $path)
            return
        }
        #endif
        spaceAt = (value as? SpaceRoute).map { [0: $0.id] } ?? [:]
        path = NavigationPath([value])
    }

    func selectEmptyWorktree(_ workspace: HostWorkspace) {
        spaceAt = [:]
        #if os(iOS)
        if let unified { unified.select(.conversation, path: $path) } else { path = NavigationPath() }
        #else
        path = NavigationPath()
        #endif
        openedWorkspace = workspace.key
        model.rememberAgentVisit(nil)
    }

    func openWorktree(_ worktree: RepoTree.Worktree) {
        if let first = WorkspaceNavigation.firstAgent(rendered: worktree.sessions, workspace: worktree.workspace,
                                                      inventory: model.sessionsNow, catalog: workspaceCatalog.workspaces,
                                                      ordered: { ordered($0) }) { openFromList(first) }
        else if let workspace = worktree.workspace { selectEmptyWorktree(workspace) }
    }

    func openWorktree(_ workspace: HostWorkspace) {
        if let first = WorkspaceNavigation.firstAgent(rendered: [], workspace: workspace, inventory: model.sessionsNow,
                                                      catalog: workspaceCatalog.workspaces, ordered: { ordered($0) }) { openFromList(first) }
        else { selectEmptyWorktree(workspace) }
    }

    #if os(iOS)
    /// The Sidebar layout's Agents heading (#6332), as the web sidebar's: the name, then the list's ⋯ (grouping, sort,
    /// display, fold all), Bots and New Session, which the Agents page has in its bar.
    var unifiedAgentsHeading: some View {
        HStack(spacing: Theme.Space.xs) {
            // The name in the Persona rows' heading box (`SidebarHeadingBox`, #10551): the row is as tall as Pages' and
            // Persona Chats', its buttons sit in it, and it stands as far below the row before it.
            HStack(spacing: Theme.Space.xs) {
                Text("Agents").font(Theme.Font.captionStrong).foregroundStyle(.secondary).lineLimit(1)
                Spacer(minLength: Theme.Space.s)
            }
            .modifier(SidebarHeadingBox())
            .accessibilityElement(children: .combine)
            .accessibilityAddTraits(.isHeader)
            .accessibilityIdentifier("sidebar-agents-heading")
            // In a view graph of its own: the list's updates replaced the open menu and scrolled it to its top (#10738).
            MenuIsland(content: SidebarAgentsListMenu(actions: menuActions))
            agentsUnifiedPersonalTrigger {
                ThemedIcon(Theme.Icon.personalAgents).font(Theme.Font.label).foregroundStyle(.secondary)
                    .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.wellXS)
                    .contentShape(.rect)
            }
            if showsUnifiedNewAgent {
                agentsUnifiedNewTrigger {
                    ThemedIcon(Theme.Icon.add).font(Theme.Font.label).foregroundStyle(.secondary)
                        .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.wellXS)
                        .contentShape(.rect)
                }
            }
        }
        // Where the Persona rows' headings start (their row's inset and their own), so the three headings line up.
        .padding(.leading, sidebarRows?.alignedColumn == true ? Theme.Space.l : Theme.Space.s + Theme.Space.m)
        .padding(.trailing, Theme.Space.s)
        .padding(.top, SidebarHeadingBox.above)
        // The Separate layout's Agents tab has no Pages heading for the head to place its face by (`rowsLeading`): it
        // takes the Persona tab's line (`linedUpWith`, #8596). Before the Persona tab is laid out this heading gives an
        // estimate, its row's start plus the Persona rows' extra inset on an iPad. Without either the face sat
        // `Theme.Space.xl` in, 4 pt left of the Persona tab's (#8359).
        .onGeometryChange(for: CGFloat.self) { $0.frame(in: .named(UnifiedSidebar.columnSpace)).minX } action: { x in
            guard sidebarRows == nil, let unified, x >= 0 else { return }
            unified.ui.placeRows(at: unified.linedUpWith?.ui.rowsLeading ?? x + Theme.Space.s)
        }
        .onChange(of: sidebarRows == nil ? unified?.linedUpWith?.ui.rowsLeading : nil, initial: true) { _, line in
            guard let line, let unified else { return }
            unified.ui.placeRows(at: line)
        }
        .id(UnifiedSidebar.agentsAnchor)
    }
    #endif

    /// `ReaderAnchor` on the list's own scroll view.
    /// `top`: how far down from the list's top it still counts as at the top.
    static func keepReader(_ reader: ReaderAnchor, top slack: CGFloat = 0, _ listView: @escaping () -> UIScrollView?) {
        reader.shown = {
            guard let list = listView(), list.window != nil else { return nil }
            let inset = list.adjustedContentInset
            let frame = list.convert(list.bounds, to: nil)
            let top = frame.minY + inset.top, bottom = frame.maxY - inset.bottom
            guard bottom > top else { return nil }
            return (top...bottom, list.contentOffset.y <= -inset.top + slack + 1)
        }
        reader.scroll = { dy in
            guard let list = listView() else { return }
            let inset = list.adjustedContentInset
            let lowest = -inset.top
            let highest = max(lowest, list.contentSize.height + inset.bottom - list.bounds.height)
            list.contentOffset.y = min(max(list.contentOffset.y + dy, lowest), highest)
        }
        reader.moving = {
            guard let list = listView() else { return false }
            return list.isTracking || list.isDragging || list.isDecelerating
        }
    }

    /// Opens a search result: the search closes first (open, it keeps the system navigation bar up over the chat), and
    /// the chat is pushed once it has folded away. The search's text and results stay for coming back.
    func openFromSearch(_ key: SessionKey) {
        if ownsTop {
            // The compact path binding closes the custom field before pushing (`AgentsHeader.closeSearchForPush`).
            // Nothing to wait for: our own field holds no navigation bar up. The text and results stay.
            path.append(key)
            return
        }
        searchedBeforePush = query
        searching = false
        searchClose.whenClosed { path.append(key) }
    }

    /// The row follows its own agent (`AgentsFeed.Row`): what only it shows changes it, not the list.
    @ViewBuilder func slotRowContent(_ s: Session, context: Bool, inStateSection: Bool, cardLast: Bool? = nil, showHost: Bool = false,
                                     pane: TabPanes.Role? = nil, open: Bool = false, highlightReason: String? = nil,
                                     highlightPinned: Bool = false, hideTodoTag: Bool = false, forHighlights: Bool = false) -> some View {
        if feed.following {
            FeedRow(row: feed.row(s), reader: feed.reader) { live, time in
                slotRowDrawn(live, time: time, context: context, inStateSection: inStateSection, cardLast: cardLast, showHost: showHost, pane: pane, open: open,
                             highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag, forHighlights: forHighlights)
            }
        } else {
            slotRowDrawn(s, time: nil, context: context, inStateSection: inStateSection, cardLast: cardLast, showHost: showHost, pane: pane, open: open,
                         highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag, forHighlights: forHighlights)
        }
    }

    /// Opens an unread folded side session in its parent's chat in one tap (#13524).
    func openUnreadSide(parent: SessionKey, side: SessionKey) {
        model.sideLanding = SideLanding(parent: parent, side: side)
        if searching {
            openFromSearch(parent)
        } else {
            openFromList(parent)
        }
    }

    /// Reads the unread-side summary for a row kept Unread by folded sides (#13524). Rows with no unread side return
    /// nil immediately without touching `model.sides(of:)`, keeping observation narrow (P5).
    func unreadSideSummary(for s: Session) -> SideFold.UnreadSummary? {
        guard s.state == .unread, !s.assistant, (s.children?.sidesUnread ?? 0) > 0 else { return nil }
        if let summary = model.sides(of: s.key).unreadSummary { return summary }
        return SideFold.unreadSummary(parent: s, ownState: model.session(s.key)?.state, sides: nil)
    }

    @ViewBuilder func slotRowDrawn(_ s: Session, time: AgentTime?, context: Bool, inStateSection: Bool, cardLast: Bool?, showHost: Bool = false,
                                   pane: TabPanes.Role? = nil, open: Bool = false, highlightReason: String? = nil,
                                   highlightPinned: Bool = false, hideTodoTag: Bool = false, forHighlights: Bool = false) -> some View {
        // herdr is where most agents run: only the others name their host, by its name ("Orca", never `orca`, #17056)
        let host = showHost ? s.hostKind.flatMap { $0 == "herdr" ? nil : MachineEngine.displayName($0) } : nil
        let sideUnread = unreadSideSummary(for: s)
        let preferTab = model.prefersHerdrTabName(for: s)
        let pendingTitle = model.pendingAgentTitle(s.key)
        if grouping == .repo && !repoTree && !forHighlights {
            // The Mac's and Apple Vision Pro's repository cards keep their rows. On iOS By Repository draws the same
            // rows as every other grouping (#3753).
            WorkspaceAgentRow(session: s, pendingTitle: pendingTitle, time: time, muted: model.isMuted(s), sideUnread: sideUnread, preferHerdrTabName: preferTab)
        } else if compact {
            CompactSlotRow(session: s, pendingTitle: pendingTitle, muted: model.isMuted(s), hideState: inStateSection, space: context ? (s.displaySpaceName ?? s.folderName) : nil, host: host, time: time, pane: pane, sideUnread: sideUnread, preferHerdrTabName: preferTab,
                           highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag)
                .equatable()
        } else {
            SlotRow(session: s, pendingTitle: pendingTitle, muted: model.isMuted(s), space: context ? (s.displaySpaceName ?? s.folderName) : nil,
                    machine: rowMachine(s, context: context, forHighlights: forHighlights), host: host,
                    hideState: inStateSection, surface: cardLast.map { .cardRow(last: $0) } ?? .capsule, time: time, pane: pane,
                    rowStyle: listRowStyle, dense: !ownsTop, sideUnread: sideUnread, preferHerdrTabName: preferTab,
                    highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag)
                .equatable()
        }
    }

    /// The machine a row with `context` names: not By Machine or for one machine picked. The row styles (#2530) name it
    /// only where the list mixes machines (one machine's agents say nothing new with it); BeautifulUI's capsules and the
    /// Mac's rows always did. The row's key takes it too: a row drawn before the list came to mix machines changes.
    func rowMachine(_ s: Session, context: Bool, forHighlights: Bool = false) -> String? {
        guard context else { return nil }
        if forHighlights {
            guard machineFilter.isEmpty else { return nil }
            if listRowStyle != nil, !StyleDispatch.usesBeautifulUI(), machines.count <= 1 { return nil }
            return machine(s.machineRef)?.title
        }
        guard grouping != .machine, machineFilter.isEmpty else { return nil }
        if listRowStyle != nil, !StyleDispatch.usesBeautifulUI(), lookup.projection?.byHost == false { return nil }
        return machine(s.machineRef)?.title
    }

    func rowInsets(level: Int) -> EdgeInsets? {
        if grouping == .repo && !repoTree { return WorkspaceList.rowInsets(level: level) }
        let level = repoTree ? 0 : level
        if compact { return CompactList.rowInsets(level: level) }
        if floating { return Self.capsuleInsets(level: level) }
        return nil
    }

    /// How far a row's content moves in under a working tree in the grouped list (its row keeps the list's insets, so
    /// its line starts where its text does).
    func nested(_ level: Int) -> CGFloat { grouping != .repo && !compact && !floating ? Theme.Space.l * CGFloat(level) : 0 }

    /// The rows' style (#2530), on iOS: the Mac and Apple Vision Pro keep their rows.
    var listRowStyle: AgentRowStyle? {
        #if os(iOS)
        rowStyle
        #else
        nil
        #endif
    }

    /// By Repository on iOS (#2531): a card per repository with its worktrees' lines, the agents in the display's rows
    /// (#3753); the Mac and Apple Vision Pro keep their sidebar cards.
    var repoTree: Bool {
        #if os(iOS)
        grouping == .repo
        #else
        false
        #endif
    }

    /// BeautifulUI's capsules: the agents as cards of their own on the page (no list card, line or system chevron), in
    /// that style's own components; not Compact List.
    var capsules: Bool { !compact && StyleDispatch.usesBeautifulUI() }

    /// The rows float on the page, each its own card: the capsules, or the State Cards row style (#2530), which takes
    /// their list (plain, on the page's color, every row on the page's edges, a section's title its first row) and
    /// draws the rest in its own (`floatingCards`).
    var floating: Bool { capsules || (!compact && listRowStyle == .cards) }
    /// State Cards outside the BeautifulUI style: the floating list without BeautifulUI's components.
    var floatingCards: Bool { floating && !capsules }

    /// A folded space's header, a plain row, where an open section's header sits: 20 is the system's inset for an
    /// inset-grouped section header on iOS (matching it, not a design value).
    static let foldedHeaderInsets: EdgeInsets? = EdgeInsets(top: 0, leading: 20, bottom: 0, trailing: 20)

    #if os(iOS)
    static let hostHeadingInsets = EdgeInsets(top: Theme.Space.flush, leading: Theme.Space.page, bottom: Theme.Space.xs, trailing: Theme.Space.page)
    #else
    static let hostHeadingInsets = EdgeInsets(top: Theme.Space.l, leading: Theme.Space.page, bottom: Theme.Space.xs, trailing: Theme.Space.page)
    #endif

    /// How far the Sidebar layout's selected shade reaches past an Agent row's content, into the row's insets (#11032).
    static let selectedOutset = EdgeInsets(top: -Theme.Space.xs, leading: -Theme.Space.s,
                                           bottom: -Theme.Space.xs, trailing: -Theme.Space.s)
    /// A capsule's room: the page's edges, a little air above and below.
    static let capsuleInsets = EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.page, bottom: Theme.Space.xs, trailing: Theme.Space.page)
    /// A capsule `level` levels in, under a working tree's row or a tab's starter: a level is as far in as a quiet space's
    /// opened card sets its agents.
    static func capsuleInsets(level: Int) -> EdgeInsets {
        EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.page + Theme.Space.l * CGFloat(level), bottom: Theme.Space.xs, trailing: Theme.Space.page)
    }
    /// A tab's or a working tree's row among the capsules: a line of text on the page over its agents' capsules.
    static func tabCapsuleInsets(level: Int) -> EdgeInsets {
        EdgeInsets(top: Theme.Space.s, leading: Theme.Space.page + Theme.Space.l * CGFloat(level), bottom: Theme.Space.xxs, trailing: Theme.Space.page)
    }
    /// A section. The capsules are a plain list (every row sets its own edges, all on `Theme.Space.page`): its title is
    /// its first row on the page's edge (a plain list's headers stick to the top, and a grouped list pads its first
    /// section about 35 pt). Elsewhere the grouped list's header. When `foldable`, the header's button owns the vertical
    /// room so a tap near either edge hits it (#3753, #13575).
    @ViewBuilder func listSection<Content: View, Header: View>(foldable: Bool = false,
                                                               @ViewBuilder content: () -> Content,
                                                               @ViewBuilder header: () -> Header) -> some View {
        if floating {
            Section {
                header()
                    .font(Theme.Font.sectionHeader)
                    .foregroundStyle(.secondary)
                    .textCase(nil)
                    .listRowInsets(EdgeInsets(top: foldable ? Theme.Space.flush : Theme.Space.l, leading: Theme.Space.page,
                                              bottom: foldable ? Theme.Space.flush : Theme.Space.xs, trailing: Theme.Space.page))
                    .listRowBackground(Color.clear)
                    .listRowSeparator(.hidden)
                content()
            }
        } else {
            Section { content() } header: {
                if foldable {
                    header()
                        .modifier(ButtonRowInsets(edges: Self.foldedHeaderInsets))
                } else {
                    header()
                }
            }
        }
    }

    /// `context`: also name the space (and machine) — when the list is not grouped by space.
    /// `cardLast`: a row of a quiet space's card (`quietSpaceCard`), and whether it ends the card.
    /// `depth`: levels in, under a working tree's row (By Repository).
    /// `pane`, `branch`: an agent of a tab with several, and one hanging off its starter (a level further in).
    /// An agent's row, and its Subtasks under it (`CodexTasks`: a Codex chat's subagents, the agents a runtime's agent
    /// created), as the Codex App and Android show them: the list's rows and counts are the others'
    /// (`AgentListProjection.tasks`). In a quiet space's card the subtasks end the card, not the agent.
    @ViewBuilder func slotRow(_ s: Session, context: Bool = false, inStateSection: Bool = false, cardLast: Bool? = nil,
                              showHost: Bool = false, depth: Int = 0, pane: TabPanes.Role? = nil, branch: Bool = false,
                              highlightReason: String? = nil, highlightPinned: Bool = false, hideTodoTag: Bool = false,
                              forHighlights: Bool = false, pinnedOrder: [SessionKey]? = nil) -> some View {
        let tasks = forHighlights ? [] : (lookup.projection?.tasks[s.key] ?? [])
        agentRow(s, context: context, inStateSection: inStateSection, cardLast: tasks.isEmpty ? cardLast : cardLast.map { _ in false },
                 showHost: showHost, depth: depth, pane: pane, branch: branch,
                 highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag,
                 forHighlights: forHighlights, pinnedOrder: pinnedOrder)
            .moveDisabled(pinnedOrder == nil)
        if !tasks.isEmpty {
            subtaskRows(s, tasks, depth: depth + (branch ? 1 : 0) + 1, cardLast: cardLast)
        }
    }

    /// The Subtasks row, then, opened, each subagent's row a level in, a subagent's own a level further. Searching, it
    /// opens on the subagents the search finds (and the ones they hang off) and lists only those; it still folds.
    @ViewBuilder func subtaskRows(_ parent: Session, _ all: [CodexTasks.Task], depth: Int, cardLast: Bool?) -> some View {
        let found = query.isEmpty ? [] : lookup.projection?.taskMatches[parent.key] ?? []
        let open = found.isEmpty ? expandedTasks.contains(parent.key) : !foldedFound.contains(parent.key)
        let rows = found.isEmpty ? all : found
        let foldLast = cardLast.map { $0 && !open }
        let edges = floating ? foldLast.map { EdgeInsets(top: 0, leading: Theme.Space.page, bottom: $0 ? Theme.Space.xs : 0, trailing: Theme.Space.page) }
            ?? rowInsets(level: depth) : rowInsets(level: depth)
        agentsSubtasksToggleTrigger(parent: parent.key, hasFound: !found.isEmpty) {
            CodexSubtasksRow(count: all.count, open: open,
                             style: foldLast.map { .card(last: $0) } ?? (repoTree ? .tree(level: depth) : compact ? .compact : .regular))
                .padding(.leading, nested(depth))
                // The row's room is the label's, a finger's height (#3753); By Repository's line is one already.
                .modifier(ButtonRowLabel(edges: edges, on: !repoTree))
        }
        .modifier(ButtonRowInsets(edges: edges))
        .listRowBackground(rowBackground(tree: repoTree, floating: floating))
        .listRowSeparator(floating || repoTree ? .hidden : .automatic)
        .accessibilityIdentifier("agents.subtasks")
        .moveDisabled(true)
        if open {
            ForEach(rows) { task in
                agentRow(task.session, cardLast: cardLast.map { $0 && task.id == rows.last?.id }, depth: depth + task.depth)
                    .moveDisabled(true)
            }
        }
    }

    func agentRow(_ s: Session, context: Bool = false, inStateSection: Bool = false, cardLast: Bool? = nil,
                  showHost: Bool = false, depth: Int = 0, pane: TabPanes.Role? = nil, branch: Bool = false,
                  highlightReason: String? = nil, highlightPinned: Bool = false, hideTodoTag: Bool = false,
                  forHighlights: Bool = false, pinnedOrder: [SessionKey]? = nil) -> some View {
        // Following the feed, the row's own `FeedRow` draws its last line and time: only the rest is the row's key.
        let shown = feed.following ? AgentsFeed.shape([s], searching: false).sessions[0] : s
        let open = treeSelected(s.key)
        let key = SlotRowKey(session: shown, context: context, inStateSection: inStateSection, cardLast: cardLast, showHost: showHost,
                             depth: depth, pane: pane, branch: branch, searching: searching, query: searching ? query : "",
                             compact: compact, floating: floating, grouping: grouping.rawValue, allMachines: machineFilter.isEmpty,
                             machine: rowMachine(s, context: context, forHighlights: forHighlights), rowStyle: listRowStyle?.rawValue, dense: !ownsTop,
                             pinned: model.isPinned(s.key),
                             muted: model.isMuted(s), open: open, highlightReason: highlightReason,
                             highlightPinned: highlightPinned, hideTodoTag: hideTodoTag, forHighlights: forHighlights,
                             pinnedOrder: pinnedOrder)
        let host = AgentsListBox(self)
        return KeyedRow(key: key) {
            AgentsSlotRowBodyView(
                host: host, session: s, context: context, inStateSection: inStateSection,
                cardLast: cardLast, showHost: showHost, depth: depth, pane: pane, branch: branch,
                open: open, highlightReason: highlightReason, highlightPinned: highlightPinned,
                hideTodoTag: hideTodoTag, forHighlights: forHighlights, pinnedOrder: pinnedOrder
            )
        }
        .onAppear { if paginationArmed { Task { await model.sessionLists.appeared(s) } } }
        // Not `.equatable()`: through an `EquatableView` the row's list traits (insets, separator, background) were
        // lost. SwiftUI compares a view with its own `==` when it has one.
    }

    /// A row's background in By Repository's cards (#2531): the card's, every row its own (the system's differed by a
    /// point in the iPad's sidebar between a card's header and its links, a step at its corners); washed for the one
    /// open beside the list. Where the rows float on the page (State Cards, the capsules), none of its own.
    func treeBackground(_ selected: Bool) -> AgentRowBackground? {
        AgentRowBackground.resolve(tree: true, selected: selected, floating: floating)
    }

    func rowBackground(tree: Bool, floating: Bool) -> AgentRowBackground? {
        AgentRowBackground.resolve(tree: tree, selected: false, floating: floating)
    }

    /// An agent row's background: the tree's (`treeBackground`), none of its own in By Repository's cards on the Mac and
    /// in the floating list, else the list's.
    func slotBackground(_ open: Bool) -> AgentRowBackground? {
        // The Sidebar layout's column shades its open Agent as its other rows (`SidebarSelectedShade`, `slotRowBody`).
        if repoTree { return treeBackground(open && unified == nil) }
        return grouping == .repo || floating ? .clear : nil
    }

    /// The agent open beside the list in By Repository's cards (#2531; the split's list, not a phone's, whose list is
    /// never beside a chat): its row is washed. The split's column is compact itself, so not its width class. In the
    /// Sidebar layout's column (the drawer on a phone too) the root's Agent in every grouping (#11032): the column's one
    /// selected row, as the main conversation's, a place's or a Persona chat's.
    var treeOpenSession: SessionKey? {
        guard openedWorkspace == nil else { return nil }
        if unified != nil { return shownAgent }
        return repoTree && !ownsTop ? shownAgent : nil
    }

    func treeSelected(_ key: SessionKey) -> Bool {
        treeOpenSession == key
    }

    /// The Agent whose row is shaded: the Sidebar layout's root while it is an Agent's chat, also with pages opened on it
    /// (#8359); elsewhere the chat on screen.
    var shownAgent: SessionKey? {
        if let unified { return unified.shownAgent }
        return model.visibleSession
    }

    /// `open`: the Mac's agent open beside the list; By Repository's cards on iOS, the one whose row is washed.
    func slotRowBody(_ s: Session, context: Bool, inStateSection: Bool, cardLast: Bool?, showHost: Bool, depth: Int,
                     pane: TabPanes.Role?, branch: Bool, open: Bool = false, highlightReason: String? = nil,
                     highlightPinned: Bool = false, hideTodoTag: Bool = false, forHighlights: Bool = false,
                     pinnedOrder: [SessionKey]? = nil) -> some View {
        let level = depth + (branch ? 1 : 0)
        return Group {
            if searching {
                // A search result is a button, not a link: a link pushed at once, the push was refused (the search has
                // to close first) and slid back, and the push made after it was lost (2026-10-31).
                agentsSearchResultTrigger(key: s.key) {
                    HStack(spacing: Theme.Space.s) {
                        slotRowContent(s, context: context, inStateSection: inStateSection, cardLast: cardLast, showHost: showHost, pane: pane, open: open,
                                       highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag, forHighlights: forHighlights)
                            .padding(.leading, nested(level))
                            .modifier(TreeIndent(level: repoTree && !forHighlights ? level : 0))
                        // Capsules draws its own chevron; List and Persona' own rows get the one a link would show. Where the
                        // row ends in its time (`rowMenus`), that is its end.
                        if !capsules && !Self.rowMenus { ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.captionStrong).foregroundStyle(.tertiary) }
                    }
                    .contentShape(.rect)
                    // Compact List's line is shorter than a finger: the button takes the row's room (#3753).
                    .modifier(ButtonRowLabel(edges: rowInsets(level: level), on: compact))
                }
            } else {
                regularSlotControl(s) {
                    slotRowContent(s, context: context, inStateSection: inStateSection, cardLast: cardLast, showHost: showHost, pane: pane, open: open,
                                   highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag, forHighlights: forHighlights)
                        .padding(.leading, nested(level))
                        // By Repository on iOS: a level in per level of the tree, as its worktrees' lines (#3753).
                        .modifier(TreeIndent(level: repoTree && !forHighlights ? level : 0))
                }
            }
        }
            #if os(iOS)
            // The Sidebar layout's one selected look (#11032): the shade under the main conversation's, a place's and a
            // Persona chat's row, to the row's edges in every grouping.
            .background { if open && unified != nil { SidebarSelectedShade().padding(Self.selectedOutset) } }
            #endif
            .accessibilityIdentifier(compact ? "agents.compactRow" : "agents.row")
            .accessibilityAddTraits(open ? .isSelected : [])
            // BeautifulUI's Capsules: each agent its own capsule on the page (no list card, line or system chevron); List and
            // Persona' own rows: the list's card.
            .navigationLinkIndicatorVisibility((grouping == .repo && !forHighlights) || floating || Self.rowMenus ? .hidden : .automatic)
            .listRowBackground(forHighlights ? (floating ? AgentRowBackground.clear : nil) : slotBackground(open))
            .listRowSeparator((grouping == .repo && !forHighlights) || floating || Self.rowMenus ? .hidden : .automatic)
            .modifier(ButtonRowInsets(edges: floating ? cardLast.map { EdgeInsets(top: 0, leading: Theme.Space.page, bottom: $0 ? Theme.Space.xs : 0, trailing: Theme.Space.page) }
                                          ?? rowInsets(level: level)
                                      : rowInsets(level: level), // a card's rows touch (the card is one surface); floating rows keep a little air between them
                                      on: searching && compact))
            .contextMenu {
                #if os(iOS)
                AgentActionMenuReader(session: s, pinnedOrder: pinnedOrder, handlers: rowActions) // not the row's to observe (#10231)
                #else
                AgentRowMenu(s, model: model, actions: rowActions, pinnedOrder: pinnedOrder).equatable()
                #endif
            }
    }

    /// iOS and visionOS: rows do not swipe (a sideways drag pages the shell, #1244) and end in their time, not the system's
    /// chevron; their actions are in the long-press menu (the ⋯ that held them too went, #2530).
    static var rowMenus: Bool {
        true
    }

    @ViewBuilder func regularSlotControl<Content: View>(_ s: Session, @ViewBuilder content: () -> Content) -> some View {
        agentNavigationLink(s.key, content: content)
    }
}

// MARK: - Named View boundaries for AgentsList grouping & row sections

/// Heap-indirected 8-byte reference to the current `AgentsList` value for nominal child `View` boundaries.
/// Passing `AgentsList` by value into 10+ sibling `View` structs inside `List` multiplies `sizeof(AgentsList)` across
/// Debug ViewBuilder intermediates (`MainPagesStackTests`); boxing once per `agentList` evaluation keeps the stack
/// frame compact while preserving nominal `View` boundaries that prevent SwiftUI generic metadata explosion.
@MainActor private final class AgentsListBox {
    let list: AgentsList
    init(_ list: AgentsList) { self.list = list }
}

private struct AgentsListTopSectionsView: View {
    let host: AgentsListBox
    let base: [Session]

    var body: some View {
        let list = host.list
        // The Sidebar layout (#6332): the pages and Persona's chats first, as the web sidebar has them over its Agents.
        if let sidebarRows = list.sidebarRows {
            Section { sidebarRows }
                .listSectionSeparator(.hidden)
                // No sections' gap before the Agents heading: it stands as far below Persona's last row as Persona
                // Chats below the pages', its own heading's room only (`SidebarHeadingBox`, #10551).
                .listSectionSpacing(.custom(Theme.Space.flush))
        }
        // On a phone the filter bar is the list's first row: it scrolls with the list, so the search field can
        // fold away and come back on a pull (a bar pinned in the safe area stayed put under a folded search field,
        // leaving a blurred gap, TestFlight 35). Beside the split (regular width) it stays above the list; in the
        // Sidebar layout it is under the Agents' own heading, in the list.
        if list.widthClass != .regular || list.unified != nil {
            Section {
                #if os(iOS)
                if list.unified != nil { list.unifiedAgentsHeading }
                #endif
                if list.ownsTop {
                    // The room for the shell's bar and the search field above the filters (`AgentsHeader`).
                    AgentsHeaderRow(header: list.header, query: list.$query, begin: list.beginSearch, showsSearch: list.showsDirectorySearch) {
                        VStack(alignment: .leading, spacing: 0) {
                            list.filterBar(base)
                            list.machineFilterChip
                        }
                    }
                } else {
                    // iPhone Duo open: the split's sidebar column reads compact, but the page is regular and its
                    // search is the system's drawer (`AgentsSystemSearch`): the filters alone, no second field (#1971).
                    VStack(alignment: .leading, spacing: 0) {
                        list.filterBar(base)
                        list.machineFilterChip
                    }
                }
            }
                .listRowBackground(Color.clear)
                .listRowInsets(EdgeInsets())
                .listRowSeparator(.hidden)
                .id("agents.controls")
        }
        if !list.model.desktops.isEmpty && list.query.isEmpty {
            Section { DesktopPresenceRow() } // 「Mac 上的 Persona 已登录」, WeChat's line over its chats
        }
        if list.model.hubNotice != nil && list.query.isEmpty {
            Section { HubNoticeRow() } // the hub's version: an update out, under way, or too old (docs/operations/hub-update.md)
        }
        if (list.widthClass != .regular || list.unified != nil) && list.showsHerdrNotices {
            // "MacBook's herdr is not running" with Start (#1916); beside the split they are under the filter bar (`herdrNoticesAbove`).
            ForEach(list.herdrStopped) { m in
                Section { HerdrNoticeRow(machine: m, watch: list.herdr) }
            }
            ForEach(list.orcaStopped) { m in
                Section { OrcaNoticeRow(machine: m) }
            }
        }
    }
}

private struct AgentsListUnreadSectionsView: View {
    let host: AgentsListBox
    let unreadShown: [SessionKey]
    let agentIntroducedUnreadCount: Int
    let hiddenAgentIntroducedUnreadCount: Int

    var body: some View {
        let list = host.list
        if list.quick == .unread && agentIntroducedUnreadCount > 0 {
            AgentIntroducedUnreadSection(
                count: agentIntroducedUnreadCount,
                hiddenCount: hiddenAgentIntroducedUnreadCount,
                showing: list.$showHiddenAgentIntroduced,
                selectedHub: list.selectedHub,
                compact: list.compact,
                floating: list.floating
            )
        }

        if list.quick == .unread && !unreadShown.isEmpty {
            Section {
                list.agentsMarkAllSeenTrigger(unreadShown) {
                    if list.compact {
                        HStack(spacing: CompactList.gap) {
                            ThemedIcon(Theme.Icon.success).font(CompactList.metaStrong).scaledFrame(width: CompactList.mark)
                            Text(StateName.markAllSeen()).font(CompactList.title).lineLimit(1)
                            Spacer()
                            Text(StateName.count(.unread, unreadShown.count)).font(CompactList.meta).foregroundStyle(.secondary).lineLimit(1)
                        }
                    } else if list.floating {
                        HStack {
                            Label(StateName.markAllSeen(), systemImage: Theme.Icon.success).lineLimit(1)
                            Spacer()
                            Text(StateName.count(.unread, unreadShown.count)).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                        }
                        .card(padding: Theme.Space.m)
                    } else {
                        HStack {
                            Label(StateName.markAllSeen(), systemImage: Theme.Icon.success).lineLimit(1)
                            Spacer()
                            Text(StateName.count(.unread, unreadShown.count)).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                        }
                    }
                }
                .listRowInsets(list.compact ? CompactList.rowInsets : list.floating ? AgentsList.capsuleInsets : nil)
                .listRowBackground(list.floating ? Color.clear : nil)
                .listRowSeparator(list.floating ? .hidden : .automatic)
            }
        }
    }
}

#if os(iOS)
private struct AgentsPersonalEntrySectionView: View {
    let host: AgentsListBox

    var body: some View {
        let list = host.list
        Section {
            AgentsPersonalHeading(count: list.personalCount) { list.openFromList(PersonalAgentsRoute()) }
                .modifier(ButtonRowInsets(edges: AgentsList.hostHeadingInsets))
                .listRowBackground(Color.clear)
                .listRowSeparator(.hidden)
        }
        .listSectionSpacing(.custom(0))
    }
}
#endif

private struct AgentsHighlightsListView: View {
    let host: AgentsListBox
    let base: [Session]

    var body: some View {
        host.list.highlightsContent(base: base)
    }
}

private struct AgentsNeedsYouSectionView: View {
    let host: AgentsListBox
    let needsYou: [AgentsNeedsYou.Row]

    var body: some View {
        host.list.needsYouSection(needsYou)
    }
}

private struct AgentsPinnedSectionView: View {
    let host: AgentsListBox
    let pinnedAgents: [Session]

    var body: some View {
        let list = host.list
        let pinnedKeys = pinnedAgents.map(\.key)
        let canReorderPinned = pinnedAgents.count > 1
        list.listSection {
            // No state word: the dot and the name's color already say it.
            ForEach(pinnedAgents) { s in
                list.slotRow(s, context: true, inStateSection: true,
                             pinnedOrder: canReorderPinned ? pinnedKeys : nil)
            }
            .onMove { list.model.movePinnedAgent(in: pinnedKeys, from: $0, to: $1) }
        } header: {
            SectionHeader(title: String(localized: "section.pinned", defaultValue: "Pinned"), count: nil, tone: StatusPalette.idle)
        }
    }
}

private struct AgentsByRecentListView: View {
    let host: AgentsListBox
    let unpinned: [Session]

    var body: some View {
        host.list.recentSection(unpinned)
    }
}

private struct AgentsByTodoListView: View {
    let host: AgentsListBox
    let liveUnpinned: [Session]
    let todoGroups: [TodoAgentGroup]?

    var body: some View {
        host.list.todoSections(liveUnpinned, precomputed: todoGroups)
    }
}

private struct AgentsByDirectionListView: View {
    let host: AgentsListBox
    let liveUnpinned: [Session]
    let directionLayout: DirectionAgentSections?
    let todoGroups: [TodoAgentGroup]?

    var body: some View {
        host.list.directionSections(liveUnpinned, precomputedLayout: directionLayout, fallbackTodoGroups: todoGroups)
    }
}

private struct AgentsByStateListView: View {
    let host: AgentsListBox
    let liveUnpinned: [Session]
    let needsYou: [AgentsNeedsYou.Row]

    var body: some View {
        host.list.stateSections(liveUnpinned, needsYou: needsYou)
    }
}

private struct AgentsByMachineListView: View {
    let host: AgentsListBox
    let liveUnpinned: [Session]

    var body: some View {
        host.list.machineSections(liveUnpinned)
    }
}

private struct AgentsByAppListView: View {
    let host: AgentsListBox
    let unpinned: [Session]

    var body: some View {
        host.list.appSections(unpinned)
    }
}

private struct AgentsByRepoListView: View {
    let host: AgentsListBox
    let tree: [RepoTree.Host]
    let byHost: Bool

    var body: some View {
        host.list.repoSections(tree, byHost: byHost)
    }
}

private struct AgentsBySpaceListView: View {
    let host: AgentsListBox
    let active: [SpaceGroup]
    let quiet: [SpaceGroup]
    let byHost: Bool

    var body: some View {
        host.list.spaceSections(active: active, quiet: quiet, byHost: byHost)
    }
}

private struct AgentsListFooterSectionsView: View {
    let host: AgentsListBox
    let base: [Session]
    let filtered: [Session]
    let hasSearchResults: Bool

    var body: some View {
        let list = host.list
        if !list.model.sessionLists.errors.isEmpty {
            Section {
                ForEach(list.model.sessionLists.errors, id: \.group) { error in
                    // What failed, and why: with several hubs, the row names the hub whose list did not load.
                    Label(list.model.isMultiHub ? String(localized: "\(list.model.groupName(error.group)): \(error.message)") : error.message,
                          systemImage: Theme.Icon.error).foregroundStyle(Theme.danger)
                }
            }
        }
        if list.model.sessionLists.hasMore {
            Section {
                list.agentsLoadMoreTrigger {
                    Label("Load More", systemImage: Theme.Icon.disclosure).lineLimit(1)
                }
                .themedButton()
                .frame(maxWidth: .infinity)
                .accessibilityIdentifier("agents.nextPage")
                .task(id: list.paginationArmed) { if list.paginationArmed { await list.model.sessionLists.next() } }
            }
            .listRowBackground(Color.clear)
        }

        if !hasSearchResults, !list.query.isEmpty {
            // Nothing matches the search: not Start Your First Session with its New Session, which read as if the agents were gone.
            Section {
                EmptyStateView(symbol: Theme.Icon.search, title: String(localized: "No Results for “\(list.query)”"),
                               message: String(localized: "You can search space, tab and session titles and content. Try another word."))
            }
            .listRowBackground(Color.clear)
        } else if !hasSearchResults, list.appliedScope.isSearch(query: list.query) {
            // An open search under Errors with nothing typed and no Agent with an error: the same, not the first-run screen.
            Section {
                EmptyStateView(symbol: Theme.Icon.success, title: String(localized: "No Agents with Errors"),
                               message: String(localized: "Agents that stop with an error show up here."),
                               action: (String(localized: "Show All"), { list.searchScope = .all }))
            }
            .listRowBackground(Color.clear)
        } else if !hasSearchResults, list.machineFilter.isEmpty, list.machines.isEmpty, list.model.canAddComputer {
            Section {
                EmptyStateView(symbol: Theme.Icon.machines, title: AgentsList.emptyNoComputerTitle, message: AgentsList.emptyNoComputerMessage,
                               action: (String(localized: "Add Computer"), { list.model.openAddComputer() }))
            }
            .listRowBackground(Color.clear)
            .listRowSeparator(list.floating ? .hidden : .automatic)
        } else if !hasSearchResults {
            Section {
                EmptyStateView(symbol: Theme.Icon.agents,
                               title: list.machineFilter.isEmpty ? String(localized: "Start Your First Session") : String(localized: "No Sessions on This Machine"),
                               message: AgentsList.emptyMessage,
                               action: (String(localized: "New Session [Chats View 58e21b]"), { list.showNew = true }))
            }
            .listRowBackground(Color.clear)
            .listRowSeparator(list.floating ? .hidden : .automatic)
        } else if filtered.isEmpty, let st = list.quick.state {
            Section {
                EmptyStateView(symbol: Theme.Icon.success, title: String(localized: "No Sessions: \(st.label)"),
                               message: list.machineFilter.isEmpty ? String(localized: "Agents on your computers show up here when something happens.")
                                                                   : String(localized: "Agents on this machine show up here when something happens."),
                               action: (String(localized: "Show All"), { list.choose(.all, base) }))
            }
            .listRowBackground(Color.clear)
            .listRowSeparator(list.floating ? .hidden : .automatic)
        }
    }
}

private struct AgentsSlotRowBodyView: View {
    let host: AgentsListBox
    let session: Session
    let context: Bool
    let inStateSection: Bool
    let cardLast: Bool?
    let showHost: Bool
    let depth: Int
    let pane: TabPanes.Role?
    let branch: Bool
    let open: Bool
    let highlightReason: String?
    let highlightPinned: Bool
    let hideTodoTag: Bool
    let forHighlights: Bool
    let pinnedOrder: [SessionKey]?

    var body: some View {
        host.list.slotRowBody(session, context: context, inStateSection: inStateSection, cardLast: cardLast,
                              showHost: showHost, depth: depth, pane: pane, branch: branch, open: open,
                              highlightReason: highlightReason, highlightPinned: highlightPinned,
                              hideTodoTag: hideTodoTag, forHighlights: forHighlights, pinnedOrder: pinnedOrder)
    }
}
