import BeautifulUI
import PersonaKit
import SwiftUI
import UIKit
import PersonaWire
#if os(iOS) && canImport(PersonaNavigationSchedules)
import PersonaNavigationSchedules
#endif

extension AssistantSidebar {
#if os(iOS)
    /// Adaptive column count for `duoRegularPagesGrid`: fits up to 5 entries on one compact row (eliminating an
    /// orphan "More" tile on row 2), and wraps cleanly into a 4-column grid when 6 or more tiles are visible.
    nonisolated static func duoGridColumnCount(for itemCount: Int) -> Int {
        itemCount <= 5 ? max(itemCount, 1) : 4
    }

    /// Compact adaptive navigation grid aligned with Web `NavGrid` (`Sidebar.tsx:1282`), shown ONLY in
    /// regular-width expanded Duo / iPad sidebars to free vertical space for the Direction → To-do → Chat tree below.
    var duoRegularPagesGrid: some View {
        let splitTodos = TodosSplit.isOn(in: envModel)
        let hasPersonal = TodosSplit.hasPersonalTodos(in: envModel)
        let inboxCount = InboxStore.shared.unreadCount
        let tasksCount = envModel.todoNavigationCount ?? 0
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
                    let mainSelected = envModel.assistantMain != nil && envModel.assistantMain == current
                        && shownPlace == nil && shownTodoID == nil && shownDirectionID == nil
                    duoGridTile(
                        title: String(localized: "Main Chat"),
                        symbol: Theme.Icon.home,
                        selected: mainSelected,
                        id: "sidebar-main"
                    ) {
                        if let key = envModel.assistantMain { open(key) } else { newConversation() }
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
            .padding(.horizontal, alignedColumn ? Theme.Space.s : Theme.Space.xxs)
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
            if let openHealth, hasHealthPlace, showsHealth() {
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
            if let openTerminal, envModel.supportsHomeTerminal, showsEntry("terminal") {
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
    var duoRegularPersonaChatsHeading: some View {
        let visibleDirections = envModel.directionTree?.leaders ?? []
        let summary = DirectionTreeRegularPresentation.aggregateSummary(for: visibleDirections)
        return HStack(spacing: Theme.Space.s) {
            Button {
                withAnimation(Theme.Motion.state) { toggleChatsFolded() }
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    Text(String(localized: "Persona Chats [Sidebar Layout]"))
                        .font(Theme.Font.heading)
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                    DisclosureChevron(open: !isChatsFolded)
                        .font(Theme.Font.labelStrong)
                        .foregroundStyle(.secondary)
                }
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(String(localized: "Persona Chats [Sidebar Layout]"))
            .accessibilityValue(isChatsFolded ? String(localized: "Collapsed") : String(localized: "Expanded"))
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
    @ViewBuilder var placesTally: some View {
        if isPlacesFolded {
            let inbox = showsInbox ? InboxStore.shared.unreadCount : 0
            let todos = showsTodos ? envModel.todoNavigationCount : nil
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
    func foldHeading<Trailing: View, Tally: View>(_ text: String, folded: Binding<Bool>, id: String,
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
        .padding(.leading, rowInset)
        .padding(.top, SidebarHeadingBox.above)
    }
#endif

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
