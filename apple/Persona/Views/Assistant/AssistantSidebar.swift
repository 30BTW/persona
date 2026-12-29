import BeautifulUI
import PersonaKit
import SwiftUI
import UIKit
import PersonaWire
#if os(iOS) && canImport(PersonaNavigationSchedules)
import PersonaNavigationSchedules
#endif

/// What the sidebar lists (2026-10-31, laid out like Doubao's): Persona's name with a search button; the things to start
/// First the main conversation, as Persona with the app's logo, and a line (#2004, in every layout); the things to
/// start (New Chat, Scheduled Tasks, Knowledge; the shell's drawer: Inbox … Machines); a line; Pin and Recent, one line each with a round
/// mark; Persona's face, where it runs and Settings at the foot.
struct AssistantSidebar: View {
    /// The open conversation's row: every sidebar row's one selected shade (`SidebarSelectedShade`, #11032).
    static var selectedFill: Color { SidebarSelectedShade.fill }

    @Environment(AppModel.self) private var model
    /// The shell this drawer belongs to, for the Tab Bar layout's own drawer (#24480); nil as a column or on a page
    /// outside the shell.
    @Environment(\.shell) private var shell
    #if os(iOS)
    @Environment(\.duoRegularWindow) private var duoRegularWindow
    @Environment(\.duoExpandedSafeBottom) private var duoExpandedSafeBottom
    /// True only when rendered as a regular-width sidebar column (unfolded Duo / iPad); strictly false on compact
    /// phone drawers and Duo outer folded cover screens so compact keeps `origin/main` verbatim.
    private var isDuoRegularSidebar: Bool { duoRegularWindow && drawer == nil }
    private var duoLandscapeSafeBottom: CGFloat? { isDuoRegularSidebar ? duoExpandedSafeBottom : nil }
    #else
    private var isDuoRegularSidebar: Bool { false }
    private var duoLandscapeSafeBottom: CGFloat? { nil }
    #endif
    var current: SessionKey?
    var open: (SessionKey) -> Void
    var openDirectionAgent: (SessionKey) -> Void
    var newConversation: () -> Void
    var openProfile: () -> Void
    var openRoutines: () -> Void
    var openKnowledge: () -> Void
    /// nil when the tab bar is beside the sidebar (a column on a wide display): no second way to Settings.
    var openSettings: (() -> Void)?
    /// The drawer it is in (nil as a column). The drawer's sidebar stays built while closed: closing it clears the search.
    var drawer: AssistantDrawer?
    /// The shell's drawer (docs/apple/ios.md「New shell」) also lists Inbox and Machines, and ends in New Chat + Settings like ChatGPT's;
    /// so does the iPad's column (docs/apple/ios.md「iPad」), whose tab bar has no Inbox or Settings.
    var openInbox: (() -> Void)? = nil
    var openTodos: (() -> Void)? = nil
    var onOverview: (() -> Void)? = nil
    var onMachines: (() -> Void)? = nil
    var openTerminal: (() -> Void)? = nil
    /// Opens an extension's main-navigation page (nav_page, #2961): listed after the places to go, with its badge.
    /// nil where they are listed elsewhere (the Mac's sections column).
    // Not `openExtension`: Swift keeps property names in the binary, and that is a DEBUG switch release.sh rejects.
    var onOpenExtension: ((ExtensionNavRoute) -> Void)? = nil
    /// Health: the health space's page (docs/assistant/health.md); nil leaves the row out.
    var openHealth: (() -> Void)? = nil
    /// Without the module the same row opens existing conversations read-only. Observed: a hello that
    /// turns it on or off draws the sidebar again.
    private var hasHealth: Bool { model.showsHealthDestination }
    /// A domain space (#13500, docs/apple/ios.md "Domain spaces"): its home and space-bound composer; and New
    /// space. nil leaves the Spaces section out.
    var openSpace: ((String) -> Void)? = nil
    var openNewSpace: (() -> Void)? = nil
    /// Recordings (docs/apple/recording.md「Meeting recordings」): opens the Recordings page, whose Record starts one, or
    /// the recording running. nil leaves the row out (the Mac records nothing).
    var openRecordingsPage: (() -> Void)? = nil
    /// The Sidebar layout (#6332): Messages (the Lark chats, the Separate layout's third page) among the places while
    /// it is turned on; nil leaves it out.
    var openMessages: (() -> Void)? = nil
    var openStarred: (() -> Void)? = nil
    var openPublishedPages: (() -> Void)? = nil
    /// Regular-width expanded Duo / iPad Direction → To-do main-canvas navigation callbacks (nil on compact).
    var openDirectionTodo: ((String, String?) -> Void)? = nil
    var openDirectionTaskAgent: ((SessionKey, String, String, String?) -> Void)? = nil
    /// Currently open main-canvas to-do, direction page, and Agent chat for sidebar direction tree highlighting (regular width only).
    var shownTodoID: String? = nil
    var shownDirectionID: String? = nil
    var shownAgentKey: SessionKey? = nil
    private var isShell: Bool { openInbox != nil }
    /// The Tab Bar layout's drawer (#24480, the owner picked variant B on 2026-12-06): the bar's own places over the
    /// chats, and the drawer itself only the assistant's chats — every page is a card under More, so the drawer no
    /// longer lists the places to go. Only the whole drawer, never a column of the Sidebar layout.
    private var tabDrawer: Bool { shell?.tabBar == true && part == .whole && drawer != nil }
    private var usesDrawerFooter: Bool {
        #if os(iOS)
        part.usesDrawerFooter(onPhone: UIDevice.current.userInterfaceIdiom == .phone, hasDrawer: drawer != nil)
        #else
        false
        #endif
    }
    /// Which part this draws (#6332): the whole sidebar, or one piece of the Sidebar layout's column, which lays the
    /// rows inside the Agents list and puts the head, the main conversation and the foot around it
    /// (`UnifiedSidebarColumn`).
    var part: AssistantSidebarPart = .whole
    /// Axis for `shellFooter` (`.horizontal` at the bottom of the sidebar; `.vertical` when hosted in
    /// `DuoTrailingActionRail` on unfolded iPhone Duo landscape, #48627).
    var footerAxis: Axis = .horizontal
    private var isVerticalRailFooter: Bool { part == .footer && footerAxis == .vertical }
    /// What the parts share (the search, the open dialogs); nil: this sidebar's own.
    var shared: AssistantSidebarUI? = nil
    /// The Sidebar layout: the place shown beside the sidebar, its row shaded as the open conversation's is.
    var shownPlace: ShellPage? = nil
    /// The one sidebar's column beside a page (#4206): its head's button folds it away, at the head's trailing end, as
    /// the earlier one sidebar's header had it; the page's own button then only brings it back. nil in the drawer.
    var foldColumn: (() -> Void)? = nil
    /// The Sidebar layout's folds (the rows part): the places and Persona's chats, remembered on this device.
    @StoredValue("sidebar.fold.places") private var placesFolded = false
    @StoredValue("sidebar.fold.chats") private var chatsFolded = false
    @StoredValue("sidebar.fold.spaces") private var spacesFolded = false
    @StoredValue("sidebar.fold.directions") private var directionsFolded = false
    @State private var own = AssistantSidebarUI()
    private var ui: AssistantSidebarUI { shared ?? own }
    /// Whether Recent is folded, kept on this device (#6228): default open, the choice survives relaunches.
    @StoredValue("assistant.sidebar.recent.folded") private var recentFolded = false
    /// Whether the chats past `AssistantSidebarGroups.attentionLimit` show (#28606): a tap on the fold row, this launch only.
    @State private var attentionOpen = false
    private let taskChats = AssistantTaskChatsStore.shared
    @FocusState private var searching: Bool


    // Internal accessors for sibling extension files (`AssistantSidebarPlaces.swift`, `AssistantSidebarFooter.swift`)
    // keeping all `@Environment`/`@State`/`@StoredValue` properties private so `AssistantSidebar`'s memberwise init stays unchanged.
    var envModel: AppModel { model }
    var envShell: ShellState? { shell }
    var sidebarUI: AssistantSidebarUI { ui }
    var isDuoRegular: Bool { isDuoRegularSidebar }
    var duoSafeBottom: CGFloat? { duoLandscapeSafeBottom }
    var isShellLayout: Bool { isShell }
    var isTabDrawer: Bool { tabDrawer }
    var usesDrawerFoot: Bool { usesDrawerFooter }
    var isVerticalRailFoot: Bool { isVerticalRailFooter }
    var hasHealthPlace: Bool { hasHealth }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AssistantSidebar")
        #endif
        // Each part erased (#36129): unoptimized, `body` kept a slot for every part's whole type, whichever it shows.
        switch part {
        case .whole:
            if shell?.phoneChats == true { history.stackSegment() }
            else { whole }
        #if os(iOS)
        case .header: unifiedHeader.stackSegment()
        case .main: unifiedMain.stackSegment()
        case .rows: unifiedRows.stackSegment()
        case .footer: if usesDrawerFooter { phoneDrawerFooter.stackSegment() } else { shellFooter.stackSegment() }
        #else
        case .header, .main, .rows, .footer: whole // the Sidebar layout is the iPhone's and the iPad's (#6332)
        #endif
        }
    }

    /// Closed in its drawer, the sidebar keeps the list it last showed: `assistantConversations` reads every session on
    /// every machine, so each hub push re-ran this body (three times a push) while nobody could see it. It reads the
    /// live list again as soon as it starts to come out (`isOut`).
    private var shownConversations: [Session] {
        ui.feed.conversations(drawer?.isOut ?? true ? model.assistantConversations : nil)
    }

    /// The same for Archived's count: it reads every session too (all of them redrew this while it was closed).
    private var shownArchived: Int {
        ui.feed.archived(drawer?.isOut ?? true ? model.archivedConversations.count : nil)
    }

    /// What the directions list and the moves out now, the same way: a closed drawer is not drawn again for them.
    private var shownFilings: SidebarFeed.Filings {
        guard drawer?.isOut ?? true else { return ui.feed.filings(nil) }
        let filings = DirectionFilings.shared
        guard filings.shows(model) else { return ui.feed.filings(.init()) }
        return ui.feed.filings(.init(chats: filings.filedChats, moving: Set(filings.pending.keys)))
    }

    /// The phone trial uses the same conversation actions, search owner and presenters. Nothing here picks a
    /// destination: the main row is a conversation, and pinned chats are ordinary chats in a different order.
    private var history: some View {
        let out = drawer?.isOut == true
        let all = shownConversations
        let main = model.assistantMain
        return VStack(spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.xs) {
                mainButton(main.flatMap { model.session($0) }, key: main, selected: current == main && main != nil, drawsShade: false)
                if let openSettings {
                    footButton(Theme.Icon.settings, label: String(localized: "Settings"), id: "sidebar-settings", action: openSettings)
                }
                Button { drawer?.close() } label: { ShellCircleLabel(symbol: Theme.Icon.close) }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Close Sidebar")
                    .accessibilityIdentifier("assistant-drawer-close")
            }
            .padding(.horizontal, Theme.Space.l)
            .padding(.top, Theme.Space.s)
            .shellTopBarScaled()
            List {
                Group {
                    if model.showsAssistantSwitcher, let manager = model.currentAssistant {
                        AssistantSwitcherHeader(manager: manager, nameFont: Theme.Font.bodyStrong, openSettings: showSettings)
                            .padding(.horizontal, Theme.Space.m)
                    }
                    if model.isMultiHub {
                        HubSwitcher(compact: true, fitsWidth: true).tapTargetHeight().padding(.horizontal, Theme.Space.m)
                    }
                    if ui.query.isEmpty {
                        historyRows(all).stackSegment()
                        viewAllChatsRow
                    } else {
                        results(searchRows(all).filter { $0.session.key != main && $0.session.sessionID != model.assistantConfig?.backgroundSupervisor },
                                inHistory: true)
                            .stackSegment()
                    }
                }
                .listRowInsets(EdgeInsets(top: 0, leading: Theme.Space.l, bottom: 0, trailing: Theme.Space.l))
                .listRowSeparator(.hidden)
                .listRowBackground(Color.clear)
            }
            .listStyle(.plain)
            .environment(\.defaultMinListRowHeight, 0)
            .scrollContentBackground(.hidden)
            .scrollDismissesKeyboard(.interactively)
            shellFooter
        }
        .modifier(AssistantSidebarPresenters(ui: ui, open: open))
        .modifier(AskChatSearch(ui: ui))
        .task(id: AssistantTaskChatsStore.readKey(out: out, group: model.hub?.group, manager: model.assistantManagerID,
                                                  conversations: all.count)) { if out { await taskChats.refresh(model.api) } }
        .onChange(of: out) { _, visible in
            if !visible { ui.resetSearch(); searching = false }
        }
        .onChange(of: model.conversationOrderScope) { ui.resetSearch(); searching = false }
        .accessibilityElement(children: .contain)
        .accessibilityAddTraits(.isModal)
        .accessibilityAction(.escape) { drawer?.close() }
    }

    @ViewBuilder private func historyRows(_ all: [Session]) -> some View {
        let rows = AssistantSidebarGroups.history(all, main: model.assistantMain, pins: model.pinnedConversationIDs,
                                                   background: model.assistantConfig?.backgroundSupervisor,
                                                   order: model.conversationOrder, tasks: taskChats.known(on: model.api),
                                                   includeTasks: model.recentTaskChats)
        if !rows.pinned.isEmpty {
            historyHeading(Text("Pinned [Conversation Pins]"))
            ForEach(rows.pinned) { row($0, historySection: .pinned) }
        }
        if !rows.recent.isEmpty {
            historyHeading(Text("Chats [Phone Chat History]"))
                .padding(.top, rows.pinned.isEmpty ? Theme.Space.flush : Theme.Space.section)
            ForEach(rows.recent) { row($0, historySection: .chats) }
        }
    }

    private func historyHeading(_ title: Text) -> some View {
        title.font(Theme.Font.bodyStrong)
            .foregroundStyle(Color.primary)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Sidebar.rowPadding)
            .scaledFrame(maxWidth: .infinity, minHeight: Theme.Sidebar.row, alignment: .leading)
            .padding(.bottom, Theme.Space.xs)
            .accessibilityAddTraits(.isHeader)
    }

    /// A phone history result keeps the same pin semantics as its row, even when found by search.
    /// A row never changes the meaning of an already exposed swipe.
    enum HistorySection { case pinned, chats }

    private func commandTarget(_ row: Session, in section: HistorySection?) -> (@MainActor () -> Session?)? {
        guard let section else { return { row } } // Regular sidebar only.
        #if os(iOS)
        return historyTarget(row, section: section)
        #else
        return nil
        #endif
    }

    /// A stale menu must not recreate a removed destination or move a newly regrouped conversation.
    private func historyGroupRequest(_ row: Session, current: @escaping @MainActor () -> Session?) -> ConversationGroupRequest {
        let groups = model.sidebarConversationGroups
        let membership = model.sidebarGroupTag(for: row).map(ExactText.init)
        return ConversationGroupRequest { [weak model, taskChats] in
            guard let model, let latest = current(), !model.isConversationGroupWritePending,
                  model.canEditConversationGroup(latest, tasks: taskChats.known(on: model.api)),
                  model.sidebarConversationGroups == groups,
                  model.sidebarGroupTag(for: latest).map(ExactText.init) == membership else { return nil }
            return latest
        }
    }

    #if os(iOS)
    private func historyTarget(_ row: Session, section: HistorySection) -> (@MainActor () -> Session?)? {
        guard let scope = model.phoneChats.scope, let hub = model.hub, let shell,
              Self.canManageHistory(row, section: section, on: hub, in: scope, model: model, shell: shell) else { return nil }
        let key = row.key
        let generation = hub.live.generation
        let query = ui.query
        let current: @MainActor () -> Session? = { [weak model, weak shell, weak ui, weak hub] in
            guard let model, let shell, let hub, model.hub === hub, hub.live.generation == generation, ui?.query == query,
                  let latest = model.latest(key), latest.key == key, latest.sourceInstanceID == row.sourceInstanceID,
                  latest.startedAt == row.startedAt, latest.sourceThreadID == row.sourceThreadID,
                  Self.canManageHistory(latest, section: section, on: hub, in: scope, model: model, shell: shell) else { return nil }
            return latest
        }
        return current() == nil ? nil : current
    }

    private static func canManageHistory(_ row: Session, section: HistorySection, on hub: HubLink, in scope: PhoneChatResume.Scope,
                                         model: AppModel, shell: ShellState) -> Bool {
        let id = row.sessionID
        guard shell.phoneChats, model.usesPhoneChats, model.phoneChats.scope == scope,
              model.phoneChatScope == scope, hub.group == scope.group, row.key.group == scope.group,
              !model.rostersKept.contains(scope.group), model.assistantConfig != nil,
              model.connection.networkUp, model.connection.shown == .online, hub.live.state == .connected, !hub.live.stalled,
              !hub.isAwaitingHello, hub.surfaceCapabilitiesConfig == hub.config, !hub.hello.readOnly,
              row.assistant, row.canSend, !row.unlisted, !row.inSpace, !row.isAsideChat,
              row.archived != true, row.deleted != true, !model.isDeletedConversation(row.key),
              !id.isEmpty, row.key != model.assistantMain, id != model.assistantConfig?.main, !model.isBackgroundSupervisor(id),
              !model.isConversationPinPending(id), !model.isConversationGroupWritePending else { return false }
        switch section {
        case .pinned:
            guard model.conversationPinsSupported, model.isConversationPinned(id) else { return false }
        case .chats:
            // An optimistic unpin can move a row here before the server has accepted it. A hub without
            // pin support still supports archiving an ordinary conversation.
            guard !model.isConversationPinned(id) else { return false }
        }
        let openedFor = model.assistantItemManagers[row.key]
        guard let roster = model.managerRoster else {
            return model.managerRosterUnsupported.contains(scope.group) && model.assistantManagerID == nil
                && row.manager == nil && openedFor == nil
        }
        guard let current = model.currentAssistant, current.online, !current.id.isEmpty else { return false }
        return current.id == scope.assistant && current.id == (row.manager ?? roster.defaultID)
            && (openedFor == nil || openedFor == current.id)
    }
    #endif

    @ViewBuilder private var whole: some View {
        let out = drawer?.isOut ?? true
        let all = shownConversations
        // The Tab Bar layout's drawer has no Archived row (#25970): it does not read every session for a count it never shows.
        let archived = tabDrawer ? 0 : shownArchived
        VStack(spacing: 0) {
            topBar
                .padding(.horizontal, Theme.Space.xl)
                .padding(.top, besideBar ? AssistantTopBar.topInset : Theme.Space.s)
                .padding(.bottom, Theme.Space.s)
            // A list (not a stack in a scroll view) for its rows' own swipe: a conversation swipes left to Archive.
            List {
                // Each part a segment of its own (#36129, as #28975): unoptimized, every slot of the list's chain
                // above held a copy of all of them, which put the sidebar over its stack ceiling (`MainPagesStackTests`).
                Group {
                    if ui.query.isEmpty, tabDrawer {
                        // The Assistant place also owns Main Chat's disclosure in this layout.
                        tabPlaceRows(all).stackSegment()
                        spacesSection.stackSegment()
                        VStack { Divider() }.padding(.horizontal, Theme.Space.m).padding(.vertical, Theme.Space.s) // a row lays a bare Divider out upright
                        conversations(all, archived: archived).stackSegment()
                    } else if ui.query.isEmpty {
                        // The main conversation first, once, in every layout (#2004): never again under Pin or Recent.
                        if showsEntry("assistant") { mainItem(all).stackSegment() }
                        overviewItem.stackSegment()
                        VStack { Divider() }.padding(.horizontal, Theme.Space.m).padding(.vertical, Theme.Space.s) // a row lays a bare Divider out upright
                        actions(all).stackSegment()
                        spacesSection.stackSegment()
                        VStack { Divider() }.padding(.horizontal, Theme.Space.m).padding(.vertical, Theme.Space.s) // a row lays a bare Divider out upright
                        conversations(all, archived: archived).stackSegment()
                        if usesDrawerFooter, !isShell {
                            AssistantProfileFooter(machineID: machineID, openProfile: openProfile, openSettings: nil)
                        }
                    } else {
                        results(searchRows(all)).stackSegment()
                    }
                }
                .listRowInsets(EdgeInsets(top: 0, leading: Theme.Space.s, bottom: 0, trailing: Theme.Space.s))
                .listRowSeparator(.hidden)
                .listRowBackground(Color.clear)
            }
            .listStyle(.plain)
            .scrollContentBackground(.hidden)
            .environment(\.defaultMinListRowHeight, 0)
            .contentMargins(.bottom, Theme.Space.l, for: .scrollContent)
            .scrollDismissesKeyboard(.interactively)
            if usesDrawerFooter {
                phoneDrawerFooter
            } else {
                footer
            }
        }
        #if os(iOS)
        // A column (the iPad's split, the open iPhone Duo) keeps out of the keyboard only while its own search field is
        // typed in, so the chats found stay above it. Another field's keyboard, above all a sheet's over the page, shrank
        // the column behind the sheet: its list lost all but a row or two and got them back as the keyboard went (#7629).
        .ignoresSafeArea(.keyboard, edges: drawer == nil && !searching ? Edge.Set.bottom : [])
        #endif
        // Which conversations the tasks started: read again as the sidebar comes out, when a conversation came or went, and
        // for another hub's or manager's page.
        .task(id: AssistantTaskChatsStore.readKey(out: out, group: model.hub?.group, manager: model.assistantManagerID,
                                                   conversations: all.count)) { if out { await taskChats.refresh(model.api) } }
        // Keep the drawer's growing row types out of the sheet/search modifiers (#6735, #12249).
        .modifier(AssistantSidebarPresenters(ui: ui, open: open))
        .stackSegment()
        .background {
            if let drawer {
                SidebarClosed(drawer: drawer) {
                    ui.resetSearch()
                    searching = false
                }
            }
        }
        .modifier(AskChatSearch(ui: ui))
    }

    #if os(iOS)
    // MARK: The Sidebar layout's parts (#6332)

    /// The head: the assistant (its switcher). Search is the foot's, over the whole window (#4206, the owner).
    /// On expanded Duo regular sidebars (`isDuoRegularSidebar`), uses a deterministic leading inset aligned with
    /// `duoRegularPagesGrid` instead of volatile `List` cell `onGeometryChange` measurements.
    private var unifiedHeader: some View {
        topBar
            .padding(.leading, Self.unifiedHeaderLeading(rowsLeading: ui.rowsLeading, duoRegular: isDuoRegularSidebar))
            .padding(.trailing, isDuoRegularSidebar ? Theme.Space.s : Theme.Space.xl)
            .padding(.top, besideBar ? AssistantTopBar.topInset : Theme.Space.xs)
            .padding(.bottom, isDuoRegularSidebar ? Theme.Space.xs : Theme.Space.s)
    }

    /// Deterministic leading inset for `unifiedHeader`.
    /// - Expanded Duo regular sidebar (`duoRegular == true`): aligns the assistant avatar directly with the fixed
    ///   `Theme.Space.s` list-row inset (`Theme.Space.s + headShift`, matching the Main Chat tile below) so page
    ///   switches and list reloads never shift the header right.
    /// - Other sidebar layouts: uses measured `rowsLeading` only when finite and within `0...AssistantSidebarUI.maxRowsLeading`.
    nonisolated static func unifiedHeaderLeading(rowsLeading: CGFloat?, duoRegular: Bool) -> CGFloat {
        if duoRegular {
            return Theme.Space.s + headShift
        }
        if let rowsLeading, rowsLeading.isFinite, rowsLeading >= 0, rowsLeading <= AssistantSidebarUI.maxRowsLeading {
            return rowsLeading + headShift
        }
        return Theme.Space.xl
    }

    /// The main conversation, held over the list as the web's is (#5581): it never scrolls away. A line under it.
    private var unifiedMain: some View {
        let out = drawer?.isOut ?? true
        let all = shownConversations
        return VStack(spacing: 0) {
            if showsEntry("assistant") { mainItem(all) }
            overviewItem
            Divider().padding(.horizontal, Theme.Space.m).padding(.top, Theme.Space.s)
        }
        // Where the list's rows start (`rowsLeading`): its mark on the places' symbol line, its shade as wide as theirs.
        .padding(.horizontal, ui.rowsLeading ?? Theme.Space.s)
        // Which conversations the tasks started, as the whole sidebar reads them (the rows' source marks).
        .task(id: AssistantTaskChatsStore.readKey(out: out, group: model.hub?.group, manager: model.assistantManagerID,
                                                   conversations: all.count)) { if out { await taskChats.refresh(model.api) } }
    }

    /// The rows the Agents list holds above its own: the places to go and Persona's chats, each under a heading that
    /// folds it. Rows of the host's list (insets, no lines, its color through). Search is the foot's (#4206).
    private var unifiedRows: some View {
        let all = shownConversations
        let archived = shownArchived
        return Group {
            if isDuoRegularSidebar {
                duoRegularPagesGrid
                    .stackSegment()
                if showsSpaces {
                    foldHeading(String(localized: "Spaces [Sidebar Layout]"), folded: $spacesFolded, id: "sidebar-fold-spaces") {
                        EmptyView()
                    } tally: { EmptyView() }
                    if !spacesFolded { spaceRows }
                }
                duoRegularPersonaChatsHeading
                if !chatsFolded { conversations(all, archived: archived) }
            } else {
                foldHeading(String(localized: "Pages [Sidebar Layout]"), folded: $placesFolded, id: "sidebar-fold-places") {
                    EmptyView()
                } tally: { placesTally }
                .onGeometryChange(for: CGFloat.self) { $0.frame(in: .named(UnifiedSidebar.columnSpace)).minX } action: { x in
                    // Only where the rows are: as the column slides away its space moves and this read -376 for a moment,
                    // which laid the head and the main conversation out again twice per fold, once 376 pt off (#4206).
                    ui.placeRows(at: x)
                }
                if !placesFolded { actions(all) }
                if showsSpaces {
                    foldHeading(String(localized: "Spaces [Sidebar Layout]"), folded: $spacesFolded, id: "sidebar-fold-spaces") {
                        EmptyView()
                    } tally: { EmptyView() }
                    if !spacesFolded { spaceRows }
                }
                // No New Chat on the heading: the column has one, its foot's (#4206, the owner).
                foldHeading(String(localized: "Persona Chats [Sidebar Layout]"), folded: $chatsFolded, id: "sidebar-fold-chats") {
                    EmptyView()
                } tally: { EmptyView() }
                if !chatsFolded { conversations(all, archived: archived) }
            }
        }
        .listRowInsets(EdgeInsets(top: 0, leading: Theme.Space.s, bottom: 0, trailing: Theme.Space.s))
        .listRowSeparator(.hidden)
        .listRowBackground(Color.clear)
    }

    /// Adaptive column count for `duoRegularPagesGrid`: fits up to 5 entries on one compact row (eliminating an
    /// orphan "More" tile on row 2), and wraps cleanly into a 4-column grid when 6 or more tiles are visible.
    nonisolated static func duoGridColumnCount(for itemCount: Int) -> Int {
        itemCount <= 5 ? max(itemCount, 1) : 4
    }

    /// Compact adaptive navigation grid aligned with Web `NavGrid` (`Sidebar.tsx:1282`), shown ONLY in
    /// regular-width expanded Duo / iPad sidebars to free vertical space for the Direction → To-do → Chat tree below.
    private var duoRegularPagesGrid: some View {
        let splitTodos = TodosSplit.isOn(in: model)
        let hasPersonal = TodosSplit.hasPersonalTodos(in: model)
        let inboxCount = InboxStore.shared.unreadCount
        let tasksCount = model.todoNavigationCount ?? 0
        let showsKnowledgeInGrid = openMessages == nil || !splitTodos || !hasPersonal
        let showMain = showsEntry("assistant")
        let showOverview = onOverview != nil && showsEntry("home")
        let showInbox = openInbox != nil && showsInbox
        let showMessages = openMessages != nil && showsEntry("messages")
        let showPersonalTodos = splitTodos && hasPersonal && showsTodos
        let showTasks = showsTodos
        let showRoutines = showsRoutines && showsEntry("routines")
        let showKnowledge = showsKnowledgeInGrid && showsEntry("kb")
        let itemCount = [
            showMain, showOverview, showInbox, showMessages,
            showPersonalTodos, showTasks, showRoutines, showKnowledge, true // More
        ].filter { $0 }.count
        let columns = Array(repeating: GridItem(.flexible(), spacing: Theme.Space.xxs),
                            count: Self.duoGridColumnCount(for: itemCount))
        return VStack(spacing: 0) {
            LazyVGrid(columns: columns, spacing: Theme.Space.xs) {
                if showMain {
                    let mainSelected = model.assistantMain != nil && model.assistantMain == current
                        && shownPlace == nil && shownTodoID == nil && shownDirectionID == nil
                    duoGridTile(
                        title: String(localized: "Main Chat"),
                        symbol: Theme.Icon.home,
                        selected: mainSelected,
                        id: "sidebar-main"
                    ) {
                        if let key = model.assistantMain { open(key) } else { newConversation() }
                    }
                }
                if showOverview, let onOverview {
                    duoGridTile(
                        title: String(localized: "Overview [Sidebar]", defaultValue: "Overview"),
                        symbol: Theme.Icon.overview,
                        selected: shownPlace == .overview,
                        id: "sidebar-overview",
                        action: onOverview
                    )
                }
                if showInbox, let openInbox {
                    duoGridTile(
                        title: String(localized: "Inbox"),
                        symbol: Theme.Icon.inbox,
                        badge: inboxCount > 0 ? inboxCount : nil,
                        selected: shownPlace == .inbox,
                        id: "sidebar-inbox",
                        action: openInbox
                    )
                }
                if showMessages, let openMessages {
                    duoGridTile(
                        title: String(localized: "Messages [Quote Views 4da199]"),
                        symbol: Theme.Icon.messages,
                        selected: shownPlace == .messages,
                        id: "sidebar-messages",
                        action: openMessages
                    )
                }
                if showPersonalTodos {
                    duoGridTile(
                        title: String(localized: "Personal To-dos [Tasks Kernel]"),
                        symbol: Theme.Icon.todo,
                        selected: shownPlace == .todos && TodosSurfaceRequest.shared.surface == .personal,
                        id: "sidebar-personal-todos"
                    ) {
                        #if canImport(PersonaNavigationSchedules)
                        SidebarNavigationCatalog.openTodosSide(SidebarNavigationCatalog.personalTodos) { (openTodos ?? openInbox ?? {})() }
                        #else
                        (openTodos ?? openInbox ?? {})()
                        #endif
                    }
                }
                if showTasks {
                    duoGridTile(
                        title: splitTodos ? String(localized: "Tasks [Tasks Kernel]") : String(localized: "To-dos"),
                        symbol: splitTodos ? Theme.Icon.goal : Theme.Icon.todo,
                        badge: tasksCount > 0 ? tasksCount : nil,
                        selected: shownPlace == .todos && (!splitTodos || TodosSurfaceRequest.shared.surface == .core),
                        id: splitTodos ? "sidebar-tasks" : "sidebar-todos"
                    ) {
                        #if canImport(PersonaNavigationSchedules)
                        if splitTodos {
                            SidebarNavigationCatalog.openTodosSide(SidebarNavigationCatalog.tasks) { (openTodos ?? openInbox ?? {})() }
                        } else {
                            (openTodos ?? openInbox ?? {})()
                        }
                        #else
                        (openTodos ?? openInbox ?? {})()
                        #endif
                    }
                }
                if showRoutines {
                    duoGridTile(
                        title: String(localized: "Scheduled Tasks"),
                        symbol: Theme.Icon.schedule,
                        selected: shownPlace == .routines,
                        id: "sidebar-routines",
                        action: openRoutines
                    )
                }
                if showKnowledge {
                    duoGridTile(
                        title: String(localized: "Knowledge"),
                        symbol: Theme.Icon.knowledge,
                        selected: shownPlace == .knowledge,
                        id: "sidebar-knowledge",
                        action: openKnowledge
                    )
                }
                duoGridMoreMenu(knowledgeInGrid: showsKnowledgeInGrid)
            }
            .padding(.horizontal, Theme.Space.xxs)
            .padding(.top, Theme.Space.xs)
            .padding(.bottom, Theme.Space.s)
            Divider()
                .padding(.horizontal, Theme.Space.s)
        }
    }

    private func duoGridTile(
        title: String,
        symbol: String,
        badge: Int? = nil,
        selected: Bool,
        id: String,
        action: @escaping () -> Void
    ) -> some View {
        Button {
            Haptics.tap()
            action()
        } label: {
            VStack(spacing: Theme.Space.xxs) {
                Theme.Icon.image(symbol)
                    .resizable()
                    .scaledToFit()
                    .fontWeight(.regular)
                    .foregroundStyle(selected ? Color.primary : Color.secondary)
                    .scaledFrame(width: Theme.Size.iconXS, height: Theme.Size.iconXS)
                    .scaledFrame(width: Theme.Size.well, height: Theme.Size.iconL, alignment: .bottom)
                    .overlay(alignment: .topTrailing) {
                        if let badge, badge > 0 {
                            TabBarCount(count: badge, ring: UnifiedSidebar.columnColor)
                                .tabBarBadgeSpot()
                                .allowsHitTesting(false)
                                .accessibilityHidden(true)
                        }
                    }
                Text(title)
                    .font(selected ? Theme.Font.labelMedium : Theme.Font.label)
                    .foregroundStyle(selected ? Color.primary : Color.primary.opacity(0.75))
                    .lineLimit(1)
                    .minimumScaleFactor(0.75)
            }
            .frame(maxWidth: .infinity)
            .padding(.top, Theme.Space.s)
            .padding(.bottom, Theme.Space.xs)
            .scaledFrame(minHeight: Theme.Sidebar.row)
            .background {
                if selected {
                    RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                        .fill(Theme.Fill.chip)
                }
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(badge.map { "\(title) \($0)" } ?? title)
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier(id)
    }

    private func duoGridMoreMenu(knowledgeInGrid: Bool) -> some View {
        let moreSelected = shownPlace == .machines || shownPlace == .health || shownPlace == .starred
            || shownPlace == .recordings || shownPlace == .terminal || shownPlace == .publishedPages
            || (!knowledgeInGrid && shownPlace == .knowledge)
        return Menu {
            if !knowledgeInGrid, showsEntry("kb") {
                Button { openKnowledge() } label: { Label(String(localized: "Knowledge"), systemImage: Theme.Icon.knowledge) }
            }
            if let onMachines {
                Button { onMachines() } label: { Label(String(localized: "Resources"), systemImage: Theme.Icon.machines) }
            }
            if let openHealth, hasHealth, showsHealth() {
                Button { openHealth() } label: { Label(String(localized: "Health"), systemImage: Theme.Icon.health) }
            }
            if let openStarred, StarredStore.shared.count != nil, showsEntry("starred") {
                Button { openStarred() } label: { Label(String(localized: "Starred"), systemImage: Theme.Icon.starredMessage) }
            }
            if let openRecordingsPage, offersPlace("recordings"), showsEntry("recordings") {
                Button { openRecordingsPage() } label: { Label(MeetingWords.running ?? MeetingWords.place, systemImage: Theme.Icon.meeting) }
            }
            if let openPublishedPages, WebPublishingAvailability.shared.isEnabled, showsEntry("published-pages") {
                Button { openPublishedPages() } label: { Label(String(localized: "Published Pages [Web Publishing]"), systemImage: Theme.Icon.web) }
            }
            if let openTerminal, model.supportsHomeTerminal, showsEntry("terminal") {
                Button { openTerminal() } label: { Label(String(localized: "Terminal"), systemImage: Theme.Icon.terminal) }
            }
            if let onOpenExtension, let scope = ExtensionSlots.shared.scope {
                ForEach(visiblePhoneExtensionPages, id: \.scopedID) { p in
                    if showsEntry("p:\(p.owner)/\(p.id)") {
                        Button { onOpenExtension(ExtensionNavRoute(p, scope: scope)) } label: {
                            Label(p.title, systemImage: ExtensionSlots.icon(p.icon))
                        }
                    }
                }
            }
            #if canImport(PersonaNavigationSchedules)
            Divider()
            editPagesButton
            #endif
        } label: {
            VStack(spacing: Theme.Space.xxs) {
                ThemedIcon(Theme.Icon.more)
                    .font(Theme.Font.body)
                    .foregroundStyle(moreSelected ? Color.primary : Color.secondary)
                    .scaledFrame(width: Theme.Size.iconXS, height: Theme.Size.iconXS)
                    .padding(.top, Theme.Space.xxs)
                Text(String(localized: "More"))
                    .font(moreSelected ? Theme.Font.labelMedium : Theme.Font.label)
                    .foregroundStyle(moreSelected ? Color.primary : Color.primary.opacity(0.75))
                    .lineLimit(1)
                    .minimumScaleFactor(0.75)
            }
            .frame(maxWidth: .infinity)
            .padding(.vertical, Theme.Space.xs)
            .scaledFrame(minHeight: Theme.Sidebar.row)
            .background {
                if moreSelected {
                    RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                        .fill(Theme.Fill.chip)
                }
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(String(localized: "More"))
        .accessibilityIdentifier("sidebar-more-pages")
    }

    /// Web-aligned `Persona Chats ⌄` section header for regular-width expanded Duo / iPad sidebars:
    /// bold title + inline fold chevron, trailing direction summary count, and `+`.
    private var duoRegularPersonaChatsHeading: some View {
        let visibleDirections = model.directionTree?.leaders ?? []
        let summary = DirectionTreeRegularPresentation.aggregateSummary(for: visibleDirections)
        return HStack(spacing: Theme.Space.s) {
            Button {
                withAnimation(Theme.Motion.state) { chatsFolded.toggle() }
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    Text(String(localized: "Persona Chats [Sidebar Layout]"))
                        .font(Theme.Font.heading)
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                    DisclosureChevron(open: !chatsFolded)
                        .font(Theme.Font.labelStrong)
                        .foregroundStyle(.secondary)
                }
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(String(localized: "Persona Chats [Sidebar Layout]"))
            .accessibilityValue(chatsFolded ? String(localized: "Collapsed") : String(localized: "Expanded"))
            .accessibilityAddTraits(.isHeader)
            .accessibilityIdentifier("sidebar-fold-chats")

            Spacer(minLength: Theme.Space.xs)

            if let summary {
                Text(summary)
                    .font(Theme.Font.label)
                    .monospacedDigit()
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .fixedSize(horizontal: true, vertical: false)
            }

            Button {
                Haptics.tap()
                newConversation()
            } label: {
                ThemedIcon(Theme.Icon.add)
                    .font(Theme.Font.secondaryMedium)
                    .foregroundStyle(.secondary)
                    .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(String(localized: "New Chat [Quick Actions ea4b29]"))
            .accessibilityIdentifier("sidebar-chats-add")
        }
        .padding(.leading, Theme.Space.s)
        .padding(.trailing, Theme.Space.xs)
        .padding(.top, Theme.Space.s)
        .padding(.bottom, Theme.Space.xxs)
    }

    /// What a folded Pages heading still says: Inbox's and To-dos' counts (the web's tally).
    @ViewBuilder private var placesTally: some View {
        if placesFolded {
            let inbox = showsInbox ? InboxStore.shared.unreadCount : 0
            let todos = showsTodos ? model.todoNavigationCount : nil
            HStack(spacing: Theme.Space.xs) {
                if inbox > 0 { CountBadge(count: inbox, look: .needs, label: String(localized: "Inbox")) }
                if let todos, todos > 0 {
                    CountBadge(count: todos, look: .needs, label: String(localized: "To-dos"))
                }
            }
        }
    }

    /// A section of the Sidebar layout: its name and a chevron that fold it (remembered), what it still counts while
    /// folded, and its own buttons at the end.
    private func foldHeading<Trailing: View, Tally: View>(_ text: String, folded: Binding<Bool>, id: String,
                                                         @ViewBuilder trailing: () -> Trailing,
                                                         @ViewBuilder tally: () -> Tally) -> some View {
        HStack(spacing: Theme.Space.xs) {
            Button {
                withAnimation(Theme.Motion.state) { folded.wrappedValue.toggle() }
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    Text(text).font(Theme.Font.captionStrong).foregroundStyle(.secondary).lineLimit(1)
                    DisclosureChevron(open: !folded.wrappedValue).font(Theme.Font.label).foregroundStyle(Theme.accent)
                    Spacer(minLength: 0)
                }
                .modifier(SidebarHeadingBox())
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(text)
            .accessibilityValue(folded.wrappedValue ? String(localized: "Collapsed") : String(localized: "Expanded"))
            .accessibilityAddTraits(.isHeader)
            .accessibilityIdentifier(id)
            tally()
            trailing()
        }
        .padding(.leading, Theme.Space.m)
        .padding(.top, SidebarHeadingBox.above)
    }
    #endif
}

extension AssistantSidebar {
    // MARK: Top: the name, search

    @ViewBuilder private var topBar: some View {
        if !usesDrawerFooter, ui.searchOpen {
            HStack(spacing: Theme.Space.m) {
                searchField
                Button("Cancel") {
                    withAnimation(Theme.Motion.state) {
                        ui.resetSearch()
                        searching = false
                    }
                }
                .font(Theme.Font.body)
                .lineLimit(1)
            }
        } else {
            HStack {
                if model.showsAssistantHeader, let current = model.currentAssistant {
                    if model.showsAssistantSwitcher {
                        AssistantSwitcherHeader(manager: current, nameFont: Theme.Font.title,
                                                faceGap: part == .header ? Self.headFaceGap : Theme.Space.m, openSettings: showSettings)
                    } else {
                        AssistantStaticHeader(manager: current, nameFont: Theme.Font.title,
                                              faceGap: part == .header ? Self.headFaceGap : Theme.Space.m)
                    }
                } else {
                    // A hub without a roster has no switcher: with several hubs the title keeps a hub menu under it (#12594).
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(model.assistantShownName).font(isShell && !besideBar ? Theme.Font.display : Theme.Font.title).foregroundStyle(Color.primary).lineLimit(1)
                        HubSwitcher(compact: true)
                    }
                }
                Spacer(minLength: Theme.Space.s)
                if part == .header {
                    if let foldColumn {
                        // Clean borderless icon button (no circular glass/fill frame) with a comfortable 44 pt tap target.
                        Button {
                            Haptics.tap()
                            foldColumn()
                        } label: {
                            ThemedIcon(Theme.Icon.sidebar)
                                .font(Theme.Font.heading)
                                .foregroundStyle(Color.primary)
                                .dynamicTypeSize(...DynamicTypeSize.xxLarge)
                                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                                .contentShape(.rect)
                        }
                        .buttonStyle(.plain)
                        .accessibilityLabel(String(localized: "Hide Sidebar"))
                        .accessibilityIdentifier("sidebar-fold-column")
                    }
                } else if besideBar {
                    // The same button as the top bar's beside it (2026-11-04: on iPhone Duo open, this one stood lower
                    // and larger than Chat History / New Chat in the next column).
                    AssistantTopBar.circle(Theme.Icon.search, label: String(localized: "Search Chats [Assistant Sidebar 55c9e4]"), id: "assistant-sidebar-search", action: openSearch)
                } else if !usesDrawerFooter {
                    Button(action: openSearch) {
                        ChromeCircleLabel(symbol: Theme.Icon.search, style: .glass, metrics: .sidebarAvatar)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Search Chats [Assistant Sidebar 55c9e4]")
                }
            }
        }
    }

    private func openSearch() {
        withAnimation(Theme.Motion.state) { ui.searchOpen = true }
        searching = true
    }

    /// How far the head's face starts past the rows' start: its centre on the places' symbols, which are centred in their
    /// column after the row's padding (#4206).
    nonisolated static var headShift: CGFloat { Theme.Space.m + Theme.Sidebar.glyphColumn / 2 - Theme.Size.avatar / 2 }
    /// Between the head's face and its name: the name starts where the places' titles do.
    private static var headFaceGap: CGFloat {
        Theme.Space.m + Theme.Sidebar.glyphColumn + Theme.Sidebar.gap - headShift - Theme.Size.avatar
    }

    /// Settings on the page `AppModel.settingsPath` names (the switcher's Manage Assistants…): the way this sidebar has
    /// to Settings, else the app's own.
    private func showSettings() {
        if let openSettings { openSettings() } else { model.showSettings() }
    }

    /// The split's list column (a wide display), beside the conversation's top bar: the header is that bar's row, with
    /// the shell's places or without. The drawer keeps its own; on the Mac both sit in the title bar's row already (#830).
    private var besideBar: Bool {
        drawer == nil
    }

    /// The open search field; delegates to `SearchCapsuleField` (which adapts to `BUISearchField` under BeautifulUI).
    private var searchField: some View {
        SearchCapsuleField(
            prompt: String(localized: "Search Chats [Assistant Sidebar 55c9e4]"),
            text: Bindable(ui).query,
            focused: $searching,
            surface: .chip(height: Theme.Size.avatar),
            iconFont: Theme.Font.secondaryMedium
        )
    }


    // MARK: Unified Sidebar Row Builders

    /// Shared leading glyph column for sidebar rows: scales wide SF Symbols into `Theme.Sidebar.glyph` inside
    /// `Theme.Sidebar.glyphColumn` while routing through `Theme.Icon.image(_:)` for icon-language fidelity.
    func sidebarSymbolGlyph(_ symbol: String, weight: Font.Weight? = nil, tint: Color = .primary) -> some View {
        Theme.Icon.image(symbol)
            .resizable()
            .scaledToFit()
            .fontWeight(weight ?? (isShell ? .medium : .regular))
            .foregroundStyle(tint)
            .scaledFrame(width: Theme.Sidebar.glyph, height: Theme.Sidebar.glyph)
            .scaledFrame(width: Theme.Sidebar.glyphColumn)
    }

    /// Single canonical plain-style sidebar row button shared by `extensionRow`, `tabPlaceRow`, `mainButton`,
    /// and `plainActionWithBadge` so spacing, HIG row height (`Theme.Sidebar.row`), vertical padding, selected shade,
    /// hit shape, and plain button style stay 100% consistent across all four entry points.
    func sidebarButtonRow<Leading: View, Title: View, Trailing: View>(
        selected: Bool = false,
        drawsShade: Bool = true,
        action run: @escaping () -> Void,
        @ViewBuilder leading: () -> Leading,
        @ViewBuilder title: () -> Title,
        @ViewBuilder trailing: () -> Trailing
    ) -> some View {
        Button(action: run) {
            HStack(spacing: Theme.Sidebar.gap) {
                leading()
                title()
                Spacer(minLength: 0)
                trailing()
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Sidebar.rowPadding)
            .scaledFrame(minHeight: Theme.Sidebar.row)
            .background {
                if selected && drawsShade { SidebarSelectedShade() }
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
    }

    /// Single BeautifulUI + plain-style sidebar action row shared by `extensionRow` and `actionWithBadge`.
    @ViewBuilder func sidebarActionRow<Badge: View>(
        _ title: String,
        symbol: String,
        selected: Bool = false,
        iconTint: Color = .primary,
        tintOnDuoRegular: Bool = true,
        run: @escaping () -> Void,
        @ViewBuilder badge: () -> Badge
    ) -> some View {
        if AppStyle.current.usesBeautifulUI {
            BUISidebarRow(title, symbol: Theme.Icon.styled(symbol), isActive: selected, action: run) {
                badge()
            }
        } else {
            let tint = (tintOnDuoRegular && isDuoRegularSidebar) ? (selected ? Theme.accent : iconTint) : Color.primary
            sidebarButtonRow(selected: selected, drawsShade: true, action: run) {
                sidebarSymbolGlyph(symbol, tint: tint)
            } title: {
                Text(title).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
            } trailing: {
                badge()
            }
            .accessibilityAddTraits(selected ? .isSelected : [])
        }
    }

    @ViewBuilder func extensionRow(_ p: ExtensionUIPlace, route: ExtensionNavRoute, run: @escaping () -> Void) -> some View {
        let symbol = ExtensionSlots.icon(p.icon)
        let selected = Self.isExtensionSelected(route, shown: shownPlace)
        sidebarActionRow(p.title, symbol: symbol, selected: selected, tintOnDuoRegular: false, run: run) {
            if let b = p.badge { ExtensionBadgeView(badge: b) }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(p.title)
        .accessibilityValue(p.badge?.text ?? "")
        .accessibilityAddTraits(selected ? [.isButton, .isSelected] : .isButton)
        .accessibilityAction { run() }
        .accessibilityIdentifier("sidebar-extension-\(p.owner)-\(p.id)")
    }

    /// One of those rows: the place's symbol and name, shaded while it is in front.
    func tabPlaceRow(symbol: String, title: String, selected: Bool, id: String,
                     action: @escaping () -> Void) -> some View {
        sidebarButtonRow(selected: selected, drawsShade: true, action: action) {
            ThemedIcon(symbol)
                .font(Theme.Font.body)
                .fontWeight(.medium)
                .foregroundStyle(Color.primary)
                .scaledFrame(width: Theme.Sidebar.glyph, height: Theme.Sidebar.glyph)
                .scaledFrame(width: Theme.Sidebar.glyphColumn)
        } title: {
            Text(title).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
        } trailing: {
            EmptyView()
        }
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier("sidebar-place-" + id) // not the title: the tests run in zh-Hans
    }

    func mainButton(_ main: Session?, key: SessionKey?, selected: Bool, drawsShade: Bool = true,
                    treeCounts: DirectionTree.Counts? = nil, treeRunning: Bool = false,
                    pick: (() -> Void)? = nil) -> some View {
        let running = treeRunning || main?.state == .working
        let counts = treeCounts.flatMap(SidebarConversationTaskPresentation.attentionLabel)
        let state = main.flatMap { stateWord($0, under: treeRunning) } ?? (treeRunning ? AgentState.working.label : nil)
        let backgroundActivity = treeRunning && (main?.state == .needsYou || main?.state == .unread)
            ? AgentState.working.label : nil
        return sidebarButtonRow(selected: selected, drawsShade: drawsShade, action: {
            if let pick { pick() } else if let key { open(key) } else { newConversation() }
        }) {
            if treeCounts != nil || shell?.phoneChats == true {
                PersonaAvatar(size: Theme.Sidebar.glyph)
                    .overlay { if running { WorkingArc(size: Theme.Sidebar.glyphColumn) } }
                    .scaledFrame(width: Theme.Sidebar.glyphColumn)
            } else {
                sidebarSymbolGlyph(Theme.Icon.home)
            }
        } title: {
            Text("Main Chat").font(shell?.phoneChats == true ? Theme.Font.heading : Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
                .layoutPriority(treeCounts == nil ? 0 : 1)
            if shell?.phoneChats == true, selected { ThemedIcon(Theme.Icon.done).foregroundStyle(Theme.accent) }
        } trailing: {
            if let treeCounts, let counts {
                SidebarConversationAttention(counts: treeCounts, label: counts)
            }
            if let main, treeCounts == nil || main.state == .unread || (main.state == .needsYou && counts == nil) {
                RowStateMark(state: main.state)
            }
        }
        .accessibilityLabel([String(localized: "Main Chat"), counts, state, backgroundActivity].compactMap { $0 }
            .joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label")))
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier("sidebar-main")
        .disabled(key == nil && model.assistantConfig == nil)
        .contextMenu {
            let menuLayout = ConversationMenuLayout(model.hub)
            if let key {
                // Manual mark as read (#7356): an Unread conversation is read from its row, as from its chat's More menu
                if menuLayout.shows(.markRead,
                                    available: model.manualRead(in: key.group) && main?.state == .unread) {
                    Button { model.markSeen(key) } label: { Label("Mark as Read", systemImage: Theme.Icon.success) }
                }
                MainConversationMenu(key: key, menuLayout: menuLayout) // Compact context, New Main Chat… (#1762)
                Button {
                    UIPasteboard.general.string = key.sessionID
                    model.toast = Toast(String(localized: "Session ID Copied"), style: .success)
                } label: { Label("Copy Session ID [Assistant Sidebar f24fb3]", systemImage: Theme.Icon.id) }
                Button {
                    UIPasteboard.general.string = ChatTrace.shared.text(key) // structure only, to paste into a report
                    model.toast = Toast(String(localized: "Diagnostics copied"), style: .success)
                } label: { Label("Copy Diagnostics", systemImage: Theme.Icon.diagnostics) }
                if let main, main.status.isLive {
                    Button(role: .destructive) { ui.ending = main } label: { Label("End…", systemImage: Theme.Icon.end) }
                }
            }
        }
    }

    /// A place to go; `place`: what it shows beside the Sidebar layout's sidebar, its row shaded while it does.
    @ViewBuilder func action(_ title: String, _ symbol: String, id: String? = nil, count: Int? = nil,
                             badgeLook: CountBadge.Look = .neutral, place: ShellPage? = nil,
                             iconTint: Color = .primary,
                             run: @escaping () -> Void) -> some View {
        let selected = place != nil && place == shownPlace
        actionWithBadge(title, symbol, id: id, selected: selected, iconTint: iconTint, run: run) {
            if let count, count > 0 { CountBadge(count: count, look: badgeLook) }
        }
    }

    @ViewBuilder func actionWithBadge<Badge: View>(_ title: String, _ symbol: String, id: String? = nil,
                                                   selected: Bool = false, iconTint: Color = .primary,
                                                   run: @escaping () -> Void,
                                                   @ViewBuilder badge: () -> Badge) -> some View {
        sidebarActionRow(title, symbol: symbol, selected: selected, iconTint: iconTint, tintOnDuoRegular: true, run: run, badge: badge)
            .accessibilityIdentifier(id ?? "sidebar-" + title)
    }

    func plainAction(_ title: String, _ symbol: String, id: String? = nil, count: Int? = nil,
                     badgeLook: CountBadge.Look, selected: Bool = false, iconTint: Color = .primary,
                     run: @escaping () -> Void) -> some View {
        plainActionWithBadge(title, symbol, id: id, selected: selected, iconTint: iconTint, run: run) {
            if let count, count > 0 { CountBadge(count: count, look: badgeLook) }
        }
    }

    func plainActionWithBadge<Badge: View>(_ title: String, _ symbol: String, id: String? = nil,
                                           selected: Bool = false, iconTint: Color = .primary,
                                           run: @escaping () -> Void,
                                           @ViewBuilder badge: () -> Badge) -> some View {
        let tint = isDuoRegularSidebar ? (selected ? Theme.accent : iconTint) : Color.primary
        return sidebarButtonRow(selected: selected, drawsShade: true, action: run) {
            sidebarSymbolGlyph(symbol, tint: tint)
        } title: {
            Text(title).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
        } trailing: {
            badge()
        }
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier(id ?? "sidebar-" + title)
    }

    // MARK: Conversations

    @ViewBuilder private func conversations(_ all: [Session], archived: Int) -> some View {
        // The leader conversations are the Directions group, in the hub's order, under each direction's name
        // (docs/assistant/unified-entry.md "Leader conversations"); then Recent, the newest few of the other chats,
        // whoever opened them (#4873, #5195), under Waiting for You (#28606); everything else is one tap away in All Chats
        // (#4331). One function lists them, which Forward To lists Persona's chats by too (#28723).
        let tree = model.sidebarConversationTree
        let filed = shownFilings
        let chats = AssistantSidebarGroups.chats(all, model: model, tasks: taskChats.known(on: model.api), open: attentionOpen,
                                                 filedChats: filed.chats, keeps: filed.moving.union(current.map { [$0] } ?? []),
                                                 includeGroups: true)
        let directions = chats.directions
        if !directions.isEmpty {
            let directionIDs = directions.map(\.id)
            let canReorderDirections = directions.count > 1
            if isDuoRegularSidebar {
                Button {
                    withAnimation(Theme.Motion.state) { directionsFolded.toggle() }
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        Text(String(localized: "Pinned [Conversation Pins]"))
                            .font(Theme.Font.caption)
                            .foregroundStyle(Color.primary.opacity(0.72))
                        DisclosureChevron(open: !directionsFolded)
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                        Spacer(minLength: 0)
                    }
                    .padding(.leading, Theme.Space.s)
                    .padding(.top, Theme.Space.s)
                    .padding(.bottom, Theme.Space.xs)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("sidebar-directions-fold")
            } else {
                heading(String(localized: "Directions [Conversation Pins]")) { EmptyView() }
            }
            // Each tappable direction folds open to its to-dos (#4352). A targetless outside direction is deliberately
            // plain content: no button, disclosure, conversation menu or swipe (#8236). The secretary group has no row.
            if !isDuoRegularSidebar || !directionsFolded {
                ForEach(directions) { entry in
                    let selected: Bool = {
                        if isDuoRegularSidebar {
                            if shownDirectionID == entry.id { return true }
                            guard shownPlace == nil, shownTodoID == nil, shownAgentKey == nil, shownDirectionID == nil else { return false }
                        }
                        return entry.session.map { $0.key == current }
                            ?? entry.target.map { model.inHub($0) == current } ?? false
                    }()
                    let name = model.directionNames[entry.id] ?? entry.session?.title ?? entry.outside?.name ?? ""
                    AssistantSidebarDirection(
                        direction: entry.canDisclose ? model.directionTree?.leader(entry.id) : nil,
                        id: entry.id, name: name, isShell: isShell, openAgent: openDirectionAgent,
                        selected: selected, selectedFill: Self.selectedFill, lead: entry.session?.key,
                        canMove: canReorderDirections,
                        regularTreeStyle: isDuoRegularSidebar,
                        activeTodoID: isDuoRegularSidebar ? shownTodoID : nil,
                        activeAgentKey: isDuoRegularSidebar ? shownAgentKey : nil,
                        openTodo: isDuoRegularSidebar ? openDirectionTodo : nil,
                        openTaskAgent: isDuoRegularSidebar ? openDirectionTaskAgent : nil) { shades in
                        if let session = entry.session {
                            row(session, named: model.directionNames[entry.id], drawsShade: shades,
                                leaderOrder: canReorderDirections ? directionIDs : nil)
                        } else {
                            outsideRow(entry, named: name, selected: selected, drawsShade: shades)
                        }
                    }
                }
                .onMove { model.moveLeader(in: directionIDs, from: $0, to: $1) }
            }
        }
        // Pinned conversations sit directly after Main (orthogonal mode) or after Directions (legacy mode), hidden when empty (#31269, #32533).
        pinnedSection(chats.pinned, outside: chats.pinnedOutside, tree: tree).stackSegment()
        // Colored conversation tag groups (`ConversationGroups`, aligned with Web `SidebarTagGroups.tsx`, #45539).
        if !chats.groups.isEmpty {
            tagGroupsSection(chats.groups, tree: tree).stackSegment()
        }
        let sections = chats.sections
        // A segment of its own (#28975): unoptimized, every slot of the list's chain above holds a copy of what is here,
        // and this section put the sidebar and the shell over their stack ceilings (`MainPagesStackTests`).
        waitingSection(sections, tree: tree).stackSegment()
        let showsRecent = !sections.recent.isEmpty || sections.foldAt == .recent
        if showsRecent {
            recentHeading(sections.recent, fold: sections.foldAt == .recent ? sections.folded : nil, tree: tree)
        }
        // The Tab Bar layout's drawer ends the chats with View All Chats, as the web's sidebar does (#25970), and the
        // archived ones are All Chats' Archived filter there, as on the web; the other layouts keep their All Chats row
        // and their Archived row.
        if tabDrawer {
            viewAllChatsRow
        } else {
            if isShell, showsRecent {
                VStack { Divider() }.padding(.horizontal, Theme.Space.m).padding(.vertical, Theme.Space.s)
            }
            allChatsRow
            archivedRow(archived)
        }
    }

    /// Renders colored collapsible conversation tag groups (`ConversationGroups`, aligned with Web `SidebarTagGroups.tsx`).
    @ViewBuilder private func tagGroupsSection(_ groups: [ConversationGroups.Section], tree: DirectionTree?) -> some View {
        ForEach(groups) { section in
            let folded = ui.foldedTagGroups.contains(section.id)
            let tint = Self.tagGroupColor(section.group.color)
            Button {
                withAnimation(Theme.Motion.layout) {
                    if folded { ui.foldedTagGroups.remove(section.id) } else { ui.foldedTagGroups.insert(section.id) }
                }
            } label: {
                HStack(spacing: Theme.Space.s) {
                    Circle()
                        .fill(tint)
                        .frame(width: Theme.Size.dot, height: Theme.Size.dot)
                    Text(section.group.tag)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                    Spacer(minLength: Theme.Space.xs)
                    if !section.sessions.isEmpty {
                        Text("\(section.sessions.count)")
                            .font(Theme.Font.caption)
                            .monospacedDigit()
                            .foregroundStyle(.secondary)
                    }
                    ThemedIcon(folded ? Theme.Icon.disclosure : Theme.Icon.collapse)
                        .font(Theme.Font.label)
                        .foregroundStyle(.tertiary)
                }
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Space.xs)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("sidebar-tag-group-\(section.group.tag)")
            if !folded {
                ForEach(section.sessions) { session in
                    conversationRow(session, tree: tree)
                }
            }
        }
    }

    private static func tagGroupColor(_ name: String) -> Color {
        switch name.lowercased() {
        case "blue": Theme.Hue.blue
        case "green": Theme.Hue.green
        case "amber": Theme.Hue.amber
        case "orange": Theme.Hue.orange
        case "pink": Theme.Hue.pink
        case "purple": Theme.Hue.purple
        case "teal": Theme.Hue.teal
        default: Theme.Hue.gray
        }
    }

    /// Read the live value here so a changed total does not rebuild the conversation list.
    struct SidebarChatTotal: View {
        @Environment(AppModel.self) private var model

        var body: some View {
            if let count = model.sidebarUnarchivedChatCount {
                Text(count, format: .number)
                    .font(Theme.Font.caption)
                    .monospacedDigit()
                    .foregroundStyle(Color.secondary)
                    .lineLimit(1)
                    .fixedSize()
            }
        }
    }

    /// View All Chats under the chats, in the Tab Bar layout's drawer (#25970, the owner: as the web's sidebar ends
    /// its Persona chats, `SidebarFooterLink`): the words and a chevron after them, in the Recent heading's size and
    /// color. It stays while Recent is folded or empty, so every chat is always one tap away (on the heading, as
    /// #24480 had it, All went with an empty Recent). Older hubs omit the total (#26180).
    private var viewAllChatsRow: some View {
        Button { ui.autoList = AutoConversationsRoute(source: nil) } label: {
            HStack(spacing: Theme.Space.xxs) {
                Text("View All Chats [Assistant Sidebar 25970]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(Color.secondary)
                    .lineLimit(1)
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.captionStrong).foregroundStyle(Color.secondary)
                Spacer(minLength: 0)
                SidebarChatTotal()
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Sidebar.rowPadding)
            .scaledFrame(minHeight: Theme.Sidebar.row)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("sidebar-all-chats")
    }

    /// All Chats (#4331): the full list with its filters and search (`AutoConversationsView`). It works on every hub
    /// (its rows come from the conversations the app already has); a hub that predates the origins only lacks the
    /// source filters there.
    private var allChatsRow: some View {
        Button { ui.autoList = AutoConversationsRoute(source: nil) } label: {
            HStack(spacing: Theme.Space.m) {
                if !isShell {
                    ThemedIcon(Theme.Icon.list).font(Theme.Font.label).foregroundStyle(.secondary)
                        .scaledFrame(width: Theme.Sidebar.mark, height: Theme.Sidebar.mark)
                }
                Text("All Chats").font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
                Spacer(minLength: Theme.Space.xs)
                if isDuoRegularSidebar {
                    SidebarChatTotal()
                }
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
                    .sidebarTrailingSlot(isShell)
            }
            .padding(.leading, Theme.Space.m)
            .padding(.trailing, isShell ? 0 : Theme.Space.m)
            .padding(.vertical, Theme.Sidebar.rowPadding)
            .scaledFrame(minHeight: Theme.Sidebar.row)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("sidebar-all-chats")
    }

    /// Archived (N) at the end of the list when there are any: where swiped-away conversations are.
    @ViewBuilder private func archivedRow(_ n: Int) -> some View {
        if n > 0 {
            Button { ui.showArchived = true } label: {
                Group {
                    if isShell {
                        HStack {
                            Text("Archived")
                            Spacer(minLength: Theme.Space.xs)
                            Text(n, format: .number).monospacedDigit().sidebarTrailingSlot()
                        }
                    } else {
                        Label("Archived (\(n))", systemImage: Theme.Icon.archive)
                    }
                }
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .padding(.leading, Theme.Space.m)
                .padding(.trailing, isShell ? 0 : Theme.Space.m)
                .padding(.vertical, Theme.Space.m)
                .frame(maxWidth: .infinity, alignment: .leading)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("sidebar-archived")
        }
    }

    /// The search's rows: the local matches, and once the manager answers, its results first (archived chats too).
    private func searchRows(_ all: [Session]) -> [AssistantSearchMerge.Row] {
        let local = AssistantSidebarSearch.filter(all, ui.query, names: model.directionNames)
        guard let answer = ui.chatSearch.answer(for: ui.query) else { return local.map { AssistantSearchMerge.Row(session: $0) } }
        return AssistantSearchMerge.rows(local: local, answer: answer, known: all + model.archivedConversations)
    }

    @ViewBuilder private func results(_ hits: [AssistantSearchMerge.Row], inHistory: Bool = false) -> some View {
        if hits.isEmpty {
            VStack(spacing: Theme.Space.sm) {
                ThemedIcon(Theme.Icon.search).font(Theme.Font.title).foregroundStyle(.tertiary)
                Text("No Results for “\(ui.query)”").font(Theme.Font.secondary).foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity)
            .padding(.top, 40)
        } else {
            heading(String(localized: "\(hits.count) Chats [Assistant Sidebar a72a2a]")) { EmptyView() }
            if ui.chatSearch.answer(for: ui.query)?.partial == true {
                Text("Still going through older chats; some may not show yet.")
                    .font(Theme.Font.label).foregroundStyle(.secondary)
                    .padding(.horizontal, Theme.Space.m)
                    .accessibilityIdentifier("sidebar-search-partial")
            }
            ForEach(hits) { r in
                let id = r.session.sessionID
                let section: HistorySection? = inHistory ? (model.isConversationPinned(id) ? .pinned : .chats) : nil
                row(r.session, named: model.directionNames[id], said: r.hit, historySection: section)
            }
        }
    }

    /// A section's name, small and gray, with its ⋯ menu on the right when it has one.
    @ViewBuilder func heading<Menu: View>(_ text: String, @ViewBuilder menu: () -> Menu) -> some View {
        if AppStyle.current.usesBeautifulUI {
            let items = menu()
            BUISidebarHeading(text) {
                if !HeadingMenu.isEmpty(items) {
                    SwiftUI.Menu { items } label: {
                        ThemedIcon(Theme.Icon.more).font(Theme.Font.captionStrong)
                            .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.wellXS)
                            .contentShape(.rect)
                    }
                    .tint(Color.secondary)
                    .labelOnlyMenu()
                    .accessibilityLabel(String(localized: "More actions for \(text) [Assistant Sidebar f357af]"))
                }
            }
            .scaledFrame(minHeight: HeadingMenu.minHeight(Menu.self))
            .padding(.top, Theme.Space.l)
            .padding(.bottom, Theme.Space.xs)
        } else {
            plainHeading(text, menu: menu)
        }
    }

    private func plainHeading<Menu: View>(_ text: String, @ViewBuilder menu: () -> Menu) -> some View {
        let items = menu()
        return HStack {
            Text(text).font(Theme.Font.caption).foregroundStyle(Color.secondary).accessibilityAddTraits(.isHeader)
            Spacer(minLength: 0)
            if !HeadingMenu.isEmpty(items) {
                SwiftUI.Menu { items } label: {
                    ThemedIcon(Theme.Icon.more).font(Theme.Font.captionStrong).foregroundStyle(.tertiary)
                        .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.wellXS)
                        .contentShape(.rect)
                }
                .tint(Color.secondary) // a gray ⋯, not the accent
                .labelOnlyMenu()
                .accessibilityLabel(String(localized: "More actions for \(text) [Assistant Sidebar f357af]"))
            }
        }
        .scaledFrame(minHeight: HeadingMenu.minHeight(Menu.self))
        .padding(.leading, Theme.Space.m)
        .padding(.top, Theme.Space.l)
        .padding(.bottom, Theme.Space.xs)
    }

    /// Pinned conversations (#31269, #32533): ordered newest-pinned-first by the hub, hidden when empty or unsupported.
    /// In orthogonal mode, also hosts pinned conversation-backed directions and outside directions.
    @ViewBuilder private func pinnedSection(
        _ pinned: [Session], outside: [AssistantSidebarGroups.DirectionEntry] = [], tree: DirectionTree?
    ) -> some View {
        if !pinned.isEmpty || !outside.isEmpty {
            heading(String(localized: "Pinned [Conversation Pins]")) { EmptyView() }
            ForEach(pinned) { conversationRow($0, tree: tree) }
            ForEach(outside) { entry in
                let selected = entry.target.map { model.inHub($0) == current } ?? false
                let name = model.directionNames[entry.id] ?? entry.outside?.name ?? ""
                AssistantSidebarDirection(
                    direction: entry.canDisclose ? model.directionTree?.leader(entry.id) : nil,
                    id: entry.id, name: name, isShell: isShell, openAgent: openDirectionAgent,
                    selected: selected, selectedFill: Self.selectedFill, lead: nil, canMove: false,
                    regularTreeStyle: isDuoRegularSidebar,
                    activeTodoID: isDuoRegularSidebar ? shownTodoID : nil,
                    activeAgentKey: isDuoRegularSidebar ? shownAgentKey : nil,
                    openTodo: isDuoRegularSidebar ? openDirectionTodo : nil,
                    openTaskAgent: isDuoRegularSidebar ? openDirectionTaskAgent : nil) { shades in
                    outsideRow(entry, named: name, selected: selected, drawsShade: shades)
                }
            }
        }
    }

    /// Waiting for You above Recent (#28606, as the web's sidebar has it): every chat waiting on you, none taking one of
    /// Recent's places; the running and unread ones stay in Recent. Where a waiting row is drawn follows its state, so its
    /// menu does not move it up or down (no `among`). The limit's fold row ends it when the limit reaches into it.
    @ViewBuilder private func waitingSection(_ sections: AssistantSidebarGroups.Sections, tree: DirectionTree?) -> some View {
        if !sections.waiting.isEmpty {
            heading(AssistantSidebarGroups.Attention.waitingTitle) { EmptyView() }
            ForEach(sections.waiting) { conversationRow($0, tree: tree) }
            if sections.foldAt == .waiting {
                AttentionFoldRow(folded: sections.folded, open: $attentionOpen)
            }
        }
    }

    /// The Recent heading and its rows (#6228): the heading folds them, like the web's and Android's, and the choice is
    /// kept on this device. The open conversation's row still shows while folded, so folding never hides where a
    /// message lands. A row pressed and held lifts and moves to another place in Recent (#23285): the system's reorder,
    /// which a long press shares with the row's menu (the menu comes up; a finger that moves on drags the row instead).
    /// `fold`: what the limit folds away, when its row ends Recent (#28606).
    @ViewBuilder private func recentHeading(_ recent: [Session], fold: [AssistantSidebarGroups.Attention: Int]?,
                                           tree: DirectionTree?) -> some View {
        let holdsCurrent = current.map { key in recent.contains { $0.key == key } } ?? false
        let open = !recentFolded || holdsCurrent
        Button {
            withAnimation(Theme.Motion.state) { recentFolded.toggle() }
            Haptics.tap()
        } label: {
            HStack {
                Text("Recent").font(Theme.Font.caption).foregroundStyle(Color.secondary).lineLimit(1)
                // The Tab Bar layout's drawer keeps the fold's chevron by the name, as the web's Recent does (#24480);
                // the heading still folds from anywhere across the row.
                if !tabDrawer { Spacer(minLength: 0) }
                DisclosureChevron(open: open)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.accent)
                    .sidebarTrailingSlot(isShell && !tabDrawer)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.leading, Theme.Space.m)
            .padding(.top, Theme.Space.l)
            .padding(.bottom, Theme.Space.xs)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(String(localized: "Recent"))
        .accessibilityValue(open ? String(localized: "Expanded") : String(localized: "Collapsed [Assistant Sidebar e64447]"))
        .accessibilityAction(named: open ? String(localized: "Collapse") : String(localized: "Expand")) {
            withAnimation(Theme.Motion.state) { recentFolded.toggle() }
        }
        .accessibilityIdentifier("sidebar-recent-fold")
        if open {
            let shown = recent.map(\.sessionID)
            ForEach(recent) { conversationRow($0, among: shown, tree: tree) }
                .onMove { model.moveConversation(in: shown, from: $0, to: $1) }
            if let fold {
                AttentionFoldRow(folded: fold, open: $attentionOpen)
            }
        }
    }

    @ViewBuilder private func conversationRow(_ session: Session, among: [String]? = nil, tree: DirectionTree?) -> some View {
        if model.conversationPinsOrthogonal && model.assistantLeaders.contains(session.sessionID) {
            let directionName = model.directionNames[session.sessionID]
            let displayName = directionName.flatMap { $0.isEmpty ? nil : $0 } ?? session.displayTitle
            let isRowSelected: Bool = {
                if isDuoRegularSidebar {
                    if shownDirectionID == session.sessionID { return true }
                    guard shownPlace == nil, shownTodoID == nil, shownAgentKey == nil, shownDirectionID == nil else { return false }
                }
                return session.key == current
            }()
            AssistantSidebarDirection(
                direction: model.directionTree?.leader(session.sessionID),
                id: session.sessionID,
                name: displayName,
                isShell: isShell,
                openAgent: openDirectionAgent,
                selected: isRowSelected,
                selectedFill: Self.selectedFill,
                lead: session.key,
                canMove: among != nil,
                home: .pinned,
                regularTreeStyle: isDuoRegularSidebar,
                activeTodoID: isDuoRegularSidebar ? shownTodoID : nil,
                activeAgentKey: isDuoRegularSidebar ? shownAgentKey : nil,
                openTodo: isDuoRegularSidebar ? openDirectionTodo : nil,
                openTaskAgent: isDuoRegularSidebar ? openDirectionTaskAgent : nil
            ) { shades in
                row(session, named: directionName, drawsShade: shades, among: among)
            }
        } else if let node = tree?.conversation(session.sessionID) {
            let shown = SidebarConversationTaskPresentation.hasChildren(node) ? node : nil
            AssistantSidebarDirection(direction: shown, id: node.id, name: session.displayTitle, isShell: isShell,
                                      openAgent: openDirectionAgent, selected: session.key == current,
                                      selectedFill: Self.selectedFill, canMove: among != nil, home: .conversation,
                                      openChat: open,
                                      regularTreeStyle: isDuoRegularSidebar,
                                      activeTodoID: isDuoRegularSidebar ? shownTodoID : nil,
                                      activeAgentKey: isDuoRegularSidebar ? shownAgentKey : nil,
                                      openTodo: isDuoRegularSidebar ? openDirectionTodo : nil,
                                      openTaskAgent: isDuoRegularSidebar ? openDirectionTaskAgent : nil) { shades in
                row(session, drawsShade: shades, among: among, conversationNode: node)
            }
        } else {
            row(session, among: among)
        }
    }

    /// A conversation's title on one line. A 「1101 | 修复 | 主题」 title (docs/assistant/assistant.md「Chat titles」) has its day and
    /// kind in the secondary color: the topic is what the eye finds, and what a narrow drawer cuts at the end.
    @ViewBuilder private func titleText(_ title: String, named: Bool) -> some View {
        if named, let t = ConversationTitle(title) {
            Text("\(Text(t.head).foregroundStyle(Color.secondary))\(t.topic)")
                .font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
        } else {
            Text(title).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
        }
    }

    /// A conversation: a round mark (Persona's face for the main one), its title on one line, its state on the right.
    /// `named`: a direction's name, shown instead of its leader conversation's title.
    /// `drawsShade` false: a direction's row with its fold chevron beside it, which draws the shade across both (#4352).
    /// `said`: the message a search found it by (#6284), shown under its title and opened at.
    /// `among`: the ids of the list the user can arrange it in (Recent, #23285): its menu moves it up and down there.
    /// `leaderOrder`: the visible pinned direction ids (#26887): its menu moves it up and down among Directions.
    func row(_ s: Session, named: String? = nil, drawsShade: Bool = true, said: AssistantSearchAnswer.Hit? = nil,
                     among: [String]? = nil, leaderOrder: [String]? = nil,
                     conversationNode: DirectionTree.Direction? = nil, historySection: HistorySection? = nil) -> some View {
        let selected = s.key == current
        let isMain = s.key == model.assistantMain
        // The main conversation and the hub's built-in background supervisor (#5083) stay: no Archive, Pin or End.
        let builtIn = model.isBackgroundSupervisor(s.sessionID)
        let kept = isMain || builtIn
        // Both entry points use the same captured target. A request that has gone stale never
        // falls back to the session the row happened to represent when the gesture began.
        let target = kept && historySection != nil ? nil : commandTarget(s, in: historySection)
        let menuLayout = ConversationMenuLayout(model.hub)
        let archiveVisible = menuLayout.shows(.archive)
        let hasTrailingSwipe = historySection == .pinned ? target != nil : archiveVisible
        let archive = Group {
            if !kept, let target, archiveVisible {
                Self.row(for: .archive(model, current: target))
            }
        }
        let title = isMain ? String(localized: "Main Chat") : named ?? (s.title.isEmpty || s.title == "Claude Code" ? String(localized: "New Chat [Quick Actions ea4b29]") : s.title)
        let preview = s.lastText.map { Fmt.plain($0).replacingOccurrences(of: "\n", with: " ") } ?? ""
        let isDirection = model.assistantLeaders.contains(s.sessionID)
        let direction = isDirection ? model.directionTree?.leader(s.sessionID) : nil
        let conversationCounts = conversationNode.map(SidebarConversationTaskPresentation.countsWithLooseRequests)
        let regularDirectionCounts = (isDuoRegularSidebar && isDirection && !isMain)
            ? direction.flatMap { DirectionTreeRegularPresentation.countsSummary($0.counts) }
            : nil
        let counts = conversationCounts.flatMap(SidebarConversationTaskPresentation.attentionLabel)
            ?? regularDirectionCounts
            ?? direction?.counts.label
        // One activity mark for the whole row (#6230): it spins whether this conversation runs its own turn or anything
        // under it runs (the tree's `running`, an Agent at work, #6626); the row's own needs-you / unread dot still takes
        // precedence. It is the only way the row says so: no "N working" beside it.
        let leadWorking = conversationNode?.running ?? direction?.running ?? false
        let backgroundActivity = conversationNode?.running == true && (s.state == .needsYou || s.state == .unread)
            ? AgentState.working.label : nil
        // What opened it when Persona did (#5195): the rule All Chats' filters use, so its mark and its filter agree. One
        // an extension opened is marked with that extension's own icon when it can be (#10358).
        let source = isMain ? nil : AutoConversations.source(of: s, tasks: taskChats.known(on: model.api))
        let opener = ConversationOpener.of(s)
        return Button {
            if let said { model.messageJump = MessageJump(key: s.key, item: said.itemID) }
            open(s.key)
        } label: {
            HStack(spacing: Theme.Space.m) {
                // The shell's list is ChatGPT's: titles only, all in one column (the marks made it busy); the main
                // conversation (only in search results here) keeps its symbol, as its first row has it (#9973).
                if isMain {
                    ThemedIcon(Theme.Icon.home).font(Theme.Font.body).foregroundStyle(.secondary)
                        .scaledFrame(width: isShell ? Theme.Sidebar.glyphColumn : Theme.Sidebar.mark)
                } else if isDuoRegularSidebar && isDirection {
                    Circle()
                        .fill(leadWorking ? StatusPalette.working.dot : (s.state == .needsYou ? StatusPalette.needsYou.dot : Color.secondary.opacity(0.65)))
                        .frame(width: Theme.Size.dot, height: Theme.Size.dot)
                } else if isShell {
                    EmptyView()
                } else {
                    ConversationMark(id: s.sessionID)
                }
                if let said {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        titleText(title, named: !isMain)
                        SearchSaidLine(hit: said)
                            .accessibilityIdentifier("sidebar-search-said")
                    }
                } else {
                    titleText(title, named: !isMain)
                        .layoutPriority(conversationNode == nil ? 0 : 1)
                }
                ConversationSourceMark(source: source, channels: s.channels, opener: opener) // what opened it, or its latest message's channel
                Spacer(minLength: Theme.Space.xs)
                // What waits on you under a direction ("N need you", #4331); what runs is the mark after it (#6626).
                if let conversationCounts {
                    if let counts {
                        SidebarConversationAttention(counts: conversationCounts, label: counts)
                    }
                    if leadWorking || s.state == .working { WorkingArc() }
                    if RowStateMark.dot(s.state) != nil { RowStateMark(state: s.state) }
                } else {
                    directionStatus(counts, state: s.state, running: leadWorking)
                }
                if isDuoRegularSidebar && isDirection && !isMain {
                    ThemedIcon(Theme.Icon.more)
                        .font(Theme.Font.label)
                        .foregroundStyle(.tertiary)
                }
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Sidebar.rowPadding)
            .scaledFrame(minHeight: Theme.Sidebar.row)
            .background {
                if selected && drawsShade {
                    SidebarSelectedShade()
                }
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .tag(s.key)
        // a row a search found by a message says the manager's whole snippet in the last message's place (#6284)
        .sourceLabel([title,
                      counts, isMain && s.title != title ? s.title : nil], source: source, opener: opener,
                     [stateWord(s, under: leadWorking), backgroundActivity, said?.snippet ?? (preview.isEmpty ? nil : preview)],
                     separator: String(localized: ", ", comment: "Separator between parts of an accessibility label"))
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier(isMain ? "sidebar-main" : "sidebar-conversation")
        .swipeActions(edge: .trailing, allowsFullSwipe: true) {
            // The section owns the swipe. A pin that cannot be changed must never expose Archive.
            if historySection == .pinned {
                if let target {
                    let request = ConversationRoleMenuItems.PinRequest(wasPinned: true, unpinID: "sidebar-history-unpin", current: target)
                    ConversationRoleMenuItems(session: s, request: request).tint(Theme.accent)
                }
            } else if archiveVisible {
                archive.tint(Theme.accent)
            }
        }
        .background { if !kept && hasTrailingSwipe { SwipeRowMark() } } // the drawer leaves a drag to the left on it to the row
        .moveDisabled(kept) // the main conversation and the background supervisor keep their places (#23285)
        .modifier(SidebarRowMenu(arranges: among != nil || leaderOrder != nil, menu: {
            if menuLayout.shows(.markRead,
                                available: model.manualRead(in: s.key.group) && s.state == .unread) {
                Button { model.markSeen(s.key) } label: { Label("Mark as Read", systemImage: Theme.Icon.success) }
            }
            if isMain { MainConversationMenu(key: s.key, menuLayout: menuLayout) } // Compact context, New Main Chat… (#1762)
            if !kept {
                if let historySection {
                    // A stale menu must not silently switch to the regular sidebar's legacy action.
                    if let target {
                        let request = ConversationRoleMenuItems.PinRequest(wasPinned: historySection == .pinned, current: target)
                        ConversationRoleMenuItems(session: s, request: request)
                    }
                } else {
                    ConversationRoleMenuItems(session: s)
                }
                if let target {
                    let request: ConversationGroupRequest? = historySection == nil ? nil : historyGroupRequest(s, current: target)
                    ConversationGroupMenuItems(session: s, tasks: taskChats.known(on: model.api), historyRequest: request) {
                        ui.creatingGroupFor = $0
                    }
                }
            }
            if !isMain, let target {
                let canRename = historySection == nil || s.canRename
                if menuLayout.shows(.rename, available: canRename) {
                    Self.row(for: .rename(Bindable(ui).renaming, current: {
                        guard let current = target(), historySection == nil || current.canRename else { return nil }
                        return current
                    }))
                }
                if archiveVisible {
                    archive
                }
            }
            if !kept, let among { ConversationOrderMenu(id: s.sessionID, shown: among) }
            if !kept, let leaderOrder { LeaderOrderMenu(id: s.sessionID, shown: leaderOrder) }
            Button {
                UIPasteboard.general.string = s.sessionID
                model.toast = Toast(String(localized: "Session ID Copied"), style: .success)
            } label: { Label("Copy Session ID [Assistant Sidebar f24fb3]", systemImage: Theme.Icon.id) }
            Button {
                UIPasteboard.general.string = ChatTrace.shared.text(s.key) // structure only, to paste into a report
                model.toast = Toast(String(localized: "Diagnostics copied"), style: .success)
            } label: { Label("Copy Diagnostics", systemImage: Theme.Icon.diagnostics) }
            if s.status.isLive, !builtIn {
                Button(role: .destructive) { ui.ending = s } label: { Label("End…", systemImage: Theme.Icon.end) }
            }
            if menuLayout.shows(.delete, available: model.canDeleteAssistantConversation(s)) {
                Button(role: .destructive) {
                    ui.deleting.requestConfirmation(for: s, canDelete: true)
                } label: {
                    Label(ConversationDeleteText.menuTitle, systemImage: Theme.Icon.delete)
                }
                .accessibilityIdentifier("sidebar-conversation-delete")
            }
        }, preview: {
            // The long-press preview: what it last said (the row itself shows only the title).
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                Text(title).font(Theme.Font.heading).lineLimit(2)
                if !preview.isEmpty { Text(preview).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(6) }
                Text(WhenText.text(of: s.updatedAt)).font(Theme.Font.label).foregroundStyle(.tertiary)
            }
            .padding(Theme.Space.l)
            .frame(width: Theme.Size.box280, alignment: .leading)
        }))
    }

    /// The direction status shared by conversation-backed and outside rows. `state` is the row's own conversation state;
    /// an outside row passes idle so its bound Agent's state never replaces the tree's running value (#8236).
    @ViewBuilder private func directionStatus(_ counts: String?, state: AgentState, running: Bool) -> some View {
        if let counts {
            Text(counts).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
        }
        RowStateMark(state: state, working: running)
    }

    /// An outside reporting direction. Its label deliberately reuses the conversation row's mark, title, metrics and
    /// status, but none of `row`'s conversation tag, preview, menu or swipe actions. Only a complete Agent target gets
    /// a button; targetless content has no button trait and tapping it does nothing.
    @ViewBuilder private func outsideRow(
        _ entry: AssistantSidebarGroups.DirectionEntry, named: String, selected: Bool, drawsShade: Bool
    ) -> some View {
        if let target = entry.target {
            Button {
                drawer?.close()
                openTodoAgentChat(model.inHub(target), in: model)
            } label: {
                outsideLabel(entry, named: named, selected: selected, drawsShade: drawsShade)
            }
            .buttonStyle(.plain)
            .contentShape(.rect)
            .accessibilityAddTraits(selected ? .isSelected : [])
            .accessibilityIdentifier("sidebar-outside-direction")
        } else {
            outsideLabel(entry, named: named, selected: false, drawsShade: false)
        }
    }

    private func outsideLabel(
        _ entry: AssistantSidebarGroups.DirectionEntry, named: String, selected: Bool, drawsShade: Bool
    ) -> some View {
        let counts = entry.outside?.counts.label
        let running = entry.outside?.running ?? false
        return HStack(spacing: Theme.Space.m) {
            if !isShell { ConversationMark(id: entry.id) }
            titleText(named, named: true)
            Spacer(minLength: Theme.Space.xs)
            directionStatus(counts, state: .idle, running: running)
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Sidebar.rowPadding)
        .scaledFrame(minHeight: Theme.Sidebar.row)
        .background {
            if selected && drawsShade { SidebarSelectedShade() }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel([named, counts, running ? AgentState.working.label : nil]
            .compactMap { $0 }.joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label")))
        .accessibilityIdentifier("sidebar-outside-direction")
    }

    /// The row's state as VoiceOver says it: its mark's (`RowStateMark`), so a lead that spins for what runs under it
    /// (`under`) says Working too.
    private func stateWord(_ s: Session, under: Bool = false) -> String? {
        switch s.state {
        case .working: s.isBackgroundWorking || s.waitsInBackground ? s.stateLabel : s.state.label
        case .needsYou, .unread: s.state.label
        default: under ? AgentState.working.label : s.updatedAt.map { WhenText.text(of: $0) }
        }
    }


    // MARK: Foot: Persona, Settings

    var machineID: String { model.assistantConfig?.machineID ?? model.hubMachineID }

    /// Fixed outside the list so the drawer's keyboard inset lifts the field and leaves the results above it.
    var phoneDrawerFooter: some View {
        HStack(spacing: Theme.Space.xs) {
            if let openSettings {
                footButton(Theme.Icon.settings, label: String(localized: "Settings"), id: "sidebar-settings") {
                    searching = false
                    openSettings()
                }
                .overlay(alignment: .topTrailing) { if onOpenExtension == nil { ExtensionSettingsBadge() } }
            }
            drawerSearch
            footButton(Theme.Icon.compose, label: String(localized: "New Chat [Quick Actions ea4b29]"),
                       id: "sidebar-new", ink: Theme.accent, action: newConversation)
        }
        .padding(Theme.Space.xs)
        .surface(in: .capsule)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("assistant-sidebar-footer")
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
    }

    var drawerSearch: some View {
        Group {
            if part == .footer {
                // The unified sidebar searches both Chats and Agents in the existing full-window field.
                Button(action: openFullSearch) {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.search).accessibilityHidden(true)
                        Text("Search").lineLimit(1)
                        Spacer(minLength: Theme.Space.xs)
                    }
                    .tapTargetHeight()
                    .contentShape(.capsule)
                }
                .buttonStyle(.plain)
                .foregroundStyle(.secondary)
                .accessibilityIdentifier("sidebar-search")
            } else {
                SearchCapsuleField(
                    prompt: String(localized: "Search Chats [Assistant Sidebar 55c9e4]"),
                    text: Bindable(ui).query,
                    focused: $searching,
                    surface: .plain(adaptBeautifulUI: false),
                    spacing: Theme.Space.xs,
                    iconHiddenFromAccessibility: true,
                    clearTint: .secondary,
                    clearTarget: .tapTarget,
                    fieldID: "assistant-sidebar-search",
                    tapTargetInputHeight: true,
                    onSubmit: { searching = false }
                )
            }
        }
        .font(Theme.Font.secondary)
        .padding(.leading, Theme.Space.s)
        .background(shell?.phoneChats == true ? Color.clear : Theme.Fill.well, in: .capsule)
    }

    #if os(iOS) && canImport(PersonaNavigationSchedules)
    @ViewBuilder func shellSyncedPages(openInbox: @escaping () -> Void, onMachines: @escaping () -> Void) -> some View {
        let extensionPlaces = sidebarExtensionPlaces
        let extensionByID = Dictionary(extensionPlaces.map { (SidebarNavigationCatalog.extensionID(for: $0), $0) }, uniquingKeysWith: { first, _ in first })
        let available = SidebarNavigationCatalog.availablePages(
            hasMessages: openMessages != nil,
            hasStarred: openStarred != nil && StarredStore.shared.count != nil,
            hasTodos: TodoStore.shared.isSupported,
            todosSplit: TodosSplit.isOn(in: envModel),
            hasPersonalTodos: TodosSplit.hasPersonalTodos(in: envModel),
            hasHealth: openHealth != nil && hasHealthPlace,
            extensionPages: extensionPlaces
        )
        let nav = SidebarNavigationController.shared
        let enabled = nav.effectiveSidebarEnabled(features: envModel.hubFeatures)
        let legacySidebar = nav.usesLegacySidebarVisibility(features: envModel.hubFeatures)
        let visible = SidebarNavigationCatalog.visiblePages(
            available,
            using: nav.confirmedArrangement,
            sidebarOmitted: nav.snapshot.sidebarOmitted,
            sidebarEnabled: enabled,
            hiddenFallback: envModel.hiddenNavigationPages,
            isLoaded: nav.isLoaded,
            legacySidebar: legacySidebar
        )
        let visibleIDs = Set(visible.map(\.id))
        let hidden = available.filter { !visibleIDs.contains($0.id) }
        ForEach(visible) { page in
            shellSyncedPageRow(page.id, openInbox: openInbox, onMachines: onMachines, extensionByID: extensionByID)
                // the arrangement's editor from the page itself, as a long press offers a list's options (#24252)
                .contextMenu { editPagesButton }
        }
        if let openSettings, showsEntry("settings") {
            action(String(localized: "Settings"), Theme.Icon.settings, id: "sidebar-settings-page", run: openSettings)
                .contextMenu { editPagesButton }
        }
        if isDuoRegular, !hidden.isEmpty {
            Button {
                withAnimation(Theme.Motion.layout) { sidebarUI.morePagesOpen.toggle() }
            } label: {
                HStack(spacing: Theme.Sidebar.gap) {
                    ThemedIcon(sidebarUI.morePagesOpen ? Theme.Icon.collapse : Theme.Icon.more)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .scaledFrame(width: Theme.Sidebar.glyphColumn)
                    Text(String(localized: "More")).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(1)
                    Spacer(minLength: 0)
                    Text("\(hidden.count)").font(Theme.Font.caption).monospacedDigit().foregroundStyle(.tertiary)
                }
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Sidebar.rowPadding)
                .scaledFrame(minHeight: Theme.Sidebar.row)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("sidebar-more-pages")
            if sidebarUI.morePagesOpen {
                ForEach(hidden) { page in
                    shellSyncedPageRow(page.id, openInbox: openInbox, onMachines: onMachines, extensionByID: extensionByID)
                        .contextMenu { editPagesButton }
                }
            }
        }
    }

    /// Edit Pages…: Settings › Appearance › Sidebar › Sidebar Pages, opened the way this sidebar opens Settings.
    var editPagesButton: some View {
        Button {
            envModel.settingsPath = SettingsPage.sidebarPagesPath
            if let openSettings { openSettings() } else { envModel.showSettings() }
        } label: {
            Label(String(localized: "Edit Pages… [Sidebar]", defaultValue: "Edit Pages…", comment: "Sidebar menu item that opens the sidebar page arrangement editor"), systemImage: Theme.Icon.edit)
        }
        .accessibilityIdentifier("sidebar-edit-pages")
    }
    #endif

    /// A round button of the Sidebar layout's foot, in the capsule they share.
    func footButton(_ symbol: String, label: String, id: String, ink: Color = .primary, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            ThemedIcon(symbol)
                .font(Theme.Font.heading)
                .foregroundStyle(ink)
                .scaledFrame(
                    width: isVerticalRailFoot ? Theme.Shell.systemBarItem : nil,
                    height: isVerticalRailFoot ? Theme.Size.tapTarget : nil
                )
                .modifier(FootButtonTarget(verticalRail: isVerticalRailFoot, regular: isDuoRegular))
                .contentShape(.circle)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(label)
        .accessibilityShowsLargeContentViewer { Label(label, systemImage: symbol) }
        .accessibilityIdentifier(id)
    }

    /// The envShell's foot, ChatGPT's: a New Chat pill in the Theme Color on the left (#1312), Settings in a glass circle on the right.
    /// In `DuoTrailingActionRail` (`footerAxis == .vertical`), lays out the same governed controls vertically inside the
    /// trailing system edge column on unfolded iPhone Duo landscape (#48627).
    var shellFooter: some View {
        let outerLayout = isVerticalRailFoot
            ? AnyLayout(VStackLayout(spacing: Theme.Space.m))
            : AnyLayout(HStackLayout(spacing: Theme.Space.m))
        let capsuleLayout = isVerticalRailFoot
            ? AnyLayout(VStackLayout(spacing: Theme.Space.xxs))
            : AnyLayout(HStackLayout(spacing: Theme.Space.flush))
        return outerLayout {
            Button(action: newConversation) {
                if isVerticalRailFoot {
                    newChatLabel
                } else {
                    // Its name while it fits, else its icon alone: beside Search and Settings in the open Duo's 320 pt
                    // column the name was cut to "…" (#4206; a button's words never wrap or cut).
                    ViewThatFits(in: .horizontal) {
                        newChatLabel.labelStyle(.titleAndIcon)
                        newChatLabel.labelStyle(.iconOnly)
                    }
                }
            }
            .buttonStyle(.plain)
            .accessibilityLabel("New Chat [Quick Actions ea4b29]")
            .accessibilityShowsLargeContentViewer { Label("New Chat [Quick Actions ea4b29]", systemImage: Theme.Icon.compose) }
            .accessibilityIdentifier("sidebar-new")
            .layoutPriority(1) // offered the row's room before the spacer, so the name shows wherever it fits
            if !isVerticalRailFoot {
                Spacer(minLength: Theme.Space.s)
            }
            if envShell?.phoneChats == true {
                drawerSearch
                    .frame(minWidth: Theme.Size.box120)
                    .padding(.horizontal, Theme.Space.s)
                    .surface(in: .capsule)
            } else if part == .footer, let openSettings {
                // The Sidebar layout's foot (#4206, the owner): Search and Settings in one Liquid Glass capsule.
                // Search is the column's one entry in the bottom thumb zone, over Persona's chats and Agents.
                capsuleLayout {
                    footButton(Theme.Icon.search, label: String(localized: "Search"), id: "sidebar-search", action: openFullSearch)
                    footButton(Theme.Icon.settings, label: String(localized: "Settings"), id: "sidebar-settings", action: openSettings)
                        .overlay(alignment: .topTrailing) { if onOpenExtension == nil { ExtensionSettingsBadge() } }
                }
                .padding(.vertical, isVerticalRailFoot ? Theme.Space.xxs : Theme.Space.flush)
                .surface(interactive: true, in: .capsule)
                .overlay {
                    if isVerticalRailFoot {
                        Capsule().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline)
                    }
                }
                .compositingGroup()
                .shadow(color: isVerticalRailFoot ? StyleSpec.current.softShadow : .clear,
                        radius: isVerticalRailFoot ? Theme.Space.s : Theme.Space.flush,
                        y: isVerticalRailFoot ? Theme.Space.xxs : Theme.Space.flush)
            } else if let openSettings {
                Button(action: openSettings) {
                    ChromeCircleLabel(symbol: Theme.Icon.settings, style: .glass, metrics: .sidebarAvatar)
                }
                .buttonStyle(.plain)
                // The plugins' entries are in Settings (docs/extensions/extensions.md「UI slots」, badges): their badges add up here, unless the
                // sidebar lists the entries itself.
                .overlay(alignment: .topTrailing) { if onOpenExtension == nil { ExtensionSettingsBadge() } }
                .accessibilityLabel("Settings")
                .accessibilityIdentifier("sidebar-settings")
            }
        }
        .padding(.horizontal, isVerticalRailFoot ? Theme.Space.flush : (isDuoRegular ? Theme.Space.m : Theme.Space.xl))
        .padding(.top, isVerticalRailFoot ? Theme.Space.flush : (isDuoRegular ? Theme.Space.s : Theme.Space.m))
        .padding(.bottom, isVerticalRailFoot ? Theme.Space.flush : DuoExpandedBottomLayout.sidebarFooterBottomPadding(
            duoLandscapeSafeBottom: duoSafeBottom,
            isDuoRegularSidebar: isDuoRegular
        ))
    }

    /// The conversation row owns these native menu rows even when the phone header presents them.
    @ViewBuilder static func row(for command: ConversationCommand) -> some View {
        switch command {
        case .rename(let renaming, _):
            Button("Rename… [Assistant Sidebar ec4cd0]", systemImage: Theme.Icon.edit) {
                if let current = command.target { renaming.wrappedValue = current }
            }
        case .archive(let model, let role, _):
            Button("Archive", systemImage: Theme.Icon.archive, role: role) {
                Task {
                    guard let current = command.target else { return }
                    await model.archiveConversation(current.key, true)
                }
            }
        }
    }
}

/// Commands for a conversation row. Resolve a live target at the point of use, including after
/// the archive task starts. An expired menu must never fall back to a different conversation.
@MainActor enum ConversationCommand {
    case rename(Binding<Session?>, current: @MainActor () -> Session?)
    case archive(AppModel, role: ButtonRole? = nil, current: @MainActor () -> Session?)

    var target: Session? {
        switch self {
        case .rename(_, let current), .archive(_, _, let current): current()
        }
    }
}

/// The same Pin / Unpin actions serve the sidebar, All Chats and the opt-in phone header.
/// Ordinary menus keep the legacy direction fallback. A phone request is for a specific pin operation only:
/// a stale swipe must never turn into Pin or a change of direction ownership.
struct ConversationRoleMenuItems: View {
    @Environment(AppModel.self) private var model
    let session: Session
    var request: PinRequest? = nil

    struct PinRequest {
        let wasPinned: Bool
        var unpinID = "conversation-menu-unpin"
        let current: @MainActor () -> Session?
    }

    private var target: Session? {
        guard let request else { return session }
        guard let latest = request.current(), latest.key == session.key,
              model.conversationPinsSupported, !model.isConversationGroupWritePending,
              !model.isConversationPinPending(latest.sessionID),
              model.isConversationPinned(latest.sessionID) == request.wasPinned,
              request.wasPinned || model.conversationPinsOrthogonal || !model.assistantLeaders.contains(latest.sessionID)
        else { return nil }
        return latest
    }

    /// Pure decision rule for whether a conversation row offers `Pin` or `Unpin` and which hub endpoint runs.
    nonisolated enum Action: Equatable, Sendable {
        case pin
        case unpin
        case legacyPin
        case legacyUnpin

        var isUnpin: Bool { self == .unpin || self == .legacyUnpin }
    }

    nonisolated static func action(
        isPinned: Bool,
        isDirection: Bool,
        pinsSupported: Bool,
        orthogonal: Bool
    ) -> Action {
        if pinsSupported {
            if isPinned { return .unpin }
            if !orthogonal && isDirection { return .legacyUnpin }
            return .pin
        }
        return isDirection ? .legacyUnpin : .legacyPin
    }

    var body: some View {
        let isDirection = model.assistantLeaders.contains(session.sessionID)
        let isPinned = model.conversationPinsSupported && model.isConversationPinned(session.sessionID)
        let pending = model.isConversationPinPending(session.sessionID)
        let action = Self.action(
            isPinned: isPinned,
            isDirection: isDirection,
            pinsSupported: model.conversationPinsSupported,
            orthogonal: model.conversationPinsOrthogonal
        )
        if request != nil && (target == nil || action == .legacyUnpin || action == .legacyPin) {
            // A phone action is tied to a specific pin state, never to a direction transition.
            EmptyView()
        } else if isPinned {
            Button {
                Task {
                    guard let target else { return }
                    await model.unpinConversation(target.sessionID)
                }
            } label: {
                Label("Unpin [Conversation Pins]", systemImage: Theme.Icon.unpin)
            }
            .disabled(pending)
            .accessibilityIdentifier(request?.unpinID ?? "conversation-menu-unpin")
        } else if action == .legacyUnpin {
            Button {
                Task { await model.setDirectionLead(session.sessionID, false) }
            } label: {
                Label("Unpin [Conversation Pins]", systemImage: Theme.Icon.unpin)
            }
            .disabled(pending)
            .accessibilityIdentifier("conversation-menu-unpin")
        } else if action == .pin {
            Button {
                Task {
                    guard let target else { return }
                    await model.pinConversation(target.sessionID, machineID: target.machineID)
                }
            } label: {
                Label("Pin [Conversation Pins]", systemImage: Theme.Icon.pin)
            }
            .disabled(pending)
            .accessibilityIdentifier("conversation-menu-pin")
        } else {
            Button {
                Task { await model.setDirectionLead(session.sessionID, true) }
            } label: {
                Label("Pin [Conversation Pins]", systemImage: Theme.Icon.pin)
            }
            .disabled(pending)
            .accessibilityIdentifier("conversation-menu-pin")
        }
    }
}

/// A conversation row's long-press menu. A row the user can arrange (`arranges`, Recent, #23285) lifts itself, as in
/// Reminders and Files: the menu opens, and a finger that moves on drags the row instead. Its last message is then not
/// shown in a preview of its own: with a custom preview the press stays in the menu once it has opened, and the row no
/// longer drags. The other rows keep that preview.
struct SidebarRowMenu<Menu: View, Preview: View>: ViewModifier {
    let arranges: Bool
    @ViewBuilder let menu: () -> Menu
    @ViewBuilder let preview: () -> Preview

    @ViewBuilder func body(content: Content) -> some View {
        if arranges {
            content.contextMenu { menu() }
        } else {
            content.contextMenu { menu() } preview: { preview() }
        }
    }
}

/// Persona's face and name with where it runs, Settings on the right: a view of its own, so the machines' heartbeats (and
/// the page coming to the front) draw this row again, not the conversations' list.
struct AssistantProfileFooter: View {
    @Environment(AppModel.self) private var model
    @Environment(\.tabIsActive) private var inFront
    let machineID: String
    let openProfile: () -> Void
    let openSettings: (() -> Void)?

    var body: some View {
        // Behind another section (the Mac keeps the page): the machine as it is now, not each push's heartbeat.
        let machine = model.machine(model.hubRef(machineID), inFront: inFront)
        let online = machine?.online ?? false
        let state = online ? String(localized: "Online") : String(localized: "Offline [Machine Entity be1b4f]")
        return VStack(spacing: 0) {
            Divider()
            HStack(spacing: Theme.Space.m) {
                Button(action: openProfile) {
                    HStack(spacing: Theme.Space.m) {
                        PersonaAvatar(size: Theme.Size.avatarL)
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            HStack(spacing: Theme.Space.xs) {
                                Text(model.assistantShownName).font(Theme.Font.bodyStrong).foregroundStyle(Color.primary).lineLimit(1)
                                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
                            }
                            HStack(spacing: Theme.Space.xs) {
                                Circle().fill(online ? Theme.positive : Color.secondary.opacity(0.5))
                                    .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                                Text(online ? String(localized: "Online · \(machine?.name ?? machineID)") : String(localized: "Offline · \(machine?.name ?? machineID)")).lineLimit(1)
                            }
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                        }
                    }
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityElement(children: .combine)
                .accessibilityLabel("\(model.assistantShownName), \(state), view profile")
                Spacer(minLength: Theme.Space.s)
                if let openSettings {
                    Button(action: openSettings) {
                        ThemedIcon(Theme.Icon.settings).font(Theme.Font.title).foregroundStyle(Color.primary)
                            .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Settings")
                }
            }
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.m)
        }
    }
}

/// The attention limit's row (#28606): how many it folds away and of which kinds; open, Show Less in the same place. It
/// looks like View All Chats (`viewAllChatsRow`): the words, then the disclosure chevron, turned around while the rest
/// shows; the whole row is the button, at least `Theme.Sidebar.row` (44 pt) tall. A view of its own (#28975): in the
/// sidebar's list chain it holds only its two values, where its modifiers made every slot of the chain larger.
struct AttentionFoldRow: View {
    let folded: [AssistantSidebarGroups.Attention: Int]
    @Binding var open: Bool

    var body: some View {
        Button {
            withAnimation(Theme.Motion.state) { open.toggle() }
            Haptics.tap()
        } label: {
            HStack(spacing: Theme.Space.xxs) {
                Text(open ? String(localized: "Show Less") : AssistantSidebarGroups.Attention.foldedText(folded))
                    .font(Theme.Font.caption)
                    .foregroundStyle(Color.secondary)
                    .lineLimit(2)
                    .multilineTextAlignment(.leading)
                ThemedIcon(Theme.Icon.disclosure)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Color.secondary)
                    .rotationEffect(.degrees(open ? 180 : 0))
                    .accessibilityHidden(true)
                Spacer(minLength: 0)
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Sidebar.rowPadding)
            .scaledFrame(minHeight: Theme.Sidebar.row)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityValue(open ? String(localized: "Expanded") : String(localized: "Collapsed [Assistant Sidebar e64447]"))
        .accessibilityIdentifier("sidebar-attention-fold")
    }
}

/// Uses the ordinary conversation row, including its unread and needs-you state and chat opener.
/// Kept in this file so every Apple sidebar host uses the same disclosure interaction.
struct AssistantSidebarSpace<Conversation: View>: View {
    let track: AssistantTrack
    let live: [Session]
    let home: () -> Void
    let conversation: (Session) -> Conversation
    @StoredValue private var folded: Bool
    @State private var page: SpaceHomeModel
    @State private var conversations: [Session] = []
    @State private var waiting: [Session] = []

    init(track: AssistantTrack, hub: String, live: [Session], home: @escaping () -> Void,
         @ViewBuilder conversation: @escaping (Session) -> Conversation) {
        self.track = track
        self.live = live
        self.home = home
        self.conversation = conversation
        _folded = StoredValue(wrappedValue: false, SpaceSidebarDisclosure.key(track.slug, hub: hub))
        _page = State(initialValue: SpaceHomeModel(slug: track.slug))
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.flush) {
            Button {
                withAnimation(Theme.Motion.state) { folded.toggle() }
            } label: {
                HStack(spacing: Theme.Sidebar.gap) {
                    ThemedIcon(SpaceIcon.symbol(of: track))
                        .scaledFrame(width: Theme.Sidebar.glyphColumn)
                    Text(track.name).font(Theme.Font.labelStrong).lineLimit(1)
                    Spacer(minLength: Theme.Space.xs)
                    DisclosureChevron(open: !folded)
                        .foregroundStyle(Theme.accent)
                }
                .padding(Theme.Space.m)
                .tapTargetHeight()
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityValue(folded ? String(localized: "Collapsed") : String(localized: "Expanded"))
            .accessibilityIdentifier("sidebar-space-\(track.slug)")
            if folded {
                ForEach(waiting, id: \.key) { session in
                    conversation(session)
                }
            }
            if !folded {
                VStack(alignment: .leading, spacing: Theme.Space.flush) {
                    Button(action: home) {
                        Label { Text("About this space").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.home) }
                    }
                    .themedButton()
                    .accessibilityIdentifier("sidebar-space-home-\(track.slug)")
                    Button(action: home) {
                        Label { Text("New Chat [Quick Actions ea4b29]").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.add) }
                    }
                    .themedButton()
                    .accessibilityIdentifier("sidebar-space-new-\(track.slug)")
                    if page.error != nil {
                        Button("Retry") { Task { await page.loadConversations() } }.themedButton()
                    }
                    ForEach(conversations, id: \.key) { session in
                        conversation(session)
                    }
                }
                .padding(.leading, Theme.Space.m)
                .task { await page.loadConversations() }
            }
        }
        .onChange(of: live, initial: true) { _, _ in reconcile() }
        .onChange(of: page.fetched) { _, _ in reconcile() }
    }

    private func reconcile() {
        conversations = SpaceHomeModel.merge(page.fetched, live: live, slug: track.slug)
        waiting = conversations.filter { $0.state == .needsYou }
    }
}

nonisolated extension AssistantSidebarGroups {
    /// `sections` of a list already in its order (`ordered`).
    static func sections(listed: [Session], recentLimit: Int, limit: Int = attentionLimit, open: Bool,
                         runningConversationHomes: Set<String>, needsYouConversationHomes: Set<String>,
                         filed: Set<SessionKey>) -> Sections {
        func rowAttention(_ s: Session) -> Attention? {
            if needsYouConversationHomes.contains(s.sessionID) { return .waiting }
            return attention(of: s)
        }
        let waiting = listed.filter { rowAttention($0) == .waiting }
        let rest = listed.filter { rowAttention($0) != .waiting && $0.listedInAgents != true && !filed.contains($0.key) }
        let over = Array((waiting + rest.filter {
            !runningConversationHomes.contains($0.sessionID) && rowAttention($0) != nil
        }).dropFirst(limit))
        var out = Sections()
        for s in over { if let kind = rowAttention(s) { out.folded[kind, default: 0] += 1 } }
        let hidden = open ? Set<String>() : Set(over.map(\.sessionID))
        out.waiting = waiting.filter { !hidden.contains($0.sessionID) }
        var ordinary = 0
        out.recent = rest.filter { s in
            if hidden.contains(s.sessionID) { return false }
            if attention(of: s) != nil || runningConversationHomes.contains(s.sessionID) { return true }
            ordinary += 1
            return ordinary <= recentLimit
        }
        if !over.isEmpty { out.foldAt = waiting.count > limit ? .waiting : .recent }
        return out
    }

    static func arrange(_ all: [Session], _ f: Facts) -> Chats {
        let pinnedRows = pinned(all, pinnedIDs: f.pinnedIDs, leaders: f.leaders, main: f.main, background: f.background,
                                orthogonal: f.orthogonal)
        let shownPinnedIDs = pinnedRows.map(\.sessionID)
        let allDirections = directions(all, leaders: f.leaders, main: f.main, outside: f.outside)
        let listed = ordered(all, leaders: f.orthogonal ? [] : f.leaders, pinned: shownPinnedIDs, main: f.main,
                             background: f.background, tasks: f.tasks, withTasks: f.withTasks, order: f.order)
        let groups = ConversationGroups.split(listed.filter { $0.listedInAgents != true }, into: f.groups).sections
        let grouped = Set(groups.flatMap { $0.sessions.map(\.key) })
        let free = grouped.isEmpty ? listed : listed.filter { !grouped.contains($0.key) }
        var filedRows = Set<SessionKey>()
        if !f.filedChats.isEmpty {
            let leaders = Set(f.leaders)
            // Orthogonal pins draw only the pinned directions and the outside ones; the others are ordinary rows.
            let shown = f.orthogonal
                ? shownPinnedIDs.filter(leaders.contains) + allDirections.filter { $0.session == nil && $0.canDisclose }.map(\.id)
                : allDirections.filter(\.canDisclose).map(\.id)
            filedRows = filed(free, under: shown, chats: f.filedChats, assistantMachine: f.assistantMachine)
                .filter { !f.keeps.contains($0) && !f.asking.contains($0.sessionID) }
        }
        let drawn = sections(listed: free, recentLimit: f.recentLimit, open: f.open, runningConversationHomes: f.running,
                             needsYouConversationHomes: f.needsYou, filed: filedRows)
        let shown = Set((drawn.waiting + drawn.recent).map(\.sessionID))
        return Chats(directions: f.orthogonal ? [] : allDirections, pinned: pinnedRows,
                     pinnedOutside: f.orthogonal ? allDirections.filter { $0.session == nil } : [],
                     groups: groups, sections: drawn, rest: free.filter { !shown.contains($0.sessionID) })
    }
}
