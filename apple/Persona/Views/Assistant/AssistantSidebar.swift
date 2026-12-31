import BeautifulUI
import PersonaKit
import SwiftUI
import UIKit
import PersonaWire
import PersonaExtensionWire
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
    var alignedColumn = false
    private var rowContentInset: CGFloat { alignedColumn ? Theme.Space.s : Theme.Space.m }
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


    // Internal accessors for sibling extension files (`AssistantSidebarPlaces.swift`, `AssistantSidebarFooter.swift`,
    // `AssistantSidebarSupportingViews.swift`, `AssistantSidebarConversations.swift`, `AssistantSidebarRowBuilders.swift`)
    // keeping all `@Environment`/`@State`/`@StoredValue` properties private so `AssistantSidebar`'s memberwise init stays unchanged.
    var envModel: AppModel { model }
    var envShell: ShellState? { shell }
    var sidebarUI: AssistantSidebarUI { ui }
    var isDuoRegular: Bool { isDuoRegularSidebar }
    var duoSafeBottom: CGFloat? { duoLandscapeSafeBottom }
    var isShellLayout: Bool { isShell }
    var isTabDrawerLayout: Bool { tabDrawer }
    var rowInset: CGFloat { rowContentInset }
    var usesDrawerFoot: Bool { usesDrawerFooter }
    var isVerticalRailFoot: Bool { isVerticalRailFooter }
    var hasHealthPlace: Bool { hasHealth }
    var sidebarTaskChats: AssistantTaskChatsStore { taskChats }
    var sidebarShownFilings: SidebarFeed.Filings { shownFilings }
    var isPlacesFolded: Bool { placesFolded }
    var isChatsFolded: Bool { chatsFolded }
    var isDirectionsFolded: Bool { directionsFolded }
    var isRecentFolded: Bool { recentFolded }
    var isAttentionOpen: Bool { attentionOpen }
    var attentionOpenBinding: Binding<Bool> { $attentionOpen }
    func toggleChatsFolded() { chatsFolded.toggle() }
    func toggleDirectionsFolded() { directionsFolded.toggle() }
    func toggleRecentFolded() { recentFolded.toggle() }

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
        let rows = ui.feed.history(all, main: model.assistantMain, pins: model.pinnedConversationIDs,
                                   background: model.assistantConfig?.backgroundSupervisor,
                                   order: model.conversationOrder, tasks: taskChats.known(on: model.api),
                                   includeTasks: model.recentTaskChats,
                                   groups: model.sidebarConversationGroups)
        let hasAboveChats = !rows.pinned.isEmpty || !rows.groups.isEmpty
        if !rows.pinned.isEmpty {
            historyHeading(Text("Pinned [Conversation Pins]"), id: "sidebar-history-pinned")
            ForEach(rows.pinned) { row($0, historySection: .pinned) }
        }
        if !rows.groups.isEmpty {
            tagGroupsSection(rows.groups, inHistory: true, topGap: !rows.pinned.isEmpty).stackSegment()
        }
        if !rows.recent.isEmpty {
            historyHeading(Text("Chats [Phone Chat History]"), id: "sidebar-history-chats")
                .padding(.top, hasAboveChats ? Theme.Space.section : Theme.Space.flush)
            ForEach(rows.recent) { row($0, historySection: .chats) }
        }
    }

    private func historyHeading(_ title: Text, id: String) -> some View {
        title.font(Theme.Font.bodyStrong)
            .foregroundStyle(Color.primary)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Sidebar.rowPadding)
            .scaledFrame(maxWidth: .infinity, minHeight: Theme.Sidebar.row, alignment: .leading)
            .padding(.bottom, Theme.Space.xs)
            .accessibilityAddTraits(.isHeader)
            .accessibilityIdentifier(id)
    }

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
            .padding(.leading, Self.unifiedHeaderLeading(rowsLeading: ui.rowsLeading, duoRegular: isDuoRegularSidebar, alignedColumn: alignedColumn))
            .padding(.trailing, isDuoRegularSidebar ? Theme.Space.s : Theme.Space.xl)
            .padding(.top, besideBar ? AssistantTopBar.topInset : Theme.Space.xs)
            .padding(.bottom, isDuoRegularSidebar ? Theme.Space.xs : Theme.Space.s)
    }

    /// Deterministic leading inset for `unifiedHeader`.
    /// - Other sidebar layouts: uses measured `rowsLeading` only when finite and within `0...AssistantSidebarUI.maxRowsLeading`.
    nonisolated static func unifiedHeaderLeading(rowsLeading: CGFloat?, duoRegular: Bool, alignedColumn: Bool = true) -> CGFloat {
        if duoRegular {
            return alignedColumn ? Theme.Space.l : Theme.Space.s + headShift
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

    /// A conversation: a round mark (Persona's face for the main one), its title on one line, its state on the right.
    /// `named`: a direction's name, shown instead of its leader conversation's title.
    /// `drawsShade` false: a direction's row with its fold chevron beside it, which draws the shade across both (#4352).
    /// `said`: the message a search found it by (#6284), shown under its title and opened at.
    /// `among`: the ids of the list the user can arrange it in (Recent, #23285): its menu moves it up and down there.
    /// `leaderOrder`: the visible pinned direction ids (#26887): its menu moves it up and down among Directions.
    func row(_ s: Session, named: String? = nil, drawsShade: Bool = true, said: AssistantSearchAnswer.Hit? = nil,
                     among: [String]? = nil, leaderOrder: [String]? = nil,
                     historySection: HistorySection? = nil) -> some View {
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
        let hasTrailingSwipe = historySection == .pinned ? target != nil : archiveVisible && !isGroupedHistoryRow(historySection)
        let archive = Group {
            if !kept, let target, archiveVisible {
                Self.row(for: .archive(model, current: target))
            }
        }
        let title = isMain ? String(localized: "Main Chat") : named ?? (s.title.isEmpty || s.title == "Claude Code" ? String(localized: "New Chat [Quick Actions ea4b29]") : s.title)
        let preview = s.lastText.map { Fmt.plain($0).replacingOccurrences(of: "\n", with: " ") } ?? ""
        let isDirection = model.assistantLeaderIDs.contains(s.sessionID)
        let direction = isDirection ? model.directionTree?.leader(s.sessionID) : nil
        let regularDirectionCounts = (isDuoRegularSidebar && isDirection && !isMain)
            ? direction.flatMap { DirectionTreeRegularPresentation.countsSummary($0.counts) }
            : nil
        let counts = regularDirectionCounts ?? direction?.counts.labelWithDeferred
        // One activity mark for the whole row (#6230): it spins whether this conversation runs its own turn or anything
        // under it runs (the tree's `running`, an Agent at work, #6626); the row's own needs-you / unread dot still takes
        // precedence. It is the only way the row says so: no "N working" beside it.
        let leadWorking = direction?.running ?? false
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
                }
                ConversationSourceMark(source: source, channels: s.channels, opener: opener) // what opened it, or its latest message's channel
                Spacer(minLength: Theme.Space.xs)
                // What waits on you under a direction ("N need you", #4331); what runs is the mark after it (#6626).
                directionStatus(counts, state: s.state, running: leadWorking,
                                deferredTitles: direction?.deferredTasks.map(\.title) ?? [])
                if isDuoRegularSidebar && isDirection && !isMain {
                    ThemedIcon(Theme.Icon.more)
                        .font(Theme.Font.label)
                        .foregroundStyle(.tertiary)
                }
            }
            .padding(.horizontal, rowContentInset)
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
                     [stateWord(s, under: leadWorking), said?.snippet ?? (preview.isEmpty ? nil : preview)],
                     separator: String(localized: ", ", comment: "Separator between parts of an accessibility label"))
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier(isMain ? "sidebar-main" : "sidebar-conversation")
        .swipeActions(edge: .trailing, allowsFullSwipe: true) {
            // The section owns the swipe. Pinned and grouped rows must never expose accidental Archive.
            if historySection == .pinned {
                if let target {
                    let request = ConversationRoleMenuItems.PinRequest(wasPinned: true, unpinID: "sidebar-history-unpin", current: target)
                    ConversationRoleMenuItems(session: s, request: request).tint(Theme.accent)
                }
            } else if archiveVisible {
                if !isGroupedHistoryRow(historySection) {
                    archive.tint(Theme.accent)
                }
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
            if menuLayout.shows(.delete, available: model.sidebarConversationRemoval().canDelete(s)) {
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
    @ViewBuilder func directionStatus(_ counts: String?, state: AgentState, running: Bool,
                                      deferredTitles: [String] = []) -> some View {
        Group {
            if let counts {
                Text(counts).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
            }
            RowStateMark(state: state, working: running)
        }
        .help(deferredTitles.filter { !$0.isEmpty }.joined(separator: ", "))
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
        .padding(.horizontal, isVerticalRailFoot ? Theme.Space.flush : (isDuoRegular ? (alignedColumn ? Theme.Space.l : Theme.Space.m) : Theme.Space.xl))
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
              request.wasPinned || model.conversationPinsOrthogonal || !model.assistantLeaderIDs.contains(latest.sessionID)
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
        let isDirection = model.assistantLeaderIDs.contains(session.sessionID)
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
///
/// `.contextMenu` runs its content when the view holding it runs its body, not when the menu opens
/// (docs/lessons/ios.md, #10231): the menu and the preview are built by views of their own (`SidebarDeferredContent`), so
/// drawing a row neither builds its menu nor follows what the menu reads.
struct SidebarRowMenu<Menu: View, Preview: View>: ViewModifier {
    let arranges: Bool
    @ViewBuilder let menu: () -> Menu
    @ViewBuilder let preview: () -> Preview

    @ViewBuilder func body(content: Content) -> some View {
        if arranges {
            content.contextMenu { SidebarDeferredContent(build: menu) }
        } else {
            content.contextMenu { SidebarDeferredContent(build: menu) } preview: { SidebarDeferredContent(build: preview) }
        }
    }
}

/// Builds `build`'s content in a body of its own: what it reads is followed by this view, not by the one holding it.
struct SidebarDeferredContent<Content: View>: View {
    let build: () -> Content

    var body: some View { build() }
}

