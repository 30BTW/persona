import BeautifulUI
import PersonaModuleAPI
import SwiftUI
import PersonaWire

@MainActor final class InboxAccountState: ObservableObject {
    @Published var accounts = InboxMailAccounts.cached(AppModel.shared.assistantManagerID)
}

/// The mail accounts the inbox's filters and New Email offer: the current assistant's (each manager keeps its own
/// sources, docs/assistant/managers.md "Pages"), kept for the next launch apart for each assistant; the default's
/// under the name they always had.
@MainActor enum InboxMailAccounts {
    static func cacheName(_ manager: String?) -> String { manager.map { "mail-accounts." + $0 } ?? "mail-accounts" }

    static func cached(_ manager: String?) -> [MailAccount] {
        StateCache.load(cacheName(manager), as: [MailAccount].self) ?? []
    }

    /// The accounts of `manager` (nil: the default's) as the hub has them now, kept; nil when they can't be read, or
    /// when another assistant became current meanwhile (they are not the page's any more).
    /// With the hub's mail module off (`MailAccess.storedOnly`, #15995) nothing is asked: the accounts kept from before
    /// still name the Inbox's mail groups and filters.
    static func read(_ model: AppModel, access: MailAccess? = nil) async -> [MailAccount]? {
        let manager = model.assistantManagerID
        guard (access ?? MailModule.access).offersMail else { return nil }
        guard let api = model.api?.manager(manager), let accounts = try? await api.mailAccounts(),
              manager == model.assistantManagerID else { return nil }
        StateCache.save(cacheName(manager), accounts)
        return accounts
    }
}

/// A waiting session pushes only on its own hub's Assistant stack. Another group's card keeps the old open, which
/// selects that group's Persona for an assistant conversation instead of leaving a foreign route on this hub's stack.
@MainActor enum InboxWaitingOpen {
    static func session(_ key: SessionKey, currentHub: String?, push: ((InboxChatRoute) -> Void)?, open: () -> Void) {
        if let push, key.group == currentHub {
            push(InboxChatRoute(key: key, manager: nil))
        } else {
            open()
        }
    }
}

/// Split-pane selection and stale-cleanup confirmation holder for `InboxPage` on Duo/wide screens (kept as a single
/// reference pointer to stay within `InboxPage`'s stack budget).
@Observable @MainActor
final class DuoInboxSplitState {
    var selected: InboxItem?
    var confirmingStaleCleanup = false
    init() {}
}

/// The Inbox's title spot (#22964): its two views, the list and History (what Persona told you, which had a page of its
/// own, Notifications, before), as a segmented control. It takes the title's place, so the shell's floating pill says the
/// hub's link while it is down, as it does over any title that does not say it itself (`titleSaysLink`).
struct InboxViewSwitch: View {
    @Binding var history: Bool

    var body: some View {
        #if os(iOS)
        SegmentedChoice(String(localized: "Inbox or History [Inbox]"),
                        [(value: false, label: String(localized: "Inbox")),
                         (value: true, label: String(localized: "History [Inbox]"))],
                        selection: $history)
            .fixedSize()
            .accessibilityIdentifier("inbox.views")
        #else
        ConnectionTitle(title: String(localized: "Inbox")) // visionOS has no History tab
        #endif
    }
}

/// Shared empty detail placeholder for both `InboxView` (`SplitNavigation`) and `InboxPage` (`DuoMasterDetail`).
enum InboxSplitPlaceholder {
    @MainActor static var view: some View {
        SplitPlaceholder(
            symbol: Theme.Icon.inbox,
            title: String(localized: "Pick an Item"),
            message: String(localized: "Tap an item in the list on the left to see its details here.")
        )
    }
}

/// Adapts Inbox filter & source chips to horizontal scroll inside narrow `DuoMasterDetail` master columns (~302 pt)
/// so long mailbox addresses (`me@example.com`) and tier chips never clip at the split divider.
struct InboxFiltersAdaptiveContainer<FlowContent: View, StripContent: View>: View {
    @Environment(\.inDuoSplitMaster) private var inSplit
    @ViewBuilder var flow: () -> FlowContent
    @ViewBuilder var strip: () -> StripContent

    var body: some View {
        if inSplit {
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: Theme.Space.xs) {
                    strip()
                }
                .padding(.horizontal, Theme.Space.s)
            }
            .edgeFade()
        } else {
            flow()
        }
    }
}

/// A group of Done (#2969): its items loaded so far, its count (the hub's when it has day counts), whether the count reads
/// "n+" (`plus`), whether more of its items can load (`more`) and its time range (where its pages start).
struct DoneGroup: Identifiable {
    var group: InboxGroups.Group
    var count: Int
    var plus: Bool
    var more: Bool
    var range: (start: Date?, end: Date?)
    var id: String { group.key }
}

// MARK: - InboxPage projection, split selection, filtering, empty states, grouping & Done helpers

extension InboxPage {
    /// The kind filters, by key.
    static let kinds = [("mention", String(localized: "@Me")), ("dm", String(localized: "DMs")), ("group", String(localized: "Group chat")), ("mail", String(localized: "Mail [Assistant View 3d708e]")), ("agent", String(localized: "Agent"))]

    var hasFiledItems: Bool {
        itemMemo.hasFiledItem(store.items, scope: model.assistantScope, revision: store.itemsRevision)
    }

    var foldersShown: Bool {
        foldersStore.isVisible(hasFiledItems: hasFiledItems)
    }

    var itemProjection: InboxProjection {
        let mode = picked == nil ? nil : grouping
        let day = mode == InboxGroups.Grouping.time.rawValue ? Calendar.current.startOfDay(for: AppClock.now) : nil
        return itemMemo(store.items, filter: .init(source: source, kind: kind, query: query, folder: activeFolder,
                                                  scope: model.assistantScope, selectionGrouping: mode, groupingDay: day), revision: store.itemsRevision)
    }

    var openItems: [InboxItem] { itemProjection.openItems }

    /// The hub's connectors with items in the list (GitHub…), one filter each; none, no chip.
    var connectorSources: [InboxProjection.Source] { itemProjection.connectorSources }

    /// The current assistant's agents (and the assistant) waiting for an answer, an approval or a plan review: they need
    /// the user too, so they head Needs You. Opening one goes to its chat; the Agents tab stays as it is.
    var waitingAgents: [Interaction] {
        InboxBar.waiting(model.scopedInteractions, source: source, kind: kind, query: query, folder: activeFolder, muted: model.isMuted)
    }

    #if os(iOS)
    /// Visible open items ordered by the currently active section and grouping so keyboard navigation (`⌥J`/`⌥K`/`⌥E`)
    /// and post-done selection advancement always follow the user's on-screen list order.
    var visibleSplitItems: [InboxItem] {
        let projection = itemProjection
        let orderedTiers: [InboxItem.Tier] = switch bar.chosen {
        case .action: [.action]
        case .working: [.working]
        case .fyi: [.fyi]
        case .noise: [.noise]
        case .done: []
        case .all: [.action, .working, .fyi, .noise]
        }
        guard kind != "agent" else { return [] }
        var out: [InboxItem] = []
        for tier in orderedTiers {
            if tier == .working {
                out.append(contentsOf: projection.byTier[tier] ?? [])
            } else {
                for g in groupsOf(tier, in: projection) {
                    out.append(contentsOf: g.items)
                }
            }
        }
        return out
    }

    /// Picks the first visible row in the currently shown Inbox section so the left highlight and right detail stay aligned.
    var firstSplitSelection: InboxItem? {
        if let first = visibleSplitItems.first { return first }
        let projection = itemProjection
        guard kind != "agent" else { return openItems.first }
        if let first = groupsOf(.action, in: projection).first?.items.first {
            return first
        }
        if let first = groupsOf(.fyi, in: projection).first?.items.first {
            return first
        }
        return openItems.first
    }

    func advanceAfterDismissingSplitItem() {
        let items = visibleSplitItems
        guard let current = duoSplit.selected,
              let idx = items.firstIndex(where: { $0.key == current.key }) else {
            duoSplit.selected = items.first
            return
        }
        if idx + 1 < items.count {
            duoSplit.selected = items[idx + 1]
        } else if idx > 0 {
            duoSplit.selected = items[idx - 1]
        } else {
            duoSplit.selected = nil
        }
    }

    var hasActiveInboxModal: Bool {
        showingMutes || showingRules || showingFolders || showingSubscriptions || showingBackgroundActivity
            || composing != nil || editingDraft != nil || searchPresented || !query.isEmpty
            || actionSheets.hasActiveSheet || duoSplit.confirmingStaleCleanup
            || picked != nil
    }

    /// Isolated stack segment for regular-width Inbox two-column split so compact iPhones keep their exact
    /// `origin/main` first-render stack depth (`MainPagesStackTests`, P0-1).
    @inline(never) func embeddedSplitBody() -> AnyView {
        DuoMasterDetail(
            selection: $duoSplit.selected,
            firstSelection: firstSplitSelection,
            onDismissDetail: advanceAfterDismissingSplitItem
        ) {
            page
                .environment(\.feishuOpen) { path.append($0) }
                .feishuHandlesLinks { path.append($0) }
        } detail: { item in
            InboxDetailView(item: item, accounts: accounts, app: model, onSwitchItem: { duoSplit.selected = $0 })
                .id(InboxDetailView.identity(for: item))
                .feishuHandlesLinks({ path.append($0) }, manager: model.linkManager(item.manager))
                .modifier(InboxDestinationEnvironment(chat: pushChat, openFeishu: { path.append($0) }))
                .navigationDestination(for: InboxSourceRoute.self) {
                    InboxSourcePage(route: $0, accounts: accounts, app: model).splitDetailPage()
                        .feishuHandlesLinks({ path.append($0) }, manager: model.linkManager($0.item.manager))
                        .modifier(InboxDestinationEnvironment(chat: pushChat, openFeishu: { path.append($0) }))
                }
                .navigationDestination(for: FeishuRoute.self) {
                    FeishuRouteView(route: $0).splitDetailPage()
                        .feishuHandlesLinks({ path.append($0) }, manager: $0.manager)
                        .modifier(InboxDestinationEnvironment(chat: pushChat, openFeishu: { path.append($0) }))
                }
                .extensionPushDestination()
                .onAppear { InboxBarLanding.shared.appeared(item) }
                .onDisappear { InboxBarLanding.shared.disappeared(item) }
        } placeholder: {
            InboxSplitPlaceholder.view
        }
        .background {
            if !hasActiveInboxModal {
                duoKeyboardShortcuts
            }
        }
        .stackSegment()
    }

    func stepSplitSelection(_ delta: Int) {
        guard horizontalSizeClass == .regular, !hasActiveInboxModal else { return }
        let items = visibleSplitItems
        guard !items.isEmpty else { return }
        guard let current = duoSplit.selected,
              let idx = items.firstIndex(where: { $0.key == current.key }) else {
            duoSplit.selected = delta >= 0 ? items.first : items.last
            return
        }
        let next = min(max(idx + delta, 0), items.count - 1)
        duoSplit.selected = items[next]
    }

    func markSplitSelectedDone() {
        guard horizontalSizeClass == .regular, !hasActiveInboxModal else { return }
        guard let current = duoSplit.selected, !current.isDone else { return }
        let items = visibleSplitItems
        let nextItem: InboxItem? = {
            guard let idx = items.firstIndex(where: { $0.key == current.key }) else { return nil }
            if idx + 1 < items.count { return items[idx + 1] }
            if idx > 0 { return items[idx - 1] }
            return nil
        }()
        store.setDone(current, true)
        duoSplit.selected = nextItem
    }
    #endif

    // MARK: Groups (#2059)

    /// The sections' parts, as the list draws them.
    var share: InboxShare {
        InboxShare(byTier: kind == "agent" ? [:] : itemProjection.byTier, agents: waitingAgents, done: itemProjection.doneItems)
    }

    var groupFolds: [String: Bool] { (try? JSONDecoder().decode([String: Bool].self, from: Data(groupFoldsJSON.utf8))) ?? [:] }

    static func groupID(_ section: String, _ key: String) -> String { InboxProjection.Visibility.groupID(section, key) }

    func groupOpen(_ section: String, _ key: String) -> Bool {
        groupFolds[Self.groupID(section, key)] ?? InboxGroups.openAtFirst(section: section, key: key)
    }

    func setGroupOpen(_ section: String, _ key: String, _ open: Bool) {
        var f = groupFolds
        f[Self.groupID(section, key)] = open
        groupFoldsJSON = (try? JSONEncoder().encode(f)).flatMap { String(data: $0, encoding: .utf8) } ?? ""
    }

    /// A section's items by source (the chips' order), by channel/conversation, or by time, cached on `projection` (P4).
    func groupsOf(_ tier: InboxItem.Tier, in projection: InboxProjection) -> [InboxGroups.Group] {
        guard kind != "agent" else { return [] }
        return projection.groups(for: tier, grouping: grouping, accounts: accounts, now: AppClock.now)
    }

    /// Whether a section shows its groups' titles: two groups or more, or the agents waiting above its items.
    func titled(_ tier: InboxItem.Tier, groups: [InboxGroups.Group], agents: Int) -> Bool {
        InboxProjection.Visibility.titled(tier, groups: groups.count, hasAgents: agents > 0)
    }

    /// The title after `clear`'s group in its section as the list shows it now (nil after the last): the list's top after
    /// that group's batch.
    func nextGroupID(after clear: InboxGroupClear) -> String? {
        let groups = groupsOf(clear.tier, in: itemProjection)
        guard let i = groups.firstIndex(where: { $0.key == clear.group }), i + 1 < groups.count else { return nil }
        return Self.groupID(clear.tier.rawValue, groups[i + 1].key)
    }

    /// A batch filed from the list (a group title's choice, a section's own button, Mark as Done on a selection, Clean up
    /// all; #36577): the rows leave, unanimated, and the list is a new one. On an iPhone the top scroll edge's film from a
    /// title stuck before a batch could stay over the page, rows or not, until the list was rebuilt (History and back); the
    /// film is the list's own, so a new list has none. Its place: the next group's title at the top after a group's
    /// batch from a scrolled list (`next`), else the list's top. Undo only brings rows back and keeps the list.
    func batch(next: String? = nil, _ file: () -> Void) {
        reopenAt = scrolled ? next : nil
        withTransaction(\.disablesAnimations, true) {
            file()
            listGeneration &+= 1
        }
    }

    func pickGroup(_ items: [InboxItem]) {
        guard var p = picked else { return }
        let keys = items.map(\.key)
        if keys.allSatisfy(p.contains) { p.subtract(keys) } else { p.formUnion(keys) }
        picked = p
        Haptics.tap()
    }

    // MARK: Select (#2059)

    /// What Select can pick: the open items in sight (the section the bar shows, or under All the sections shown open;
    /// In Progress is always open; in the groups shown open). The agents waiting and the done items stay as they are,
    /// dimmed. What was picked stays picked when the bar's choice changes.
    var pickable: [InboxItem] {
        let projection = itemProjection
        let share = InboxShare(byTier: kind == "agent" ? [:] : projection.byTier, agents: waitingAgents, done: projection.doneItems)
        let chosen = bar.chosen
        return InboxItem.Tier.allCases.filter { InboxBar.draws($0, chosen: chosen) && (chosen != .all || folds.isOpen($0.rawValue)) }.flatMap { tier -> [InboxItem] in
            let items = share.byTier[tier] ?? []
            let groups = tier == .working ? [] : groupsOf(tier, in: projection)
            guard titled(tier, groups: groups, agents: tier == .action ? share.agents.count : 0) else { return items }
            return groups.filter { groupOpen(tier.rawValue, $0.key) }.flatMap(\.items)
        }
    }

    /// The picked items the list still has open (one filed meanwhile, elsewhere, drops out).
    func chosen(_ picked: Set<String>) -> [InboxItem] { openItems.filter { picked.contains($0.key) } }

    func retryTargets(_ picked: Set<String>) -> [InboxItem] {
        InboxBulk.retryTargets(visible: picked.isEmpty ? pickable : [], selected: picked.isEmpty ? [] : chosen(picked), hasSelection: !picked.isEmpty)
    }

    func retry() {
        guard canRetrySelection, let picked else { return }
        let targets = retryTargets(picked)
        guard !targets.isEmpty else { return }
        if InboxBulk.needsConfirm(targets.count) {
            retryConfirmation = RetryConfirmation(targets: targets, visit: store.hubVisit, assistant: model.assistantSwitches)
        } else {
            store.retryFailed(targets)
        }
    }

    func confirm(_ request: RetryConfirmation) {
        guard canRetrySelection, let picked, request.visit == store.hubVisit, request.assistant == model.assistantSwitches else { return }
        let current = retryTargets(picked)
        let keys = Set(current.map(\.key))
        store.retryFailed(request.targets.filter { keys.contains($0.key) })
    }

    /// Add to To-Dos with a due: one to-do per row; selecting ends once they were added.
    func addTodos(_ items: [InboxItem], _ due: InboxDue) {
        store.addTodos(items, due: due) { batch { self.picked = nil } }
    }

    func pick(_ it: InboxItem) {
        guard var p = picked else { return }
        if p.contains(it.key) { p.remove(it.key) } else { p.insert(it.key) }
        picked = p
        Haptics.tap()
    }

    /// Opens the item a link asked for, as a tap on its row does; a link to an item no longer listed leaves the Inbox as is.
    func openLinkedItem() async {
        guard let request = model.inboxToOpen else { return }
        let key = InboxItem.key(id: request.id, manager: request.manager)
        for _ in 0..<20 where !store.items.contains(where: { $0.key == key }) {
            try? await Task.sleep(for: .milliseconds(500))
            if Task.isCancelled { return }
        }
        model.inboxToOpen = nil
        guard let item = store.items.first(where: { $0.key == key }) else { return }
        land(on: item)
        path = NavigationPath([item])
    }

    /// The agent's chat (the assistant's in Chat), where the question / plan / approval waits.
    func open(_ ix: Interaction) {
        // A card on no session has no chat: it opens by itself (#4059).
        if ix.isSessionless { answering = ix; return }
        InboxWaitingOpen.session(ix.sessionKey, currentHub: model.hub?.group, push: pushChat, open: { model.open(ix.sessionKey) })
    }

    func loadAccounts() async {
        guard let a = await InboxMailAccounts.read(model) else { return }
        accounts = a
    }

    func loadSourceOptions() async {
        sourceOptions = []
        guard model.hubFeatures.contains("inbox_source_labels"), let owner = model.inboxHistoryOwner else { return }
        guard let options = try? await owner.api.inboxSourceOptions(), !Task.isCancelled else { return }
        sourceOptions = options
    }

    // MARK: Clear All

    /// The names of the filters on now (Lark, a mailbox, a connector; @Me, DMs…), for what Clear All covers.
    var filterNames: [String] {
        var names: [String] = []
        if source == "feishu" {
            names.append(String(localized: "Lark [Inbox Event Views 7e4419]"))
        } else if let a = accounts.first(where: { $0.id == source }) {
            names.append(Self.short(a.email))
        } else if let c = connectorSources.first(where: { $0.id == source }) {
            names.append(c.name)
        } else if !source.isEmpty {
            names.append(sourceChoices.first(where: { $0.id == source })?.name
                         ?? InboxProjection.Filter(source: source).sourceLabel ?? source)
        }
        if let k = Self.kinds.first(where: { $0.0 == kind }) { names.append(k.1) }
        if !activeFolder.isEmpty {
            names.append(activeFolder == InboxFolders.unfiledFilter
                ? String(localized: "Unfiled")
                : (InboxFolders.folderCrumbs(activeFolder).last?.name ?? activeFolder))
        }
        return names
    }

    /// What Clear All covers: the open items the list shows now (its filters and search). The Agents
    /// waiting at the top are not inbox items: they wait for an answer, not to be filed.
    var cleanScope: [InboxItem] { kind == "agent" ? [] : openItems }

    func clean(confirmed: Bool) {
        let scope = cleanScope
        if !confirmed && InboxBulk.needsConfirm(scope.count) {
            confirming = true
            return
        }
        batch { store.clean(scope) }
    }

    // MARK: Nothing open (#7551)

    /// What the list says with nothing open in it: the seal for the whole Inbox only.
    nonisolated enum EmptyKind: Equatable {
        /// No chip and no search: the whole Inbox is done.
        case caughtUp
        /// A source or kind chip leaves nothing open (a search too, maybe): the Inbox outside it may still hold plenty.
        case filtered
        /// A search alone finds nothing open.
        case noMatch
        /// The section the bar shows has nothing while others have rows, or Done shows nothing (#9053): said in the
        /// section's own words.
        case section
    }

    /// The web's rule (#7478): a chip or folder, with or without a search, is "filters"; a search alone is "no matches".
    nonisolated static func emptyKind(source: String, kind: String, query: String, folder: String = "") -> EmptyKind {
        if !source.isEmpty || !kind.isEmpty || !folder.isEmpty { return .filtered }
        return query.isEmpty ? .caughtUp : .noMatch
    }

    /// What a chosen section says with nothing in it (#9053), the other sections' counts on the bar right above it.
    nonisolated static func emptyTitle(_ choice: InboxChoice) -> String {
        switch choice {
        case .action: String(localized: "Nothing Needs You")
        case .working: String(localized: "Nothing in Progress")
        case .fyi: String(localized: "Nothing to Read")
        case .noise: String(localized: "Nothing Collapsed")
        case .done: String(localized: "Nothing Done Yet")
        case .all: String(localized: "All Caught Up")
        }
    }

    /// The line under a chosen empty section's title (docs/assistant/inbox.md "Section bar"): the rest are a choice away,
    /// or for Done what fills it.
    nonisolated static func emptyMessage(_ choice: InboxChoice) -> String {
        choice == .done ? String(localized: "What you mark done shows up here.")
            : String(localized: "The rest are in the other sections above.")
    }

    /// Nothing open: All Caught Up and its seal, or under the chips or a search a neutral mark that says what is empty and
    /// the way back to the whole Inbox (the chips are kept on this device, so a list left filtered opens filtered); a
    /// section chosen on the bar with nothing in it says so in its own words.
    @ViewBuilder func emptyState(_ empty: EmptyKind) -> some View {
        switch empty {
        case .section:
            // An open section is empty only while another has rows (`InboxBar.empty`); Done also when nothing is open
            // anywhere, so it says what fills it instead of pointing at sections that may be empty too.
            EmptyStateView(symbol: Theme.Icon.inbox, title: Self.emptyTitle(bar.chosen), message: Self.emptyMessage(bar.chosen),
                           tint: .secondary)
        case .caughtUp:
            EmptyStateView(symbol: "checkmark.seal", title: String(localized: "All Caught Up"),
                           message: sourceVisibility.caughtUpMessage)
        case .filtered:
            EmptyStateView(symbol: Theme.Icon.filter, title: String(localized: "Nothing Open Matches These Filters"),
                           message: String(localized: "Clear the filters to see the whole Inbox."),
                           action: (String(localized: "Clear Filters"), clearFilters), tint: .secondary)
        case .noMatch:
            EmptyStateView(symbol: Theme.Icon.search, title: String(localized: "No Matches"), message: String(localized: "Try a different search."),
                           action: (String(localized: "Clear Search"), clearFilters), tint: .secondary)
        }
    }

    /// Clear Filters / Clear Search: back to the whole Inbox, its chips, folder and search all cleared (as the web's).
    func clearFilters() {
        withAnimation(Theme.Motion.standard) {
            source = ""
            kind = ""
            storedFolder = ""
            query = ""
        }
        Haptics.tap()
    }

    // MARK: Section bar (#9053)

    /// Needs You · In Progress · FYI · Collapsed · Done · All with their counts, the grouping at its end: the Agents list's capsule
    /// on iOS (#7033); elsewhere (visionOS) the source and kind filters' own chips below it, the chosen one filled.
    @ViewBuilder func sectionBar(_ entries: [InboxBar.Entry]) -> some View {
        #if os(iOS)
        CapsuleFilterBar(items: entries.map { e in
            CapsuleFilterItemData(id: e.id, title: e.choice.title, count: e.count, countLook: e.look.map(Self.badgeLook))
        }, selection: bar.chosen.rawValue, choose: { id in
            if let choice = InboxChoice(rawValue: id) { choose(choice) }
        }, scrollID: "inbox.bar", itemIDPrefix: "inbox.bar.", revealsSelection: true, showsTrailing: bar.chosen.groups) {
            groupingMenu
        }
        #else
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.s) {
                ForEach(entries) { e in
                    let on = e.choice == bar.chosen
                    let badge = e.count.flatMap { n in e.look.map { (count: n, look: Self.badgeLook($0)) } }
                    // the chip taps itself; a choice tapped again changes nothing
                    chip(e.choice.title, badge: badge, on: on, tinted: true, animated: false) { bar.pick(e.choice) }
                        .accessibilityAddTraits(on ? .isSelected : [])
                        .accessibilityIdentifier("inbox.bar." + e.id)
                }
                if bar.chosen.groups { groupingMenu }
            }
        }
        .accessibilityIdentifier("inbox.bar")
        #endif
    }

    static func badgeLook(_ look: InboxBar.Look) -> CountBadge.Look {
        switch look {
        case .needs: .needs
        case .neutral: .neutral
        }
    }

    /// A choice tapped: the list swaps at once (hundreds of rows don't animate well); the capsule moves its own mark.
    func choose(_ choice: InboxChoice) {
        guard choice != bar.chosen else { return }
        Haptics.tap()
        bar.pick(choice)
    }

    func land(on item: InboxItem) {
        bar.pick(InboxBar.landing(item))
    }

    #if DEBUG
    /// `-showInboxSection action|working|fyi|noise|done|all` (#9053 screenshots); without it, the launch arguments that show Done
    /// (`-showInboxDone`, `-showInboxJump`) choose Done and `-showInboxPickGroups` the whole page.
    static func debugChoice() -> InboxChoice? {
        let defaults = UserDefaults.standard
        if let choice = defaults.pref(.debugShowInboxSection).flatMap(InboxChoice.init(rawValue:)) { return choice }
        if defaults.pref(.debugShowInboxDone) || !(defaults.pref(.debugShowInboxJump) ?? "").isEmpty { return .done }
        if defaults.pref(.debugShowInboxPickGroups) { return .all }
        return nil
    }
    #endif

    // MARK: Done groups & Jump To (#2969)

    /// Whether a Done group is complete: a page of its own reached its start, or (unfiltered) as many are loaded as the
    /// hub counts. The list's done rows are not a group being complete: after #5549 it carries only the newest 200 of them.
    static func doneGroupComplete(_ key: String, _ n: Int, groupComplete: Set<String>, counts: [String: Int], filtered: Bool) -> Bool {
        if groupComplete.contains(key) { return true }
        return !filtered && n >= counts[key, default: 0]
    }

    /// Done's groups (#2969). With the hub's day counts (#2967; the current assistant's, as the history is) every group they
    /// name is listed with its count, loaded or not, and loads its own items when it opens; filtered or searched, the
    /// counts are of what is loaded ("n+" until the group is complete), and `next` is the group "Show Older" loads.
    /// Without them, as before: what the history has loaded, "n+" on the last group while there is more.
    func doneGroups(_ done: [InboxItem], days: [String: Int]?) -> (groups: [DoneGroup], next: DoneGroup?) {
        let now = AppClock.now
        let loaded = InboxGroups.done(done, now: now)
        guard let days else {
            let more = store.historyMore && !store.history.isEmpty
            return (loaded.enumerated().map { i, g in
                DoneGroup(group: g, count: g.items.count, plus: i == loaded.count - 1 && more, more: false, range: InboxGroups.timeRange(g.key, now: now))
            }, nil)
        }
        let filtered = !source.isEmpty || !kind.isEmpty || !query.isEmpty || !activeFolder.isEmpty
        let counts = InboxGroups.dayCounts(days, now: now, just: filtered ? 0 : loaded.first { $0.key == "just" }?.items.count ?? 0)
        let byKey = Dictionary(loaded.map { ($0.key, $0.items) }, uniquingKeysWith: +)
        func complete(_ key: String, _ n: Int) -> Bool {
            Self.doneGroupComplete(key, n, groupComplete: store.groupComplete, counts: counts, filtered: filtered)
        }
        func group(_ key: String) -> DoneGroup {
            let items = byKey[key] ?? []
            let done = complete(key, items.count)
            return DoneGroup(group: InboxGroups.Group(key: key, title: InboxGroups.timeTitle(key), items: items),
                             count: filtered ? items.count : max(items.count, counts[key, default: 0]), plus: filtered && !done, more: !done,
                             range: InboxGroups.timeRange(key, now: now))
        }
        let keys = InboxGroups.sortedKeys(filtered ? Array(byKey.keys) : Array(byKey.keys) + Array(counts.keys), now: now)
        let next = filtered ? InboxGroups.sortedKeys(counts.keys, now: now).first { !complete($0, 0) } : nil
        return (keys.map(group), next.map(group))
    }

    /// Done as shown: cached merge of the list's done items and the history's it doesn't have, newest done first (P4).
    func doneAll(_ projection: InboxProjection) -> [InboxItem] {
        let filter = InboxProjection.Filter(source: source, kind: kind, query: query, folder: activeFolder)
        return projection.mergedDone(history: store.history, historyRevision: store.historyRevision, filter: filter)
    }

    /// Jump To one of Done's groups: Done and the group open, then scrolled to its first row (its title sticks above it;
    /// a List scrolls to rows, which are identified by `InboxItem.key`, not to section headers). A group none of whose
    /// items has come yet loads its first page (#2969; opening it does), then scrolls once one is there.
    func jump(to g: DoneGroup, proxy: ScrollViewProxy) {
        // Done chosen on the bar is open whatever its fold under All
        if bar.chosen == .all && !folds.isOpen("done") { folds.toggle("done") }
        setGroupOpen("done", g.id, true)
        let key = g.id
        if g.more {
            autoLoaded.insert(key)
            store.loadDoneGroup(key, range: g.range)
        }
        jumping?.cancel()
        jumping = Task { @MainActor in
            try? await Task.sleep(for: .milliseconds(120))
            var first = g.group.items.first?.key
            // up to 5 s for its first page: then the group's first item, newest first, as Done lists it
            for _ in 0..<Self.jumpWaitTries where first == nil && !Task.isCancelled {
                try? await Task.sleep(for: .milliseconds(100))
                if store.groupLoading.contains(key) { continue }
                first = store.history.filter { InboxGroups.timeKey($0.doneAt, now: AppClock.now, recent: true) == key }
                    .max { ($0.doneAt ?? .distantPast) < ($1.doneAt ?? .distantPast) }?.key
            }
            guard let first, !Task.isCancelled else { return }
            withAnimation(Theme.Motion.standard) { proxy.scrollTo(first, anchor: .top) }
        }
    }

    /// Jump To's wait for a group's first page, in tenths of a second: 5 s. DEBUG `-inboxJumpWait <seconds>` waits longer,
    /// for a UI test to act while it waits (#6661): XCUITest's taps and drags each take seconds on a busy machine.
    static var jumpWaitTries: Int {
        #if DEBUG
        if let wait = UserDefaults.standard.pref(.debugInboxJumpWait) { return Int(wait * 10) }
        #endif
        return 50
    }

    // MARK: Filters

    var sourceVisibility: InboxSourceVisibility {
        InboxSourceVisibility(larkOffered: model.larkFeatures.chats || LarkModule.botEntry.isOffered,
                              mailOffered: MailModule.access.offersMail, stored: store.storedSources)
    }

    var sourceChoices: [InboxProjection.Source] {
        var choices: [InboxProjection.Source] = []
        if sourceVisibility.lark {
            choices.append(.init(id: "feishu", name: String(localized: "Lark [Inbox Event Views 7e4419]")))
        }
        choices += accounts.map { .init(id: $0.id, name: Self.short($0.email)) }
        choices += connectorSources
        var seen = Set(choices.map(\.id))
        for option in sourceOptions {
            let id: String
            if let label = option.sourceLabel, !label.isEmpty {
                id = InboxProjection.Filter.sourceLabelPrefix + label
            } else {
                if ["lark", "larkcli", "feishu", "mail"].contains(option.source) { continue }
                id = option.source
            }
            if !id.isEmpty && seen.insert(id).inserted {
                choices.append(.init(id: id, name: option.name ?? option.sourceLabel ?? option.source))
            }
        }
        choices += itemProjection.labelSources.filter { seen.insert($0.id).inserted }
        return choices
    }

    func keepSelectedFilterVisible(_ visibility: InboxSourceVisibility) {
        let selected = visibility.selection(forKind: kind)
        guard selected != kind else { return }
        // All is source + kind; do not leave another source active beneath the reset Mail kind.
        source = ""
        kind = selected
    }

    /// Sources (all, Lark, each mail account) then kinds, as one row of chips; in the BeautifulUI style its filter chips,
    /// wrapping to a second row (no sideways scrolling at the top of a page, like the Agents list).
    @ViewBuilder var filters: some View {
        StyleAdaptiveView {
            InboxFiltersAdaptiveContainer {
                FlowLayoutRow(spacing: Theme.Space.xs, lineSpacing: Theme.Space.sm) {
                    beautifulFilterChips
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.horizontal, Theme.Space.l)
            } strip: {
                beautifulFilterChips
            }
        } plain: {
            plainFilters
        }
    }

    func filterChip(_ title: String, on: Bool, action: @escaping () -> Void) -> some View {
        BUIFilterChip(title, isActive: on) {
            withAnimation(Theme.Motion.standard) { action() }
            Haptics.tap()
        }
    }

    /// A section's clear-all on the right: mark all seen (FYI), clear all (Collapsed); none for Needs You and In Progress (the AI is
    /// on those).
    nonisolated static func clearTitle(_ tier: InboxItem.Tier) -> String? {
        switch tier {
        case .action, .working: nil
        case .fyi: String(localized: "Mark All Seen")
        case .noise: String(localized: "Clear All")
        }
    }

    /// The part of an address before the @ (chips stay short), unless that alone says nothing ("c@…").
    static func short(_ email: String) -> String {
        let name = String(email.split(separator: "@").first ?? Substring(email))
        return name.count >= 3 ? name : email
    }

    #if DEBUG
    func runDebugLaunchOptions() async {
        // `-showInboxMutes YES`: the Muted list (screenshots).
        if UserDefaults.standard.pref(.debugShowInboxMutes) { showingMutes = true }
        // `-showInboxRules YES`: the Rules list. `-openInboxRule chat|sender|repo`: the rule sheet of the first open
        // item with one, as its menu opens it; `edit`: Rules, then Edit on the newest rule (screenshots).
        if UserDefaults.standard.pref(.debugShowInboxRules) || UserDefaults.standard.pref(.debugOpenInboxRule) == "edit" {
            showingRules = true
        } else if let tag = UserDefaults.standard.pref(.debugOpenInboxRule) {
            for _ in 0..<20 where store.open.isEmpty { try? await Task.sleep(for: .milliseconds(500)) }
            for it in openItems {
                if let m = it.mutes?.first(where: { $0.tag == tag }) { actionSheets.ruling = InboxPolicyTarget(item: it, option: m); break }
            }
        }
        // `-openInboxFirst YES`: open the first open item (detail screenshots).
        if UserDefaults.standard.pref(.debugOpenInboxFirst) {
            for _ in 0..<20 where store.open.isEmpty { try? await Task.sleep(for: .milliseconds(500)) }
            if let first = openItems.first { land(on: first); path = NavigationPath([first]) }
        }
        // `-openInboxItem <id>`: open that item (a kind's detail, e.g. a Moments one).
        if let id = UserDefaults.standard.pref(.debugOpenInboxItem) {
            for _ in 0..<20 where !store.items.contains(where: { $0.id == id }) { try? await Task.sleep(for: .milliseconds(500)) }
            if let it = store.items.first(where: { $0.id == id }) { land(on: it); path = NavigationPath([it]) }
        }
        // `-showInboxPicked <n>`: Select with the first n items in sight picked (#2059 screenshots; 0: none);
        // `-showInboxPickedDone YES` then marks them done (the toast with Undo).
        if let pickedCount = UserDefaults.standard.pref(.debugShowInboxPicked) {
            for _ in 0..<20 where store.open.isEmpty { try? await Task.sleep(for: .milliseconds(500)) }
            picked = Set(pickable.prefix(pickedCount).map(\.key))
            if UserDefaults.standard.pref(.debugShowInboxPickedDone) {
                try? await Task.sleep(for: .milliseconds(800))
                store.setDone(chosen(picked ?? []), true)
                picked = nil
                if UserDefaults.standard.pref(.debugShowInboxSection) == nil { bar.pick(.done) }
            }
        }
        // `-showInboxDue YES` / `-showInboxMerge YES` / `-showInboxTodo YES`: Select with the first two rows picked and the
        // due sheet open / those two merged / those two added to to-dos for today (#6480 screenshots).
        let actionKeys: [PrefKey<Bool>] = [.debugShowInboxDue, .debugShowInboxMerge, .debugShowInboxTodo]
            .filter { UserDefaults.standard.pref($0) }
        if let action = actionKeys.first {
            for _ in 0..<20 where store.open.isEmpty { try? await Task.sleep(for: .milliseconds(500)) }
            picked = Set(pickable.prefix(2).map(\.key))
            try? await Task.sleep(for: .milliseconds(800))
            let two = chosen(picked ?? [])
            switch action.name {
            case PrefKey.debugShowInboxDue.name: actionSheets.todoRequest = InboxTodoRequest(items: two) { picked = nil }
            case PrefKey.debugShowInboxMerge.name: store.merge(two) { picked = nil }
            default: store.addTodos(two, due: .today) { picked = nil }
            }
        }
        // `-showInboxDone YES`: the first group's Done open and scrolled to, its groups' titles sticking (#2059 screenshots).
        if UserDefaults.standard.pref(.debugShowInboxDone) {
            for _ in 0..<20 where store.items.isEmpty || store.history.isEmpty && store.doneDays == nil { try? await Task.sleep(for: .milliseconds(500)) }
            let share = share
            if bar.chosen == .all && !folds.isOpen("done") { folds.toggle("done") }
            let done = doneAll(itemProjection)
            if UserDefaults.standard.pref(.debugShowInboxDoneFolded),
               let last = InboxGroups.done(done, now: AppClock.now).filter({ groupOpen("done", $0.key) }).last?.items.last {
                try? await Task.sleep(for: .milliseconds(300))
                scrollTarget = last.key
            } else if let g = InboxGroups.done(done, now: AppClock.now).first {
                setGroupOpen("done", g.key, true)
                try? await Task.sleep(for: .milliseconds(300))
                scrollTarget = g.items.first?.key
            } else if bar.chosen == .all {
                try? await Task.sleep(for: .milliseconds(300))
                scrollTarget = [InboxItem.Tier.action, .fyi].flatMap { share.byTier[$0] ?? [] }.last?.key
            }
        }
        // `-showInboxJump <group>` ("week", "month", "d:2026-11-06"…): Done open and jumped to that group, its first
        // page loaded from the hub's history (#2969 screenshots: exact counts on groups not loaded before).
        if let key = UserDefaults.standard.pref(.debugShowInboxJump), !key.isEmpty {
            for _ in 0..<20 where store.items.isEmpty || store.doneDays == nil { try? await Task.sleep(for: .milliseconds(500)) }
            if bar.chosen == .all && !folds.isOpen("done") { folds.toggle("done") }
            setGroupOpen("done", key, true)
            autoLoaded.insert(key)
            store.loadDoneGroup(key, range: InboxGroups.timeRange(key, now: AppClock.now))
            for _ in 0..<50 where store.groupLoading.contains(key) || store.history.isEmpty { try? await Task.sleep(for: .milliseconds(100)) }
            try? await Task.sleep(for: .milliseconds(300))
            scrollTarget = store.history.filter { InboxGroups.timeKey($0.doneAt, now: AppClock.now, recent: true) == key }
                .max { ($0.doneAt ?? .distantPast) < ($1.doneAt ?? .distantPast) }?.key
        }
        // `-showInboxPickGroups YES`: Select with the mail group folded and picked whole and the Lark group picked.
        if UserDefaults.standard.pref(.debugShowInboxPickGroups) {
            for _ in 0..<20 where store.open.isEmpty { try? await Task.sleep(for: .milliseconds(500)) }
            let groups = groupsOf(.action, in: itemProjection)
            if let mail = groups.first(where: { $0.key.hasPrefix("mail:") }) { setGroupOpen("action", mail.key, false) }
            picked = Set(groups.filter { $0.key == "lark" || $0.key.hasPrefix("mail:") }.flatMap(\.items).map(\.key))
            if UserDefaults.standard.pref(.debugShowInboxPickedDone) {
                try? await Task.sleep(for: .milliseconds(800))
                store.setDone(chosen(picked ?? []), true)
                picked = nil
            }
        }
        // `-openInboxAsk <id>`: open that waiting agent's row as a tap does (a sessionless card in its sheet, #4059).
        if let id = UserDefaults.standard.pref(.debugOpenInboxAsk) {
            for _ in 0..<20 where !model.pendingInteractions.contains(where: { $0.id == id }) { try? await Task.sleep(for: .milliseconds(500)) }
            if let ix = model.pendingInteractions.first(where: { $0.id == id }) { open(ix) }
        }
    }
    #endif
}
