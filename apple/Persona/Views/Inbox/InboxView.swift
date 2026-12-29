import BeautifulUI
import PersonaModuleAPI
import SwiftUI
import PersonaWire

// MARK: - Inbox

/// The unified inbox (docs/assistant/inbox.md): Feishu messages and mail in one list, one row per thing (the new messages in a
/// chat, a mail thread), newest first. No per-chat browsing: what is here is what came in. Filters narrow it by source
/// (Lark, one mail account) and kind (DMs, @Me, Group chat); a row swipes away as Done, and the done ones stay at the bottom
/// for a few days in case of a slip.
///
/// Interactive controls and visibility/ordering projections remain anchored in this governed host file while detail state,
/// narrow observation, row rendering, filtering/empty states, and grouping/Done helpers live in sibling files
/// (`InboxDetailView.swift`, `InboxRowViews.swift`, `InboxFiltersAndEmpty.swift`).
struct InboxView: View {
    @State private var path = NavigationPath()
    @StateObject private var accountState = InboxAccountState()

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("InboxView")
        #endif
        SplitNavigation(path: $path, destinations: InboxDestinations(accounts: accountState.accounts)) {
            InboxPage(path: $path, accountState: accountState)
        } empty: {
            InboxSplitPlaceholder.view
        }
        .environment(\.feishuOpen) { path.append($0) }
        .feishuHandlesLinks { path.append($0) }
    }
}

extension InboxView {
    /// A mail account's short name in the filters (the Mac's inbox uses it too).
    static func short(_ email: String) -> String { InboxPage.short(email) }
}

/// The existing source entries and empty-state wording, from capability plus Core's retained presence (#17399).
/// Unknown keeps today's behavior; a source is hidden only when its module is not offered and Core explicitly says none is stored.
nonisolated struct InboxSourceVisibility: Hashable, Sendable {
    let lark: Bool
    let mail: Bool

    init(larkOffered: Bool, mailOffered: Bool, stored: InboxStoredSources?) {
        lark = larkOffered || stored?.lark != false
        mail = mailOffered || stored?.mail != false
    }

    /// Only Mail's kind entry depends on mail; @Me, DMs, Group chat and Agent remain independent (#17814).
    func shows(kind: String) -> Bool { kind != "mail" || mail }

    /// All when the selected kind's entry disappeared; every still-visible selection stays as it was.
    func selection(forKind kind: String) -> String { shows(kind: kind) ? kind : "" }

    var caughtUpMessage: String {
        switch (lark, mail) {
        case (true, true): String(localized: "New Lark messages and emails show up here.")
        case (true, false): String(localized: "New Lark messages show up here.")
        case (false, true): String(localized: "New emails show up here.")
        case (false, false): String(localized: "New messages show up here.")
        }
    }
}

/// The inbox's page itself, in whatever stack shows it: Inbox's own (InboxView), or the shell's Assistant page (pushed from
/// the drawer, docs/apple/ios.md「New shell」), which passes `embedded` so the page brings its destinations and link handling.
struct InboxPage: View {
    @Environment(AppModel.self) var model
    @Environment(\.shell) var shell
    @Environment(\.pushInboxChat) var pushChat
    #if os(iOS)
    @Environment(\.horizontalSizeClass) var horizontalSizeClass
    #endif
    @Binding var path: NavigationPath
    @ObservedObject var accountState: InboxAccountState
    var embedded = false
    @State var duoSplit = DuoInboxSplitState()
    @StoredValue(.inboxSource) var storedSource
    @StoredValue(.inboxKind) var storedKind         // "" all, agent, dm, mention, group, mail
    @StoredValue(.inboxFolder) var storedFolder     // "" all folders, "/" unfiled, or a folder path
    @State var query = ""
    @State var searchPresented = false
    @State var itemMemo = InboxProjectionMemo()
    @State var sourceOptions: [InboxSourceChoice] = []
    var accounts: [MailAccount] {
        get { accountState.accounts }
        nonmutating set { accountState.accounts = newValue }
    }
    /// Sections shown open under All: tiers (action, working, fyi, noise) and "done". Collapsed and Done start closed.
    @State var folds = InboxFolds()
    /// The section bar's choice (#9053): Needs You each time the Inbox is entered (a new page, or `inboxEntries` while
    /// this one stays up), kept while you are in it (an item opened and closed, a refresh, a filter), never stored; a
    /// search shows All and gives the choice back when cleared.
    @State var bar = InboxBarState()
    /// The page has been in front: only its first appearance lands on an item a kept path put above it.
    @State var appeared = false
    /// The History tab (#22964): what Persona told you (the Notifications page before), chosen in the title spot's
    /// switch or asked for by a link (`model.inboxHistory`); the Inbox entered again shows its list.
    @State var history = false
    /// The record a link named, for History to land on.
    @State var historyFocus: String?
    /// Needs You, FYI and Collapsed by source or by time (#2059), kept on this device; Done is always by time.
    @StoredValue(.inboxGrouping) var grouping // "" by source, "time"
    /// The groups opened or closed by hand, kept on this device: JSON of "|<section>|<group>" → open (the leading bar is
    /// where a manager's id was while the list had one group per manager).
    @StoredValue(.inboxFolds) var groupFoldsJSON
    /// A title to scroll to (Done's, for the DEBUG `-showInboxDone`).
    @State var scrollTarget: String?
    /// Done groups that loaded their first page by themselves on opening (#2969): once while the page is up.
    @State var autoLoaded: Set<String> = []
    /// Jump To waiting for its group's first page before it scrolls there. The next Jump To or a drag of the list cancels
    /// it, so a page that comes late does not move the list away from where it went since (#6661); so does leaving the
    /// list, so its poll stops with it.
    @State var jumping: Task<Void, Never>?
    @State var composing: ComposeDraft?
    @State var editingDraft: InboxItem? // Edit on the AI Twin's draft
    @State var answering: Interaction? // a card on no session, open by itself (#4059)
    @State var showingMutes = false     // Muted
    @State var showingRules = false     // Rules
    @State var showingFolders = false   // Folders settings
    @State var showingSubscriptions = false  // source subscriptions (#2041)
    @State var showingBackgroundActivity = false
    @State var actionSheets = InboxActionSheetsState()
    @State var confirming = false // Clear All over many items asks first
    @State var groupClearing: InboxGroupClear? // a group title's Mark All Seen / Clear All: its choices, asked by the page
    @State var listGeneration = 0 // the list's identity: a new one after each batch and each time it empties (`batch`)
    @State var reopenAt: String? // after a group's batch, the next group's title: the new list's top (`batch`)
    @State var scrolled = false // the list is scrolled away from its top
    /// Selecting (#2059): the picked items' keys (`InboxItem.key`); nil when not selecting. Marking stays in Persona (done, with Undo).
    @State var picked: Set<String>?
    struct RetryConfirmation {
        let targets: [InboxItem]
        let visit: UInt64
        let assistant: Int
    }
    @State var retryConfirmation: RetryConfirmation?
    var store: InboxStore { .shared }
    var foldersStore: InboxFoldersStore { .shared }
    var layout: SecondaryLayout<InboxListPlacement> { SecondaryLayout(model.hub) }

    var source: String {
        get { layout.choice(.sourceScopes) == .hidden ? "" : storedSource }
        nonmutating set { storedSource = newValue }
    }

    var kind: String {
        get { layout.choice(.filters) == .hidden ? "" : storedKind }
        nonmutating set { storedKind = newValue }
    }

    var activeFolder: String {
        layout.choice(.folders) == .hidden ? "" : foldersStore.effectiveFolder(storedFolder, hasFiledItems: hasFiledItems)
    }

    var canRetrySelection: Bool {
        picked != nil && layout.choice(.selectionActions) != .hidden && store.listed && store.error == nil
    }

    var body: some View {
        if embedded { // its destinations are the shell's (ShellDestinations)
            #if os(iOS)
            if history {
                page
                    .environment(\.feishuOpen) { path.append($0) }
                    .feishuHandlesLinks { path.append($0) }
            } else if horizontalSizeClass == .regular {
                embeddedSplitBody()
            } else {
                page
                    .environment(\.feishuOpen) { path.append($0) }
                    .feishuHandlesLinks { path.append($0) }
            }
            #else
            page
                .environment(\.feishuOpen) { path.append($0) }
                .feishuHandlesLinks { path.append($0) }
            #endif
        } else {
            page
        }
    }

    #if os(iOS)
    /// Web-aligned keyboard triage shortcuts on wide Duo / hardware keyboard sessions (`⌥J`/`⌥K` step, `⌥E` mark done).
    /// Uses `.option` modifier and checks modal/focus state so typing in search, draft replies, or alerts is never hijacked (P0-9 #1).
    var duoKeyboardShortcuts: some View {
        Group {
            Button("") { stepSplitSelection(1) }
                .keyboardShortcut("j", modifiers: .option)
            Button("") { stepSplitSelection(-1) }
                .keyboardShortcut("k", modifiers: .option)
            Button("") { markSplitSelectedDone() }
                .keyboardShortcut("e", modifiers: .option)
        }
        .frame(width: Theme.Space.flush, height: Theme.Space.flush)
        .opacity(0)
        .accessibilityHidden(true)
    }
    #endif

    /// The list, or History in its place; only the list searches.
    @ViewBuilder private func shown(_ waitingAgents: [Interaction]) -> some View {
        #if os(iOS)
        if history {
            InboxHistoryList(focus: historyFocus)
        } else {
            DuoSplitChromeReader { chromeActive in
                if chromeActive {
                    DuoSearchableMasterColumn(
                        surfaceColor: Theme.pageBackground,
                        searchPrompt: String(localized: "Search Titles, Senders, and Content"),
                        showsSearch: picked == nil && layout.choice(.search) != .hidden,
                        query: $query
                    ) {
                        historyControl
                    } trailing: { search in
                        if picked != nil {
                            Button(String(localized: "Cancel"), role: .cancel) {
                                withAnimation(Theme.Motion.standard) { picked = nil }
                            }
                            .font(Theme.Font.secondaryMedium)
                            .padding(.horizontal, Theme.Space.m)
                            .scaledFrame(height: Theme.Size.wellXL)
                            .surface(interactive: true, in: .capsule)
                            .buttonStyle(.plain)
                            .accessibilityIdentifier("inbox.select.cancel")
                        } else {
                            if layout.choice(.search) != .hidden {
                                DuoGlassCircleButton(
                                    symbol: Theme.Icon.search,
                                    label: String(localized: "Search Inbox"),
                                    id: "inbox.split.search",
                                    tint: search.tint
                                ) {
                                    search.toggle()
                                }
                            }
                            moreMenu(selection: true, glass: true)
                        }
                    } content: {
                        list(waitingAgents)
                    }
                } else if layout.choice(.search) == .more {
                    list(waitingAgents)
                        .safeAreaInset(edge: .top, spacing: Theme.Space.flush) {
                            if searchPresented {
                                SearchCapsuleField(
                                    prompt: String(localized: "Search Titles, Senders, and Content"),
                                    text: $query,
                                    surface: .chip(height: Theme.Size.wellL),
                                    font: Theme.Font.secondary,
                                    iconFont: Theme.Font.secondaryMedium
                                )
                                .padding(.horizontal, Theme.Space.page)
                                .padding(.vertical, Theme.Space.xs)
                            }
                        }
                } else if layout.choice(.search) == .hidden {
                    list(waitingAgents)
                } else {
                    list(waitingAgents).pageSearchable(text: $query, prompt: String(localized: "Search Titles, Senders, and Content"))
                }
            }
        }
        #else
        list(waitingAgents).pageSearchable(text: $query, prompt: String(localized: "Search Titles, Senders, and Content"))
        #endif
    }

    var page: some View {
            let extensionSource = ExtensionSlots.source(model)
            let agents = history ? [] : waitingAgents
            let selection = picked.map {
                itemProjection.selection($0, state: .init(choice: bar.chosen, folds: folds, groupFoldsJSON: groupFoldsJSON, hasAgents: !agents.isEmpty))
            }
            return shown(agents)
                // Toasts at the bottom of the list's column, above its search field (#19082): under the top bar they
                // covered the section bar and the source chips, the next thing to tap after Done or Undo.
                .toastsAtBottom()
                .navigationTitle("Inbox")
                .navigationBarTitleDisplayMode(.inline)
                .pageToolbar {
                    if let picked, let selection {
                        selectingToolbar(picked, selection)
                    } else if shell != nil {
                        phoneToolbar
                    } else {
                        ordinaryToolbar
                    }
                }
                // selecting: the bar at the bottom is the selection's (as in Mail), not the tabs'
                .toolbar(picked == nil ? .automatic : .hidden, for: .tabBar)
                // The chain is cut where its stages end (#25593): unoptimized, each modifier's slot holds all before it,
                // and the page's first render reached 523 KB of stack (512 KB budget, `MainPagesStackTests`).
                .stackSegment()
                .devScreen("inbox")
                .sheet(item: $composing) { d in ComposeView(draft: d, accounts: d.accounts ?? accounts) }
                .sheet(item: $editingDraft) { InboxDraftSheet(item: $0, accounts: accounts) }
                .sheet(item: $answering) { SessionlessCardSheet(interaction: $0) }
                .sheet(isPresented: $showingMutes) { InboxMutesView() }
                .sheet(isPresented: $showingRules) { InboxRulesView() }
                .sheet(isPresented: $showingFolders) { InboxFolderSettingsSheet() }
                .sheet(isPresented: $showingSubscriptions) { SubscriptionsSheet() }
                .sheet(isPresented: $showingBackgroundActivity) {
                    if let key = model.assistantMain { BackgroundActivitySheet(key: key) }
                }
                .inboxActionSheets(
                    actionSheets,
                    knownFolders: { itemProjection.knownFolders },
                    onTaskSheetCompleted: { picked = nil }
                )
                #if os(iOS)
                .accessibleConfirmationDialog(
                    String(localized: "Clean Up Stale Items?"),
                    isPresented: Binding(get: { duoSplit.confirmingStaleCleanup }, set: { duoSplit.confirmingStaleCleanup = $0 }),
                    titleVisibility: .visible,
                    hasCancel: true
                ) {
                    let stale = InboxDuoHelpers.staleItems(in: openItems, now: AppClock.now)
                    Button(String(localized: "Clean Up \(stale.count) Items"), role: .destructive) {
                        batch { store.clean(stale) }
                    }
                    Button("Cancel", role: .cancel) {}
                } message: {
                    let stale = InboxDuoHelpers.staleItems(in: openItems, now: AppClock.now)
                    Text(String(localized: "Marks \(stale.count) open inbox items older than 7 days as done. You can undo right after."))
                }
                #endif
                .stackSegment()
                .accessibleConfirmationDialog(String(localized: "Retry failed"),
                    isPresented: Binding(get: { retryConfirmation != nil }, set: { if !$0 { retryConfirmation = nil } }),
                    titleVisibility: .visible, hasCancel: true, presenting: retryConfirmation) { request in
                    Button("Retry") { confirm(request) }
                    Button("Cancel", role: .cancel) {}
                } message: { request in
                    Text("Retry \(request.targets.count) failed items? This can’t be undone.")
                }
                .stackSegment()
                .accessibleConfirmationDialog(InboxBulk.confirmTitle, isPresented: $confirming, titleVisibility: .visible, hasCancel: true) {
                    Button(InboxBulk.confirmButton(count: cleanScope.count)) { clean(confirmed: true) }
                        .accessibilityIdentifier("inbox.cleanConfirm")
                    Button("Cancel", role: .cancel) {}
                } message: {
                    Text(InboxBulk.confirmMessage(count: cleanScope.count, filters: filterNames, query: query))
                }
                // A group title's choices (#10422) in the page's dialog, as Clean up all's, not in a pull-down in the title:
                // on an iPhone a list title holding a menu is drawn as floating over the top scroll edge's film, and
                // after its batch the film stayed (#36577; docs/lessons/ios.md).
                .accessibleConfirmationDialog(groupClearing?.label ?? "", isPresented: Binding(get: { groupClearing != nil }, set: { if !$0 { groupClearing = nil } }),
                                              titleVisibility: .visible, hasCancel: true, presenting: groupClearing) { clear in
                    ForEach(clear.choices) { c in
                        Button(c.title) { batch(next: c.id == "group" ? nextGroupID(after: clear) : nil) { store.setDone(c.items, true) } }
                            .accessibilityIdentifier("inbox.groupClear." + c.id)
                    }
                    Button("Cancel", role: .cancel) {}
                } message: { clear in
                    Text(clear.note)
                }
                // Another assistant is current: the list is its inbox now. What was picked, opened or asked of the one
                // before goes (an item's page, the Muted and Rules lists, a rule's sheet: they read it and would write to
                // it), a source filter too (a mailbox or a connector of the one before would leave the list empty), and
                // Done's groups load their first pages again, from its history. A mail being written stays: it keeps
                // the assistant and the accounts it was started with (`ComposeDraft.manager`), and goes out through it.
                .onChange(of: model.assistantSwitches) {
                    retryConfirmation = nil
                    source = ""
                    storedFolder = ""
                    // This assistant's accounts as last kept (it may be offline), then as the hub has them.
                    accounts = InboxMailAccounts.cached(model.assistantManagerID)
                    foldersStore.syncScope()
                    Task {
                        await loadAccounts()
                        await foldersStore.load()
                    }
                    picked = nil
                    autoLoaded = []
                    showingMutes = false
                    showingRules = false
                    showingFolders = false
                    showingBackgroundActivity = false
                    actionSheets.resetForScopeChange()
                    editingDraft = nil
                    duoSplit.selected = nil
                    if !embedded, !path.isEmpty { path = NavigationPath() }
                    // its Inbox opens on Needs You, as any Inbox entered (#9053)
                    bar.enter(query)
                }
                .onChange(of: sourceVisibility) { _, visibility in keepSelectedFilterVisible(visibility) }
                // The section bar (#9053): text in the search shows All, clearing it brings the choice back.
                .onChange(of: query) { _, text in bar.search(text) }
                .onChange(of: layout.choice(.search)) { _, choice in
                    if choice == .hidden { query = ""; searchPresented = false }
                }
                // The Inbox entered again while this page stayed up (the place in front chosen again, a widget, a quick
                // action, its tab on visionOS): Needs You, as every entry opens, so a choice left on FYI or Done
                // can't hide new requests.
                // The list too, unless History is what was asked for (`openInboxHistory`).
                .onChange(of: model.inboxEntries) {
                    bar.enter(query)
                    history = model.inboxHistory != nil
                }
                .stackSegment()
                // History asked for (a link to the former Notifications page, #22964): shown, at the record named.
                .task(id: model.inboxHistory) {
                    guard let request = model.inboxHistory else { return }
                    picked = nil
                    historyFocus = request.focus
                    history = true
                    model.inboxHistory = nil
                }
                // Entered for the first time beneath an item (a place's kept path brought back): the list opens on the
                // item's choice, so Back lands where the item is. Later appearances keep the choice as it was.
                .onAppear {
                    keepSelectedFilterVisible(sourceVisibility)
                    guard !appeared else { return }
                    appeared = true
                    if let item = InboxBarLanding.shared.shown { land(on: item) }
                    #if DEBUG
                    if let choice = Self.debugChoice() { bar.pick(choice) }
                    // `-showInboxHistory YES` (`-inboxHistoryFocus <id>`): the History tab, at that record (screenshots).
                    if UserDefaults.standard.pref(.debugShowInboxHistory) {
                        historyFocus = UserDefaults.standard.pref(.debugInboxHistoryFocus)
                        history = true
                    }
                    #endif
                }
                // A plugin enabled or set up since: its sources' items open as it draws them.
                .task(id: extensionSource) { await InboxItemSlots.shared.reload(for: extensionSource) }
                .task(id: "\(model.assistantSwitches)/\(model.hubFeatures.contains("inbox_source_labels"))") { await loadSourceOptions() }
                // A link to one item (`/inbox/<id>`, #9926, HubPage.inboxItem): it opens once it is listed.
                .task(id: model.inboxToOpen) { await openLinkedItem() }
                .task {
                    store.reload()
                    await loadAccounts()
                    await foldersStore.load()
                    // A source kept from another time that no chip stands for now (a connector of another assistant's
                    // items): the list would be empty with nothing to turn off.
                    if !source.isEmpty, source != "feishu", !source.hasPrefix(InboxProjection.Filter.sourceLabelPrefix),
                       !model.hubFeatures.contains("inbox_source_labels"), store.listed, !accounts.contains(where: { $0.id == source }),
                       !connectorSources.contains(where: { $0.id == source }) { source = "" }
                    #if DEBUG
                    await runDebugLaunchOptions()
                    #endif
                }
    }

    // MARK: Governed Interactive Controls & Layout Projections

    /// Clear All, with what it covers and how many under the name: files every open item in view as dismissed; from
    /// `InboxBulk.confirmFrom` items on it asks first. One request, Undo after (docs/assistant/inbox.md「Clean up all」).
    var cleanButton: some View {
        let scope = cleanScope
        let unread = store.items.isEmpty
        let line = InboxBulk.scopeLine(filters: filterNames, query: query, count: scope.count,
                                       loading: unread && (store.loading || !store.listed), failed: unread && store.error != nil)
        return Button { clean(confirmed: false) } label: {
            Label("Clean up all", systemImage: Theme.Icon.cleanUpAll)
            if let line { Text(line) }
        }
        .disabled(scope.isEmpty)
        .accessibilityLabel(line.map { Text("Clean up all") + Text(verbatim: String(localized: ", ")) + Text($0) } ?? Text("Clean up all"))
        .accessibilityIdentifier("inbox.cleanUpAll")
    }

    /// By Source / By Channel / By Time (#2059) at the bar's end, as the Agents list's grouping (#7033); kept on this device.
    /// Done is always by when it was done and In Progress is never grouped, so the bar hides it under those two.
    var groupingMenu: some View {
        let labelText: String = switch grouping {
        case InboxGroups.Grouping.time.rawValue: String(localized: "By Time")
        case InboxGroups.Grouping.channel.rawValue: String(localized: "By Channel")
        default: String(localized: "By Source")
        }
        return Menu {
            Picker("Group By", selection: Binding(get: { grouping }, set: { g in
                Haptics.tap()
                grouping = g
            })) {
                Text("By Source").tag("")
                #if os(iOS)
                if horizontalSizeClass == .regular {
                    Text("By Channel").tag(InboxGroups.Grouping.channel.rawValue)
                }
                #endif
                Text("By Time").tag(InboxGroups.Grouping.time.rawValue)
            }
        } label: {
            ThemedIcon(Theme.Icon.capsuleGrouping)
                .font(Theme.Font.secondaryMedium)
                .foregroundStyle(Color.primary)
                .tapTargetFrame()
                .contentShape(.rect)
        }
        .labelOnlyMenu()
        .buttonStyle(.plain)
        .accessibilityIdentifier("inbox.grouping")
        .accessibilityLabel(String(localized: "Grouping: \(labelText)"))
    }

    /// "Show Older" under Done or in one of its groups: one more page.
    func olderRow(loading: Bool, auto: String? = nil, run: @escaping () -> Void) -> some View {
        Button(loading ? String(localized: "Loading…") : String(localized: "Show Older"), action: run)
            .disabled(loading)
            .lineLimit(1)
            .listRowSeparator(.hidden)
            .themedRow()
            .onAppear {
                guard let auto, !autoLoaded.contains(auto) else { return }
                autoLoaded.insert(auto)
                run()
            }
    }

    /// Done's title: opens / closes it under All (chosen alone on the bar, a heading that doesn't fold); "Jump To" lists
    /// its groups with their counts, and collapses or expands them all.
    func doneHeader(count: String, groups: [DoneGroup], folding: Bool, proxy: ScrollViewProxy) -> some View {
        let open = folds.isOpen("done")
        let title = Text(verbatim: "\(String(localized: "Done [Inbox View 59f6c8]")) · \(count)").font(Theme.Font.sectionHeader).foregroundStyle(.secondary)
        return HStack(spacing: Theme.Space.sm) {
            if folding {
                Button {
                    withAnimation(Theme.Motion.standard) { folds.toggle("done") }
                } label: {
                    HStack(spacing: Theme.Space.sm) {
                        title
                        DisclosureChevron(open: open).font(Theme.Font.labelHeavy).foregroundStyle(Theme.accent)
                        Spacer(minLength: 0)
                    }
                    .lineLimit(1)
                    .tapTargetHeight()
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("inbox.doneTitle")
            } else {
                title.lineLimit(1)
                    .tapTargetHeight()
                    .accessibilityAddTraits(.isHeader)
                    .accessibilityIdentifier("inbox.doneHeading")
                Spacer(minLength: 0)
            }
            if groups.count > 1 {
                Menu {
                    ForEach(groups) { g in
                        Button { jump(to: g, proxy: proxy) } label: { Text(g.group.title); Text(verbatim: g.plus ? "\(g.count)+" : "\(g.count)") }
                    }
                    Divider()
                    Button("Collapse All") { for g in groups { setGroupOpen("done", g.id, false) } }
                    Button("Expand All") { for g in groups { setGroupOpen("done", g.id, true) } }
                } label: {
                    Text("Jump To").font(Theme.Font.secondary).lineLimit(1)
                        .tapTargetHeight()
                        .scaledFrame(minWidth: Theme.Size.tapTarget, alignment: .trailing)
                        .frame(minWidth: Theme.Size.tapTarget, alignment: .trailing)
                        .contentShape(.rect)
                }
                .accessibilityIdentifier("inbox.jumpTo")
            }
        }
        .textCase(nil)
        .listRowVerticalInsets(Theme.Space.flush)
        .id("|done")
    }

    func sourcePicker(_ choices: [InboxProjection.Source]) -> some View {
        Picker("Source", selection: $storedSource) {
            Text("All").tag("")
            ForEach(choices) { choice in Text(choice.name).tag(choice.id) }
        }
    }

    func sourceMenu(_ choices: [InboxProjection.Source]) -> some View {
        Menu {
            sourcePicker(choices)
        } label: {
            Chip(text: choices.first(where: { $0.id == source })?.name ?? String(localized: "Source"),
                 symbol: Theme.Icon.connectors, look: source.isEmpty ? .neutral : .tint(Theme.accent))
                .tapTargetHeight()
        }
        .accessibilityIdentifier("inbox.sourceFilter")
    }

    @ViewBuilder var beautifulFilterChips: some View {
        filterChip(String(localized: "All"), on: source.isEmpty && kind.isEmpty) { source = ""; kind = "" }
        if layout.shows(.sourceScopes) && (!sourceOptions.isEmpty || !itemProjection.labelSources.isEmpty) {
            sourceMenu(sourceChoices)
        } else if layout.shows(.sourceScopes) {
            ForEach(sourceChoices) { choice in
                filterChip(choice.name, on: source == choice.id) { source = source == choice.id ? "" : choice.id }
            }
        }
        ForEach(Self.kinds, id: \.0) { k, title in
            if layout.shows(.filters) && sourceVisibility.shows(kind: k) {
                filterChip(title, on: kind == k) { kind = kind == k ? "" : k }
            }
        }
    }

    var plainFilters: some View {
        #if os(iOS)
        let isRegularSplit = horizontalSizeClass == .regular && !history && embedded
        let horizontalPadding = isRegularSplit ? Theme.Space.s : Theme.Space.l
        #else
        let horizontalPadding = Theme.Space.l
        #endif
        let scroll = ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.s) {
                chip(String(localized: "All"), on: source.isEmpty && kind.isEmpty) { source = ""; kind = "" }
                if layout.shows(.sourceScopes) && (!sourceOptions.isEmpty || !itemProjection.labelSources.isEmpty) {
                    sourceMenu(sourceChoices)
                } else if layout.shows(.sourceScopes) {
                    if sourceVisibility.lark {
                        chip(String(localized: "Lark [Inbox Event Views 7e4419]"), symbol: Theme.Icon.feishuChats, on: source == "feishu") { source = source == "feishu" ? "" : "feishu" }
                    }
                    ForEach(accounts) { a in
                        chip(Self.short(a.email), symbol: Theme.Icon.mail, on: source == a.id) { source = source == a.id ? "" : a.id }
                    }
                    ForEach(connectorSources, id: \.id) { c in
                        chip(c.name, symbol: Theme.Icon.connectors, on: source == c.id) { source = source == c.id ? "" : c.id }
                    }
                }
                if layout.shows(.sourceScopes) && layout.shows(.filters) {
                    Divider().scaledFrame(height: Theme.Size.badge)
                }
                ForEach(Self.kinds, id: \.0) { k, title in
                    if layout.shows(.filters) && sourceVisibility.shows(kind: k) {
                        chip(title, on: kind == k) { kind = kind == k ? "" : k }
                    }
                }
            }
            .padding(.horizontal, horizontalPadding)
        }
        #if os(iOS)
        if isRegularSplit {
            return AnyView(scroll.edgeFade(clear: Theme.Space.xs))
        } else {
            return AnyView(scroll)
        }
        #else
        return scroll
        #endif
    }

    func chip(_ title: String, symbol: String? = nil, badge: (count: Int, look: CountBadge.Look)? = nil, on: Bool,
              tinted: Bool = false, animated: Bool = true, action: @escaping () -> Void) -> some View {
        Button {
            if animated { withAnimation(Theme.Motion.standard) { action() } } else { action() }
            Haptics.tap()
        } label: {
            HStack(spacing: Theme.Space.xs) {
                if let symbol { ThemedIcon(symbol).font(Theme.Font.label) }
                Text(title)
                if let badge { CountBadge(count: badge.count, look: badge.look) }
            }
            .font(on ? Theme.Font.secondaryStrong : Theme.Font.secondary)
            .lineLimit(1)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.sm)
            .foregroundStyle(on ? (tinted ? Theme.accent : Color.white) : Color.primary)
            .background(on ? (tinted ? AnyShapeStyle(Theme.FilterCapsule.selection) : AnyShapeStyle(Theme.accent))
                           : AnyShapeStyle(Color.secondary.opacity(0.12)), in: .capsule)
        }
        .buttonStyle(.plain)
    }

    @ToolbarContentBuilder var ordinaryToolbar: some ToolbarContent {
        ToolbarItem(placement: .principal) { historyControl }
        if model.isMultiHub {
            ToolbarItem(placement: .topBarLeading) { HubSwitcher(compact: true) }
        }
        if !history {
            if layout.shows(.selectionActions) {
                ToolbarItem(placement: .topBarTrailing) { selectButton }
            }
            ToolbarItem(placement: .topBarTrailing) { moreMenu(selection: false) }
        }
        #if os(iOS)
        if history {
            ToolbarItem(placement: .topBarTrailing) { InboxHistoryKindMenu() }
        }
        #endif
    }

    @ToolbarContentBuilder var phoneToolbar: some ToolbarContent {
        ToolbarItem(placement: .principal) { historyControl }
        if !history {
            if layout.choice(.selectionActions) == .pinned {
                ToolbarItem(placement: .topBarTrailing) { selectButton }
            }
            ToolbarItem(placement: .topBarTrailing) { moreMenu(selection: true) }
        }
        #if os(iOS)
        if history {
            ToolbarItem(placement: .topBarTrailing) { InboxHistoryKindMenu() }
        }
        #endif
    }

    @ViewBuilder var historyControl: some View {
        if layout.shows(.history) {
            InboxViewSwitch(history: $history)
        } else if history {
            Button("Inbox") { history = false }
        } else {
            ConnectionTitle(title: String(localized: "Inbox"))
        }
    }

    var selectButton: some View {
        Button("Select") { withAnimation(Theme.Motion.standard) { picked = [] } }
            .disabled(pickable.isEmpty)
            .accessibilityIdentifier("inbox.select")
    }

    func moreMenu(selection: Bool, glass: Bool = false) -> some View {
        Menu {
            if layout.shows(.selectionActions, at: .more, native: selection ? .more : .pinned) { selectButton }
            if selection {
                if model.isMultiHub, let current = model.hub?.group {
                    Picker("hub", selection: Binding(get: { current }, set: { model.selectHub($0) })) {
                        ForEach(model.groupIDs, id: \.self) { g in
                            Label(model.groupName(g), systemImage: Theme.Icon.hubGroup).tag(g)
                        }
                    }
                    .accessibilityIdentifier("hub.switcher")
                }
                Divider()
            }
            layoutMenuItems
            if model.assistantMain != nil {
                Button { showingBackgroundActivity = true } label: {
                    Label("Background activity", systemImage: Theme.Icon.recent)
                }
                .accessibilityIdentifier("inbox-background-activity")
                Divider()
            }
            cleanButton
            #if os(iOS)
            if horizontalSizeClass == .regular {
                let staleCount = InboxDuoHelpers.staleItems(in: openItems, now: AppClock.now).count
                if staleCount > 0 {
                    Button { duoSplit.confirmingStaleCleanup = true } label: {
                        Label(String(localized: "Clean Up 7d+ Stale (\(staleCount))"), systemImage: Theme.Icon.time)
                    }
                    .accessibilityIdentifier("inbox.cleanStale")
                }
            }
            #endif
            Divider()
            if MailModule.access.offersMail {
                Button { composing = ComposeDraft(accountID: accounts.first?.id ?? "", manager: model.assistantManagerID, accounts: accounts) } label: { Label("New Email", systemImage: Theme.Icon.compose) }
                    .disabled(accounts.isEmpty)
            }
            Button { showingMutes = true } label: { Label("Muted [Inbox Mutes View e5e468]", systemImage: Theme.Icon.mute) }
            Button { showingRules = true } label: { Label("Rules [Inbox Policy]", systemImage: Theme.Icon.inboxRule) }
            if foldersStore.supported, layout.choice(.folders) != .hidden {
                Button { showingFolders = true } label: { Label("Folders…", systemImage: Theme.Icon.folder) }
                    .accessibilityIdentifier("inbox.foldersSettings")
            }
            if model.hubFeatures.contains(SubscriptionsUI.feature) {
                Button { showingSubscriptions = true } label: {
                    if model.hubFeatures.contains(SubscriptionsUI.sourcesFeature) {
                        Label("Inbox Sources", systemImage: Theme.Icon.subscriptions)
                    } else {
                        Label("Subscriptions [Source Subscriptions]", systemImage: Theme.Icon.subscriptions)
                    }
                }
                .accessibilityIdentifier("inbox.subscriptions")
            }
        } label: {
            #if os(iOS)
            if glass {
                DuoGlassCircleLabel(symbol: Theme.Icon.more)
            } else {
                ThemedIcon(Theme.Icon.moreMenu)
            }
            #else
            ThemedIcon(Theme.Icon.moreMenu)
            #endif
        }
        .accessibilityLabel("More")
        .accessibilityIdentifier("inbox.more")
    }

    @ViewBuilder var layoutMenuItems: some View {
        if layout.choice(.search) == .more {
            Button { searchPresented.toggle(); if !searchPresented { query = "" } } label: {
                Label("Search Inbox", systemImage: Theme.Icon.search)
            }
        }
        if layout.choice(.history) == .more {
            Button { history = true } label: { Label("History [Inbox]", systemImage: Theme.Icon.recent) }
        }
        if layout.choice(.filters) == .more {
            Picker("Inbox Filters", selection: $storedKind) {
                Text("All").tag("")
                ForEach(Self.kinds, id: \.0) { key, title in
                    if sourceVisibility.shows(kind: key) { Text(title).tag(key) }
                }
            }
        }
        if layout.choice(.sourceScopes) == .more { sourcePicker(sourceChoices) }
        if foldersShown, layout.choice(.folders) == .more {
            Picker("Folders", selection: $storedFolder) {
                Text("All folders").tag("")
                Text("Unfiled").tag(InboxFolders.unfiledFilter)
                ForEach(itemProjection.knownFolders, id: \.self) { folder in Text(folder).tag(folder) }
            }
        }
    }

    @ToolbarContentBuilder func selectingToolbar(_ picked: Set<String>, _ selection: InboxProjection.Selection) -> some ToolbarContent {
        let all = selection.all
        ToolbarItem(placement: .principal) {
            Text("\(selection.count) Selected").font(Theme.Font.heading).lineLimit(1)
        }
        if shell != nil {
            ToolbarItemGroup(placement: .bottomBar) {
                Button(all ? String(localized: "Deselect All") : String(localized: "Select All")) {
                    self.picked = all ? [] : picked.union(pickable.map(\.key))
                }
                .disabled(!selection.hasVisible)
                .accessibilityIdentifier("inbox.selectAll")
                Spacer()
            }
        } else {
            ToolbarItem(placement: .topBarLeading) {
                Button(all ? String(localized: "Deselect All") : String(localized: "Select All")) {
                    self.picked = all ? [] : picked.union(pickable.map(\.key))
                }
                .disabled(!selection.hasVisible)
                .accessibilityIdentifier("inbox.selectAll")
            }
        }
        ToolbarItem(placement: .topBarTrailing) {
            Button("Done") { withAnimation(Theme.Motion.standard) { self.picked = nil } }
                .accessibilityIdentifier("inbox.selectDone")
        }
        ToolbarItem(placement: .bottomBar) {
            ViewThatFits(in: .horizontal) {
                pickedBar(picked, selection: selection, words: true)
                pickedBar(picked, selection: selection, words: false)
            }
            .frame(maxWidth: .infinity)
        }
    }

    func pickedBar(_ picked: Set<String>, selection: InboxProjection.Selection, words: Bool) -> some View {
        var chosen: [InboxItem] { self.chosen(picked) }
        return HStack(spacing: Theme.Space.l) {
            Button {
                store.merge(chosen) { batch { self.picked = nil } }
            } label: {
                if words || selection.retryCount == 0 || !canRetrySelection { Text("Merge Rows") }
                else { Label("Merge Rows", systemImage: Theme.Icon.merged).labelStyle(.iconOnly) }
            }
            .disabled(!selection.canMerge)
            .accessibilityIdentifier("inbox.mergePicked")
            Menu {
                #if os(iOS)
                if horizontalSizeClass == .regular {
                    Button { actionSheets.linkingItems = chosen } label: {
                        Label(String(localized: "Link to Existing Task…"), systemImage: Theme.Icon.link)
                    }
                    Button { actionSheets.creatingTaskItems = chosen } label: {
                        Label(String(localized: "Create Core Task…"), systemImage: Theme.Icon.goal)
                    }
                    Divider()
                }
                #endif
                InboxDueButtons(add: { due in addTodos(chosen, due) }, pick: { actionSheets.todoRequest = InboxTodoRequest(items: chosen) { batch { self.picked = nil } } })
            } label: {
                if words {
                    Text("Add to To-Dos")
                } else {
                    Label("Add to To-Dos", systemImage: Theme.Icon.todo).labelStyle(.iconOnly)
                }
            }
            .disabled(selection.count == 0)
            .accessibilityLabel("Add to To-Dos")
            .accessibilityIdentifier("inbox.todoPicked")
            if selection.retryCount > 0 && canRetrySelection {
                Button {
                    retry()
                } label: {
                    if store.retryingFailed { ProgressView() }
                    else if words { Text("Retry failed") }
                    else { Label("Retry failed", systemImage: Theme.Icon.retry).labelStyle(.iconOnly) }
                }
                .accessibilityLabel("Retry failed")
                .accessibilityIdentifier("inbox.retryFailed")
                .disabled(store.retryingFailed)
            }
            Spacer(minLength: 0)
            Button("Mark as Done") {
                batch {
                    store.setDone(chosen, true)
                    self.picked = nil
                }
            }
            .disabled(selection.count == 0)
            .accessibilityIdentifier("inbox.markPickedDone")
        }
        .lineLimit(1)
        .buttonStyle(.borderless)
    }

    // MARK: List & Row Actions

    func groupHeader(_ section: String, _ g: InboxGroups.Group, count: Int, more: Bool = false, pickable: Bool,
                     clear: InboxGroupClear? = nil) -> some View {
        let open = groupOpen(section, g.key)
        let n = picked.map { p in g.items.filter { p.contains($0.key) }.count } ?? 0
        return HStack(spacing: Theme.Space.sm) {
            if picked != nil && pickable {
                Button { pickGroup(g.items) } label: {
                    ThemedIcon(n == 0 ? Theme.Icon.unchecked : n == g.items.count ? Theme.Icon.successFilled : Theme.Icon.partlyChecked)
                        .font(Theme.Font.heading)
                        .foregroundStyle(n == 0 ? Color.secondary : Theme.accent)
                        .tapTargetHeight()
                        .tapTargetOutset(.horizontal)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(String(localized: "Select All in \(g.title)"))
                .accessibilityIdentifier("inbox.pickGroup")
            }
            Button {
                withAnimation(Theme.Motion.standard) { setGroupOpen(section, g.key, !open) }
            } label: {
                HStack(spacing: Theme.Space.sm) {
                    DisclosureChevron(open: open).font(Theme.Font.labelHeavy).foregroundStyle(Theme.accent)
                    Text(g.title).font(Theme.Font.caption).foregroundStyle(.secondary)
                    Text(verbatim: more ? "\(count)+" : "\(count)").font(Theme.Font.caption).foregroundStyle(.tertiary)
                    Spacer(minLength: 0)
                }
                .lineLimit(1)
                .tapTargetHeight()
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("inbox.groupTitle")
            if n > 0 { Text("\(n) Picked").font(Theme.Font.caption).foregroundStyle(Theme.accent).lineLimit(1) }
            if let clear { groupClearButton(clear) }
        }
        .textCase(nil)
        .listRowVerticalInsets(Theme.Space.flush)
        .id(Self.groupID(section, g.key))
    }

    private func groupClearButton(_ clear: InboxGroupClear) -> some View {
        Button { groupClearing = clear } label: {
            HStack(spacing: Theme.Space.xxs) {
                Text(clear.label)
                ThemedIcon(Theme.Icon.pullDown).font(Theme.Font.labelStrong).accessibilityHidden(true)
            }
            .font(Theme.Font.secondary)
            .lineLimit(1)
            .fixedSize()
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.borderless)
        .accessibilityIdentifier("inbox.groupClear")
    }

    private func list(_ waitingAgents: [Interaction]) -> some View {
        let projection = itemProjection
        let share = InboxShare(byTier: kind == "agent" ? [:] : projection.byTier, agents: waitingAgents, done: projection.doneItems)
        let rows = InboxBar.Rows(projection, agents: waitingAgents.count, filter: InboxProjection.Filter(source: source, kind: kind, query: query, folder: activeFolder),
                                 history: store.history, doneDays: store.doneDays)
        let chosen = bar.chosen
        let empty = InboxBar.empty(rows, chosen: chosen, source: source, kind: kind, query: query, folder: activeFolder)
        let offline = model.assistantManagerOffline
        return ScrollViewReader { proxy in
        List {
            #if os(iOS)
            let sectionInset = horizontalSizeClass == .regular ? Theme.Space.flush : Theme.Space.page
            #else
            let sectionInset = Theme.Space.page
            #endif
            sectionBar(InboxBar.entries(rows, chosen: chosen))
                .listRowInsets(EdgeInsets(top: Theme.Space.xs, leading: sectionInset, bottom: Theme.Space.xs, trailing: sectionInset))
                .listRowSeparator(.hidden)
                .themedRow()
            if layout.shows(.filters) || layout.shows(.sourceScopes) {
                filters
                    .listRowInsets(EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.flush, bottom: Theme.Space.s, trailing: Theme.Space.flush))
                    .listRowSeparator(.hidden)
                    .themedRow()
            }
            if foldersShown, layout.shows(.folders) {
                InboxFolderBar(snapshot: projection.folderBar) { next in
                    storedFolder = next
                }
                .listRowInsets(EdgeInsets(top: Theme.Space.flush, leading: Theme.Space.flush, bottom: Theme.Space.s, trailing: Theme.Space.flush))
                .listRowSeparator(.hidden)
                .themedRow()
            }
            if let line = InboxTriageText.line(store.triage) {
                InboxTriageBanner(line: line, configurable: InboxTriageText.configurable(store.triage, mayChangeSettings: !model.isDemo))
                    .listRowInsets(EdgeInsets(top: 0, leading: Theme.Space.page, bottom: Theme.Space.s, trailing: Theme.Space.page))
                    .listRowSeparator(.hidden)
                    .listRowBackground(Color.clear)
            }
            if let unread = InboxTriageText.unread(store.triage) {
                InboxUnreadNotice(text: unread)
                    .listRowInsets(EdgeInsets(top: 0, leading: Theme.Space.page, bottom: Theme.Space.s, trailing: Theme.Space.page))
                    .listRowSeparator(.hidden)
                    .listRowBackground(Color.clear)
            }
            if let error = store.error, store.items.isEmpty {
                Label(error, systemImage: Theme.Icon.error).font(Theme.Font.caption).foregroundStyle(Theme.danger)
                    .themedRow()
            }
            if rows.open == 0 && !store.loading, let offline {
                AssistantOfflineNotice(manager: offline)
                    .listRowBackground(Color.clear)
                    .listRowSeparator(.hidden)
            } else if !store.loading, let empty {
                emptyState(empty)
                    .listRowBackground(Color.clear)
                    .listRowSeparator(.hidden)
            }
            ForEach(InboxItem.Tier.allCases.filter { InboxBar.shows($0, rows, chosen: chosen) }, id: \.self) { tier in
                let items = share.byTier[tier] ?? []
                let agents = tier == .action ? share.agents : []
                let groups = tier == .working ? [] : groupsOf(tier, in: projection)
                let folding = chosen == .all && tier.folds
                let open = !folding || folds.isOpen(tier.rawValue)
                let header = sectionHeader(tier.title, count: items.count + agents.count, key: tier.rawValue, folding: folding,
                                           clear: picked == nil ? InboxPage.clearTitle(tier).map { ($0, { store.setDone(items, true) }) } : nil)
                if titled(tier, groups: groups, agents: agents.count) {
                    Section { EmptyView() } header: { header }
                    if open {
                        if !agents.isEmpty {
                            let g = InboxGroups.Group(key: "agents", title: String(localized: "Agents Waiting on You"), items: [])
                            Section { if groupOpen(tier.rawValue, g.key) { ForEach(agents) { agentRow($0) } } } header: {
                                groupHeader(tier.rawValue, g, count: agents.count, pickable: false)
                            }
                        }
                        let names = filterNames
                        ForEach(groups) { g in
                            Section { if groupOpen(tier.rawValue, g.key) { ForEach(g.items, id: \.key) { row($0) } } } header: {
                                groupHeader(tier.rawValue, g, count: g.items.count, pickable: true,
                                            clear: picked == nil ? InboxGroupClear.make(tier, group: g, section: items, filters: names, query: query) : nil)
                            }
                        }
                    }
                } else {
                    Section {
                        if open {
                            ForEach(agents) { agentRow($0) }
                            ForEach(items, id: \.key) { row($0) }
                        }
                    } header: { header }
                }
            }
            if InboxBar.showsDone(rows, chosen: chosen) {
                let done = doneAll(projection)
                let days = store.doneDays
                let (dg, nextGroup) = doneGroups(done, days: days)
                let doneCount = days == nil ? done.count : dg.reduce(0) { $0 + $1.count }
                let more = days == nil ? store.historyMore && !store.history.isEmpty : nextGroup != nil || dg.contains { $0.plus }
                let count = more ? "\(doneCount)+" : "\(doneCount)"
                let filtered = !source.isEmpty || !kind.isEmpty || !query.isEmpty || !activeFolder.isEmpty
                let folding = chosen == .all
                let open = !folding || folds.isOpen("done")
                if dg.count > 1 {
                    Section {
                        doneHeader(count: count, groups: dg, folding: folding, proxy: proxy)
                            .listRowSeparator(.hidden)
                            .listRowBackground(Color.clear)
                            .accessibilityAddTraits(.isHeader)
                    }
                    if open {
                        ForEach(dg) { g in
                            Section {
                                if groupOpen("done", g.id) {
                                    ForEach(g.group.items, id: \.key) { row($0) }
                                    if days != nil && g.more && !filtered {
                                        olderRow(loading: store.groupLoading.contains(g.id), auto: g.id) { store.loadDoneGroup(g.id, range: g.range) }
                                    }
                                }
                            } header: {
                                groupHeader("done", g.group, count: g.count, more: g.plus, pickable: false)
                            }
                        }
                        if days == nil && store.historyMore && !store.history.isEmpty {
                            olderRow(loading: store.historyLoading) { store.loadOlderDone() }
                        }
                        if let nextGroup {
                            olderRow(loading: store.groupLoading.contains(nextGroup.id)) { store.loadDoneGroup(nextGroup.id, range: nextGroup.range) }
                        }
                    }
                } else {
                    Section {
                        if open {
                            ForEach(done, id: \.key) { row($0) }
                            if let nextGroup {
                                olderRow(loading: store.groupLoading.contains(nextGroup.id)) { store.loadDoneGroup(nextGroup.id, range: nextGroup.range) }
                            } else if days == nil && store.historyMore && !store.history.isEmpty {
                                olderRow(loading: store.historyLoading) { store.loadOlderDone() }
                            }
                        }
                    } header: {
                        doneHeader(count: count, groups: [], folding: folding, proxy: proxy)
                    }
                }
            }
        }
        .id(listGeneration)
        .onChange(of: empty == nil) { _, hasRows in
            if !hasRows { withTransaction(\.disablesAnimations, true) { listGeneration &+= 1 } }
        }
        .onScrollGeometryChange(for: Bool.self) { $0.contentOffset.y + $0.contentInsets.top > 1 } action: { _, away in scrolled = away }
        .task(id: listGeneration) {
            guard let id = reopenAt else { return }
            reopenAt = nil
            await Task.yield()
            withTransaction(\.disablesAnimations, true) { proxy.scrollTo(id, anchor: .top) }
        }
        .listStyle(.plain)
        .onScrollPhaseChange { _, phase in if phase == .interacting { jumping?.cancel() } }
        .themedPage()
        .refreshable { await store.refresh() }
        .overlay { if store.loading && store.items.isEmpty { ProgressView() } }
        .task(id: store.listed) { if store.listed { store.loadDoneDays() } }
        .onDisappear { jumping?.cancel() }
        .onChange(of: scrollTarget) { _, id in
            guard let id else { return }
            withAnimation(Theme.Motion.standard) { proxy.scrollTo(id, anchor: .top) }
            scrollTarget = nil
        }
        }
    }

    private func sectionHeader(_ title: String, count: Int, key: String, folding: Bool, clear: (String, () -> Void)?) -> some View {
        HStack(spacing: Theme.Space.sm) {
            if !folding {
                Text("\(title) · \(count)").font(Theme.Font.sectionHeader).foregroundStyle(key == "action" ? Color.primary : .secondary).lineLimit(1)
                    .tapTargetHeight()
                    .accessibilityAddTraits(.isHeader)
                    .accessibilityIdentifier("inbox.sectionHeading")
                Spacer(minLength: 0)
            } else {
            Button {
                withAnimation(Theme.Motion.standard) { folds.toggle(key) }
            } label: {
                HStack(spacing: Theme.Space.sm) {
                    Text("\(title) · \(count)").font(Theme.Font.sectionHeader).foregroundStyle(key == "action" ? Color.primary : .secondary)
                    DisclosureChevron(open: folds.isOpen(key)).font(Theme.Font.labelHeavy).foregroundStyle(Theme.accent)
                    Spacer(minLength: 0)
                }
                .lineLimit(1)
                .tapTargetHeight()
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("inbox.sectionTitle")
            }
            if let clear {
                Button { batch { clear.1() } } label: {
                    Text(clear.0).tapTargetHeight().contentShape(.rect)
                }
                .font(Theme.Font.secondary)
                .lineLimit(1)
                .buttonStyle(.borderless)
                .accessibilityIdentifier("inbox.clear")
            }
        }
        .textCase(nil)
        .listRowVerticalInsets(Theme.Space.flush)
    }

    private func agentRow(_ ix: Interaction) -> some View {
        Button { open(ix) } label: {
            InboxAgentRow(interaction: ix, machine: model.machine(ix.machineRef), machineName: model.machine(ix.machineRef)?.title ?? ix.machineID)
        }
        .buttonStyle(.plain)
        .disabled(picked != nil)
        .opacity(picked != nil ? Theme.Fade.unavailable : 1)
        .modifier(InboxRowLook())
        .accessibilityIdentifier("inbox.agentRow")
    }

    @ViewBuilder private func row(_ it: InboxItem) -> some View {
        let content = InboxRow(item: it, showAccount: accounts.count > 1, activeFolder: foldersShown ? activeFolder : nil, sending: store.sending.contains(it.key),
                               send: { text in Task { await store.send(it, text: text, changes: it.agent?.changes ?? []) } }, edit: { editingDraft = it })
        if let picked {
            let on = picked.contains(it.key)
            HStack(alignment: .top, spacing: Theme.Space.m) {
                if !it.isDone {
                    ThemedIcon(on ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                        .font(Theme.Font.heading)
                        .foregroundStyle(on ? Theme.accent : Color.secondary)
                        .scaledFrame(height: Theme.Size.avatar)
                }
                content.allowsHitTesting(false)
            }
            .contentShape(.rect)
            .onTapGesture { if !it.isDone { pick(it) } }
            .opacity(it.isDone ? Theme.Fade.unavailable : 1)
            .accessibilityElement(children: .combine)
            .accessibilityAddTraits(it.isDone ? [] : on ? [.isButton, .isSelected] : .isButton)
            .accessibilityIdentifier("inbox.pickRow")
            .modifier(InboxRowLook())
        } else {
        InboxSplitRowLink(item: it, split: duoSplit) {
            content
        }
            .swipeActions(edge: .trailing, allowsFullSwipe: true) {
                if it.isDone {
                    Button { store.setDone(it, false) } label: { Label("Move Back", systemImage: Theme.Icon.undo) }.tint(Theme.accent)
                } else {
                    Button { store.setDone(it, true) } label: { Label("Done [Inbox View 59f6c8]", systemImage: Theme.Icon.done) }.tint(Theme.positive)
                }
            }
            .contextMenu { rowMenu(it) }
            .modifier(InboxRowLook())
        }
    }

    @ViewBuilder private func rowMenu(_ it: InboxItem) -> some View {
        if it.isDone {
            Button { store.setDone(it, false) } label: { Label("Move Back", systemImage: Theme.Icon.undo) }
        } else {
            Button { store.setDone(it, true) } label: { Label("Done [Inbox View 59f6c8]", systemImage: Theme.Icon.done) }
            #if os(iOS)
            if horizontalSizeClass == .regular {
                Button { actionSheets.linkingItems = [it] } label: {
                    Label(String(localized: "Link to Task…"), systemImage: Theme.Icon.link)
                }
                Button { actionSheets.creatingTaskItems = [it] } label: {
                    Label(String(localized: "Create Task…"), systemImage: Theme.Icon.goal)
                }
            }
            #endif
            Menu {
                InboxDueButtons(add: { store.addTodos([it], due: $0) }, pick: { actionSheets.todoRequest = InboxTodoRequest(items: [it]) })
            } label: { Label("Add to To-Dos", systemImage: Theme.Icon.todo) }
        }
        if foldersStore.supported {
            Section {
                Button { actionSheets.movingFolder = it } label: {
                    Label("Move to folder…", systemImage: Theme.Icon.folder)
                    if let folder = it.folder, !folder.isEmpty { Text(verbatim: folder) }
                }
                .accessibilityIdentifier("inbox.row.moveFolder")
            }
        }
        if let mutes = it.mutes, !mutes.isEmpty {
            Section {
                ForEach(mutes, id: \.self) { m in
                    Button { store.mute(it, m) } label: {
                        Label(m.title, systemImage: Theme.Icon.mute)
                        Text(m.shortName)
                    }
                }
            }
            Section { InboxRuleButtons(item: it) { actionSheets.ruling = $0 } }
        }
    }
}

// MARK: - Governed Row & Draft Action Extensions

/// Bridges an Inbox row between Duo side-by-side split (selection tap + highlight) and compact stack push (`NavigationLink`).
struct InboxSplitRowLink<Content: View>: View {
    @Environment(\.inDuoSplitMaster) private var inSplit
    var item: InboxItem
    var split: DuoInboxSplitState
    @ViewBuilder var content: () -> Content

    var body: some View {
        if inSplit {
            DuoSplitRowLink(
                isSelected: split.selected?.key == item.key,
                highlight: .roundedBackground
            ) {
                Button {
                    Haptics.tap()
                    split.selected = item
                } label: {
                    content()
                }
            } compact: {
                EmptyView()
            }
        } else {
            content()
                .background { NavigationLink(value: item) { EmptyView() }.opacity(0) }
        }
    }
}

extension InboxRow {
    var countBadge: some View {
        CountBadge(count: item.count, look: item.kind == "mention" ? .accent : .neutral)
    }

    func sourceBrandBadge(_ brand: String) -> some View {
        BrandBadge(brand)
    }
}

extension InboxDraftCard {
    /// BeautifulUI's RecommendationCard actions: Edit secondary, Send the accent.
    var beautifulActions: some View {
        HStack(spacing: Theme.Space.s) {
            Spacer(minLength: 0)
            if let edit {
                Button("Edit [Inbox Event Views 37090f]", action: edit).buttonStyle(.bui(.secondary)).lineLimit(1)
            }
            Button(action: send) {
                HStack(spacing: Theme.Space.xs) {
                    if sending { BUISpinner(size: Theme.Size.dotXL) }
                    Text("Send").lineLimit(1)
                }
            }
            .buttonStyle(.bui(.accent))
            .disabled(sending)
            .accessibilityLabel("Send the AI twin's draft reply")
        }
    }

    var plainActions: some View {
        HStack(spacing: Theme.Space.s) {
            Spacer(minLength: 0)
            if let edit {
                Button(action: edit) {
                    Text("Edit [Inbox Event Views 37090f]").font(Theme.Font.secondaryMedium).lineLimit(1)
                        .padding(.horizontal, Theme.Space.l).padding(.vertical, Theme.Space.sm)
                        .foregroundStyle(Theme.accent)
                        .background(Theme.accent.opacity(0.12), in: .capsule)
                }
                .buttonStyle(.borderless)
            }
            Button(action: send) {
                HStack(spacing: Theme.Space.xs) {
                    if sending { ProgressView().controlSize(.mini).tint(.white) } else { ThemedIcon(Theme.Icon.sendMail).font(Theme.Font.label) }
                    Text("Send")
                }
                .font(Theme.Font.secondaryStrong).lineLimit(1)
                .padding(.horizontal, Theme.Space.l).padding(.vertical, Theme.Space.sm)
                .foregroundStyle(.white)
                .background(Theme.accent, in: .capsule)
            }
            .buttonStyle(.borderless)
            .disabled(sending)
            .accessibilityLabel("Send the AI twin's draft reply")
        }
    }
}

// MARK: - Governed Detail Toolbar, Menus & Layout Projections

extension InboxDetailView {
    @ViewBuilder var body: some View {
        page
            .sheet(isPresented: $drafting) {
                InboxDraftSheet(item: current, accounts: accounts, onSent: { dismiss() })
            }
            .sheet(isPresented: $handingOff) { InboxHandOffSheet(item: current) }
            .sheet(isPresented: $sameMatter) { InboxSameMatterPicker(item: current, tree: nil) }
            .inboxActionSheets(
                actionSheets,
                knownFolders: { InboxFolders.knownFolders(items: InboxStore.shared.scopedItems.map(\.folderFields)) }
            )
            #if os(iOS)
            .onChange(of: Self.identity(for: item)) { oldKey, newKey in
                expandedSourceKey = nil
                slot.detailIdentityChanged(from: oldKey, to: newKey)
            }
            #endif
            .task(id: Self.identity(for: item)) { await InboxKBChats.shared.load(current) }
            #if DEBUG
            .task {
                switch UserDefaults.standard.pref(.debugShowInboxAction) {
                case "draft": drafting = true
                case "handoff": handingOff = true
                default: break
                }
            }
            #endif
            .pageToolbar {
                #if os(iOS)
                if !inSplitDetail {
                    ToolbarItem(placement: .topBarTrailing) {
                        detailMoreMenu
                    }
                    if layout.shows(.detailStatus, native: shell == nil ? .pinned : .more) {
                        ToolbarItem(placement: .topBarTrailing) { detailStatusButton }
                    }
                    if !current.isDone, layout.choice(.createTodo) == .pinned {
                        ToolbarItem(placement: .topBarTrailing) { createTodoMenu }
                    }
                }
                #else
                ToolbarItem(placement: .topBarTrailing) {
                    detailMoreMenu
                }
                if layout.shows(.detailStatus, native: shell == nil ? .pinned : .more) {
                    ToolbarItem(placement: .topBarTrailing) { detailStatusButton }
                }
                if !current.isDone, layout.choice(.createTodo) == .pinned {
                    ToolbarItem(placement: .topBarTrailing) { createTodoMenu }
                }
                #endif
            }
            .environment(\.inboxQuotePlacement, layout.choice(.replyQuote))
    }

    var detailMoreMenu: some View { detailMoreMenu(glass: false) }

    func detailMoreMenu(glass: Bool) -> some View {
        Menu {
            detailLayoutItems
            if InboxFoldersStore.shared.supported {
                Button { actionSheets.movingFolder = current } label: {
                    Label("Move to folder…", systemImage: Theme.Icon.folder)
                    if let folder = current.folder, !folder.isEmpty { Text(verbatim: folder) }
                }
                .accessibilityIdentifier("inbox.detail.moveFolder")
            }
            if let mutes = current.mutes, !mutes.isEmpty {
                InboxRuleButtons(item: current) { actionSheets.ruling = $0 }
            }
            Button { sameMatter = true } label: { Label("Same matter as…", systemImage: Theme.Icon.link) }
                .accessibilityIdentifier("inbox.detail.sameMatter")
            #if os(iOS)
            if horizontalSizeClass == .regular {
                Divider()
                Button { actionSheets.linkingItems = [current] } label: {
                    Label(String(localized: "Link to Task…"), systemImage: Theme.Icon.goal)
                }
                .accessibilityIdentifier("inbox.detail.linkTask")
                Button { actionSheets.creatingTaskItems = [current] } label: {
                    Label(String(localized: "Create Task…"), systemImage: Theme.Icon.add)
                }
                .accessibilityIdentifier("inbox.detail.createTask")
            }
            #endif
            InboxKBChatButton(item: current)
        } label: {
            #if os(iOS)
            if glass {
                DuoGlassCircleLabel(symbol: Theme.Icon.more)
            } else {
                ThemedIcon(Theme.Icon.moreMenu)
            }
            #else
            ThemedIcon(Theme.Icon.moreMenu)
            #endif
        }
            .accessibilityLabel("More")
            .accessibilityIdentifier("inbox.detail.more")
    }

    var detailStatusButton: some View {
        Button {
            toggleDetailDone()
        } label: {
            Label(current.isDone ? String(localized: "Move Back") : String(localized: "Done [Inbox View 59f6c8]"),
                  systemImage: current.isDone ? Theme.Icon.undo : Theme.Icon.done)
        }
        .accessibilityIdentifier("inbox.detail.done")
    }

    #if os(iOS)
    var detailStatusGlassButton: some View {
        DuoGlassCircleButton(
            symbol: current.isDone ? Theme.Icon.undo : Theme.Icon.done,
            label: current.isDone ? String(localized: "Move Back") : String(localized: "Done [Inbox View 59f6c8]"),
            id: "inbox.detail.done",
            tint: current.isDone ? .primary : Theme.accent
        ) {
            toggleDetailDone()
        }
    }
    #endif

    var createTodoMenu: some View { createTodoMenu(glass: false) }

    func createTodoMenu(glass: Bool) -> some View {
        Menu {
            InboxDueButtons(add: { InboxStore.shared.addTodos([current], due: $0) { dismiss() } },
                            pick: { actionSheets.todoRequest = InboxTodoRequest(items: [current]) { dismiss() } })
        } label: {
            #if os(iOS)
            if glass {
                DuoGlassCircleLabel(symbol: Theme.Icon.todo)
            } else {
                Label("Add to To-Dos", systemImage: Theme.Icon.todo)
            }
            #else
            Label("Add to To-Dos", systemImage: Theme.Icon.todo)
            #endif
        }
    }

    @ViewBuilder var detailLayoutItems: some View {
        if layout.shows(.detailStatus, at: .more, native: shell == nil ? .pinned : .more) {
            detailStatusButton
            Divider()
        }
        if !current.isDone, layout.shows(.createTodo, at: .more, native: .more) {
            createTodoMenu
        }
        if layout.choice(.handOff) == .more, current.isEvent || !current.isAssistantRow {
            Button { handingOff = true } label: { Label("Hand to AI", systemImage: Theme.Icon.handToAI) }
        }
        if layout.choice(.openSource) == .more {
            if current.isEvent {
                NavigationLink(value: InboxSourceRoute(item: current, position: nil, uid: nil)) {
                    Label("View original", systemImage: Theme.Icon.openDocument)
                }
            }
            #if os(iOS)
            if !current.isEvent, usesCollapsibleSource {
                Button(action: toggleOriginalSource) { Label("View original", systemImage: Theme.Icon.openDocument) }
            }
            #endif
        }
    }

    /// An event (inbox phase 1: recap, a suggestion, the chain) opens as its own page, the source behind 'view original';
    /// anything else keeps the actions over its body, with an ordinary native chat or mail collapsed on iOS until opened.
    @ViewBuilder var page: some View {
        let base = Group {
            if current.isEvent {
                #if os(iOS)
                InboxEventPage(item: current, accounts: accounts, draft: { drafting = true },
                               showsSource: layout.shows(.openSource), showsHandOff: layout.shows(.handOff))
                    .duoDetailTitle(current.title, suppressed: inSplitDetail)
                #else
                InboxEventPage(item: current, accounts: accounts, draft: { drafting = true },
                               showsSource: layout.shows(.openSource), showsHandOff: layout.shows(.handOff))
                    .navigationTitle(current.title)
                    .navigationBarTitleDisplayMode(.inline)
                #endif
            } else {
                InboxItemSlotContent(item: current, slot: slot) { nonEventBody }
                    .safeAreaInset(edge: .top, spacing: 0) {
                        InboxActionBar(item: current, draft: { drafting = true },
                                       handOff: layout.shows(.handOff) ? { handingOff = true } : nil)
                    }
                    .textLookupSurface("inbox")
            }
        }
        #if os(iOS)
        let withSwitcher = Group {
            if let onSwitchItem {
                base.safeAreaInset(edge: .top, spacing: Theme.Space.flush) {
                    InboxChatSiblingBar(current: current, onSelect: onSwitchItem)
                }
            } else {
                base
            }
        }
        withSwitcher
            .duoSplitDetailHeaderChrome(active: inSplitDetail, title: current.title, surfaceColor: Theme.pageBackground) {
                if !current.isDone, layout.choice(.createTodo) == .pinned {
                    createTodoMenu(glass: true)
                }
                if layout.shows(.detailStatus, native: shell == nil ? .pinned : .more) {
                    detailStatusGlassButton
                }
                detailMoreMenu(glass: true)
            }
        #else
        base
        #endif
    }

    #if os(iOS)
    /// Only the expanded branch mentions the source views: `InboxItemSlotContent` can evaluate its plain content eagerly,
    /// so neither a chat nor a mail reader may be constructed while this row is collapsed.
    @ViewBuilder var collapsibleSource: some View {
        Group {
            if showsOriginalSource {
                originalSource
            } else if current.hasTaskLinksContent {
                ScrollView {
                    InboxTaskLinksView(item: current)
                        .padding(.horizontal, Theme.Space.page)
                        .padding(.vertical, Theme.Space.m)
                }
                .navigationTitle(current.title)
                .navigationBarTitleDisplayMode(.inline)
            } else {
                Spacer()
                    .navigationTitle(current.title)
                    .navigationBarTitleDisplayMode(.inline)
            }
        }
        .safeAreaInset(edge: .top, spacing: Theme.Space.flush) {
            if layout.shows(.openSource) { sourceDisclosure }
        }
    }

    var sourceDisclosure: some View {
        Button(action: toggleOriginalSource) {
            HStack(spacing: Theme.Space.s) {
                Text(sourcePreview)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                Spacer(minLength: Theme.Space.s)
                DisclosureLabel(kind: .raw, open: showsOriginalSource)
                    .fixedSize()
                    .layoutPriority(1)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, Theme.Space.page)
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityValue(showsOriginalSource ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
        .accessibilityIdentifier("inbox.detail.source")
        .background(.bar)
        .overlay(alignment: .bottom) { Divider() }
    }
    #endif
}
