import BeautifulUI
import PersonaKit
import SwiftUI
import UIKit
import PersonaWire
#if os(iOS) && canImport(PersonaNavigationSchedules)
import PersonaNavigationSchedules
#endif

extension AssistantSidebar {
    /// A phone history result keeps the same slot semantics as its row, even when found by search.
    /// A row never changes the meaning of an already exposed swipe.
    enum HistorySection: Equatable {
        case pinned
        case grouped(ExactText)
        case chats
    }

    static func historySection(for row: Session, in model: AppModel) -> HistorySection {
        if model.isConversationPinned(row.sessionID) { return .pinned }
        if row.listedInAgents != true, let group = model.sidebarGroupTag(for: row) {
            return .grouped(ExactText(group))
        }
        return .chats
    }

    func historySection(for row: Session) -> HistorySection {
        Self.historySection(for: row, in: envModel)
    }

    static func isGroupedHistoryRow(_ section: HistorySection?) -> Bool {
        if case .grouped = section { return true }
        return false
    }

    func isGroupedHistoryRow(_ section: HistorySection?) -> Bool {
        Self.isGroupedHistoryRow(section)
    }

    func commandTarget(_ row: Session, in section: HistorySection?) -> (@MainActor () -> Session?)? {
        guard let section else { return { row } } // Regular sidebar only.
        #if os(iOS)
        return historyTarget(row, section: section)
        #else
        return nil
        #endif
    }

    /// A stale menu must not recreate a removed destination or move a newly regrouped conversation.
    func historyGroupRequest(_ row: Session, current: @escaping @MainActor () -> Session?) -> ConversationGroupRequest {
        ConversationGroupRequest.scoped(for: row, in: envModel, tasks: sidebarTaskChats, current: current)
    }

    #if os(iOS)
    private func historyTarget(_ row: Session, section: HistorySection) -> (@MainActor () -> Session?)? {
        Self.historyTarget(row, section: section, model: envModel, shell: envShell, ui: sidebarUI)
    }

    static func historyTarget(_ row: Session, section: HistorySection, model: AppModel,
                              shell: ShellState?, ui: AssistantSidebarUI) -> (@MainActor () -> Session?)? {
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

    static func canManageHistory(_ row: Session, section: HistorySection, on hub: HubLink, in scope: PhoneChatResume.Scope,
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
        // `AssistantSidebarGroups.history` keeps a `listedInAgents` row only while it needs attention.
        guard row.listedInAgents != true || row.state == .needsYou else { return false }
        let actualSection = historySection(for: row, in: model)
        switch section {
        case .pinned:
            guard model.conversationPinsSupported, actualSection == .pinned else { return false }
        case .grouped(let group):
            guard actualSection == .grouped(group) else { return false }
        case .chats:
            // An optimistic unpin or ungroup can move a row here before the server has accepted it. A hub without
            // pin support still supports archiving an ordinary conversation.
            guard actualSection == .chats else { return false }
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


    // MARK: Conversations

    @ViewBuilder func conversations(_ all: [Session], archived: Int) -> some View {
        // The leader conversations are the Directions group, in the hub's order, under each direction's name
        // (docs/assistant/unified-entry.md "Leader conversations"); then Recent, the newest few of the other chats,
        // whoever opened them (#4873, #5195), under Waiting for You (#28606); everything else is one tap away in All Chats
        // (#4331). One function lists them, which Forward To lists Persona's chats by too (#28723).
        let filed = sidebarShownFilings
        let chats = sidebarUI.feed.chats(all, model: envModel, tasks: sidebarTaskChats.known(on: envModel.api), open: isAttentionOpen,
                                         filedChats: filed.chats, keeps: filed.moving.union(current.map { [$0] } ?? []),
                                         includeGroups: true)
        let directions = chats.directions
        if !directions.isEmpty {
            let directionIDs = directions.map(\.id)
            let canReorderDirections = directions.count > 1
            if isDuoRegular {
                Button {
                    withAnimation(Theme.Motion.state) { toggleDirectionsFolded() }
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        Text(String(localized: "Pinned [Conversation Pins]"))
                            .font(Theme.Font.caption)
                            .foregroundStyle(Color.primary.opacity(0.72))
                        DisclosureChevron(open: !isDirectionsFolded)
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
            if !isDuoRegular || !isDirectionsFolded {
                ForEach(directions) { entry in
                    let selected: Bool = {
                        if isDuoRegular {
                            if shownDirectionID == entry.id { return true }
                            guard shownPlace == nil, shownTodoID == nil, shownAgentKey == nil, shownDirectionID == nil else { return false }
                        }
                        return entry.session.map { $0.key == current }
                            ?? entry.target.map { envModel.inHub($0) == current } ?? false
                    }()
                    let name = envModel.directionNames[entry.id] ?? entry.session?.title ?? entry.outside?.name ?? ""
                    AssistantSidebarDirection(
                        direction: entry.canDisclose ? envModel.directionTree?.leader(entry.id) : nil,
                        id: entry.id, name: name, isShell: isShellLayout, openAgent: openDirectionAgent,
                        selected: selected, selectedFill: Self.selectedFill, lead: entry.session?.key,
                        canMove: canReorderDirections,
                        regularTreeStyle: isDuoRegular, alignedColumn: alignedColumn,
                        activeTodoID: isDuoRegular ? shownTodoID : nil,
                        activeAgentKey: isDuoRegular ? shownAgentKey : nil,
                        openTodo: isDuoRegular ? openDirectionTodo : nil,
                        openTaskAgent: isDuoRegular ? openDirectionTaskAgent : nil) { shades in
                        if let session = entry.session {
                            row(session, named: envModel.directionNames[entry.id], drawsShade: shades,
                                leaderOrder: canReorderDirections ? directionIDs : nil)
                        } else {
                            outsideRow(entry, named: name, selected: selected, drawsShade: shades)
                        }
                    }
                }
                .onMove { envModel.moveLeader(in: directionIDs, from: $0, to: $1) }
            }
        }
        // Pinned conversations sit directly after Main (orthogonal mode) or after Directions (legacy mode), hidden when empty (#31269, #32533).
        pinnedSection(chats.pinned, outside: chats.pinnedOutside).stackSegment()
        // Colored conversation tag groups (`ConversationGroups`, aligned with Web `SidebarTagGroups.tsx`, #45539).
        if !chats.groups.isEmpty {
            tagGroupsSection(chats.groups).stackSegment()
        }
        let sections = chats.sections
        // A segment of its own (#28975): unoptimized, every slot of the list's chain above holds a copy of what is here,
        // and this section put the sidebar and the envShell over their stack ceilings (`MainPagesStackTests`).
        waitingSection(sections).stackSegment()
        let showsRecent = !sections.recent.isEmpty || sections.foldAt == .recent
        if showsRecent {
            recentHeading(sections.recent, fold: sections.foldAt == .recent ? sections.folded : nil)
        }
        // The Tab Bar layout's drawer ends the chats with View All Chats, as the web's sidebar does (#25970), and the
        // archived ones are All Chats' Archived filter there, as on the web; the other layouts keep their All Chats row
        // and their Archived row.
        if isTabDrawerLayout {
            viewAllChatsRow
        } else {
            if isShellLayout, showsRecent {
                VStack { Divider() }.padding(.horizontal, rowInset).padding(.vertical, Theme.Space.s)
            }
            allChatsRow
            archivedRow(archived)
        }
    }

    /// Renders colored collapsible conversation tag groups (`ConversationGroups`, aligned with Web `SidebarTagGroups.tsx`).
    /// Keeps classic sidebar rendering unchanged; when `inHistory` is true (opt-in phone Chats-first history overlay),
    /// aligns with `historyHeading` rhythm and surfaces folded waiting counts for discoverability and VoiceOver.
    @ViewBuilder func tagGroupsSection(
        _ groups: [ConversationGroups.Section],
        inHistory: Bool = false,
        topGap: Bool = false
    ) -> some View {
        ForEach(Array(groups.enumerated()), id: \.element.id) { index, section in
            let waiting = inHistory ? section.waitingCount : 0
            let folded = sidebarUI.foldedTagGroups.contains(section.id)
            let tint = Self.tagGroupColor(section.group.color)
            let toggle = Button {
                withAnimation(Theme.Motion.layout) {
                    if folded { sidebarUI.foldedTagGroups.remove(section.id) } else { sidebarUI.foldedTagGroups.insert(section.id) }
                }
            } label: {
                tagGroupHeaderLabel(section, tint: tint, folded: folded, waiting: waiting, inHistory: inHistory)
            }
            .buttonStyle(.plain)
            if inHistory {
                toggle
                    .padding(.top, index == 0 ? (topGap ? Theme.Space.section : Theme.Space.flush) : Theme.Space.s)
                    .padding(.bottom, Theme.Space.xs)
                    .accessibilityElement(children: .ignore)
                    .accessibilityLabel(section.group.tag)
                    .accessibilityValue(
                        folded
                            ? (waiting > 0
                                ? "\(String(localized: "Collapsed [Assistant Sidebar e64447]")), \(StateName.count(.needsYou, waiting))"
                                : String(localized: "Collapsed [Assistant Sidebar e64447]"))
                            : String(localized: "Expanded")
                    )
                    .accessibilityAddTraits(.isHeader)
                    .accessibilityIdentifier("sidebar-tag-group-\(section.group.tag)")
            } else {
                toggle
                    .accessibilityIdentifier("sidebar-tag-group-\(section.group.tag)")
            }
            if !folded {
                ForEach(section.sessions) { session in
                    if inHistory {
                        row(session, historySection: .grouped(section.id))
                    } else {
                        conversationRow(session)
                    }
                }
            }
        }
    }

    @ViewBuilder private func tagGroupHeaderLabel(
        _ section: ConversationGroups.Section,
        tint: Color,
        folded: Bool,
        waiting: Int,
        inHistory: Bool
    ) -> some View {
        let content = HStack(spacing: Theme.Space.s) {
            Circle()
                .fill(tint)
                .frame(width: Theme.Size.dot, height: Theme.Size.dot)
            Text(section.group.tag)
                .font(inHistory ? Theme.Font.bodyStrong : Theme.Font.captionStrong)
                .foregroundStyle(Color.primary)
                .lineLimit(1)
            Spacer(minLength: Theme.Space.xs)
            if inHistory, folded, waiting > 0 {
                RowStateMark(state: .needsYou)
                Text("\(waiting)")
                    .font(Theme.Font.captionStrong)
                    .monospacedDigit()
                    .foregroundStyle(StatusPalette.needsYou.dot)
            } else if !section.sessions.isEmpty {
                Text("\(section.sessions.count)")
                    .font(Theme.Font.caption)
                    .monospacedDigit()
                    .foregroundStyle(.secondary)
            }
            ThemedIcon(folded ? Theme.Icon.disclosure : Theme.Icon.collapse)
                .font(Theme.Font.label)
                .foregroundStyle(.tertiary)
        }
        if inHistory {
            content
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Sidebar.rowPadding)
                .scaledFrame(maxWidth: .infinity, minHeight: Theme.Sidebar.row, alignment: .leading)
                .contentShape(.rect)
        } else {
            content
                .padding(.horizontal, rowInset)
                .padding(.vertical, Theme.Space.xs)
                .contentShape(.rect)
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

    /// View All Chats under the chats, in the Tab Bar layout's drawer (#25970, the owner: as the web's sidebar ends
    /// its Persona chats, `SidebarFooterLink`): the words and a chevron after them, in the Recent heading's size and
    /// color. It stays while Recent is folded or empty, so every chat is always one tap away (on the heading, as
    /// #24480 had it, All went with an empty Recent). Older hubs omit the total (#26180).
    var viewAllChatsRow: some View {
        Button { sidebarUI.autoList = AutoConversationsRoute(source: nil) } label: {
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
        Button { sidebarUI.autoList = AutoConversationsRoute(source: nil) } label: {
            HStack(spacing: Theme.Space.m) {
                if !isShellLayout {
                    ThemedIcon(Theme.Icon.list).font(Theme.Font.label).foregroundStyle(.secondary)
                        .scaledFrame(width: Theme.Sidebar.mark, height: Theme.Sidebar.mark)
                }
                Text("All Chats").font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
                Spacer(minLength: Theme.Space.xs)
                if isDuoRegular {
                    SidebarChatTotal()
                }
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
                    .sidebarTrailingSlot(isShellLayout)
            }
            .padding(.leading, rowInset)
            .padding(.trailing, isShellLayout ? 0 : Theme.Space.m)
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
            Button { sidebarUI.showArchived = true } label: {
                Group {
                    if isShellLayout {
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
                .padding(.leading, rowInset)
                .padding(.trailing, isShellLayout ? 0 : Theme.Space.m)
                .padding(.vertical, Theme.Space.m)
                .frame(maxWidth: .infinity, alignment: .leading)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("sidebar-archived")
        }
    }

    /// The search's rows: the local matches, and once the manager answers, its results first (archived chats too).
    func searchRows(_ all: [Session]) -> [AssistantSearchMerge.Row] {
        let local = AssistantSidebarSearch.filter(all, sidebarUI.query, names: envModel.directionNames)
        guard let answer = sidebarUI.chatSearch.answer(for: sidebarUI.query) else { return local.map { AssistantSearchMerge.Row(session: $0) } }
        return AssistantSearchMerge.rows(local: local, answer: answer, known: all + envModel.archivedConversations)
    }

    @ViewBuilder func results(_ hits: [AssistantSearchMerge.Row], inHistory: Bool = false) -> some View {
        if hits.isEmpty {
            VStack(spacing: Theme.Space.sm) {
                ThemedIcon(Theme.Icon.search).font(Theme.Font.title).foregroundStyle(.tertiary)
                Text("No Results for “\(sidebarUI.query)”").font(Theme.Font.secondary).foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity)
            .padding(.top, Theme.Space.xxl + Theme.Space.s)
        } else {
            heading(String(localized: "\(hits.count) Chats [Assistant Sidebar a72a2a]")) { EmptyView() }
            if sidebarUI.chatSearch.answer(for: sidebarUI.query)?.partial == true {
                Text("Still going through older chats; some may not show yet.")
                    .font(Theme.Font.label).foregroundStyle(.secondary)
                    .padding(.horizontal, Theme.Space.m)
                    .accessibilityIdentifier("sidebar-search-partial")
            }
            ForEach(hits) { r in
                let id = r.session.sessionID
                let section: HistorySection? = inHistory ? historySection(for: r.session) : nil
                row(r.session, named: envModel.directionNames[id], said: r.hit, historySection: section)
            }
        }
    }

    /// Pinned conversations (#31269, #32533): ordered newest-pinned-first by the hub, hidden when empty or unsupported.
    /// In orthogonal mode, also hosts pinned conversation-backed directions and outside directions.
    @ViewBuilder private func pinnedSection(
        _ pinned: [Session], outside: [AssistantSidebarGroups.DirectionEntry] = []
    ) -> some View {
        if !pinned.isEmpty || !outside.isEmpty {
            heading(String(localized: "Pinned [Conversation Pins]")) { EmptyView() }
            ForEach(pinned) { conversationRow($0) }
            ForEach(outside) { entry in
                let selected = entry.target.map { envModel.inHub($0) == current } ?? false
                let name = envModel.directionNames[entry.id] ?? entry.outside?.name ?? ""
                AssistantSidebarDirection(
                    direction: entry.canDisclose ? envModel.directionTree?.leader(entry.id) : nil,
                    id: entry.id, name: name, isShell: isShellLayout, openAgent: openDirectionAgent,
                    selected: selected, selectedFill: Self.selectedFill, lead: nil, canMove: false,
                    regularTreeStyle: isDuoRegular, alignedColumn: alignedColumn,
                    activeTodoID: isDuoRegular ? shownTodoID : nil,
                    activeAgentKey: isDuoRegular ? shownAgentKey : nil,
                    openTodo: isDuoRegular ? openDirectionTodo : nil,
                    openTaskAgent: isDuoRegular ? openDirectionTaskAgent : nil) { shades in
                    outsideRow(entry, named: name, selected: selected, drawsShade: shades)
                }
            }
        }
    }

    /// Waiting for You above Recent (#28606, as the web's sidebar has it): every chat waiting on you, none taking one of
    /// Recent's places; the running and unread ones stay in Recent. Where a waiting row is drawn follows its state, so its
    /// menu does not move it up or down (no `among`). The limit's fold row ends it when the limit reaches into it.
    @ViewBuilder private func waitingSection(_ sections: AssistantSidebarGroups.Sections) -> some View {
        if !sections.waiting.isEmpty {
            heading(AssistantSidebarGroups.Attention.waitingTitle) { EmptyView() }
            ForEach(sections.waiting) { conversationRow($0) }
            if sections.foldAt == .waiting {
                AttentionFoldRow(folded: sections.folded, open: attentionOpenBinding)
            }
        }
    }

    /// The Recent heading and its rows (#6228): the heading folds them, like the web's and Android's, and the choice is
    /// kept on this device. The open conversation's row still shows while folded, so folding never hides where a
    /// message lands. A row pressed and held lifts and moves to another place in Recent (#23285): the system's reorder,
    /// which a long press shares with the row's menu (the menu comes up; a finger that moves on drags the row instead).
    /// `fold`: what the limit folds away, when its row ends Recent (#28606).
    @ViewBuilder private func recentHeading(_ recent: [Session], fold: [AssistantSidebarGroups.Attention: Int]?) -> some View {
        let holdsCurrent = current.map { key in recent.contains { $0.key == key } } ?? false
        let open = !isRecentFolded || holdsCurrent
        Button {
            withAnimation(Theme.Motion.state) { toggleRecentFolded() }
            Haptics.tap()
        } label: {
            HStack {
                Text("Recent").font(Theme.Font.caption).foregroundStyle(Color.secondary).lineLimit(1)
                // The Tab Bar layout's drawer keeps the fold's chevron by the name, as the web's Recent does (#24480);
                // the heading still folds from anywhere across the row.
                if !isTabDrawerLayout { Spacer(minLength: 0) }
                DisclosureChevron(open: open)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.accent)
                    .sidebarTrailingSlot(isShellLayout && !isTabDrawerLayout)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.leading, rowInset)
            .padding(.top, Theme.Space.l)
            .padding(.bottom, Theme.Space.xs)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(String(localized: "Recent"))
        .accessibilityValue(open ? String(localized: "Expanded") : String(localized: "Collapsed [Assistant Sidebar e64447]"))
        .accessibilityAction(named: open ? String(localized: "Collapse") : String(localized: "Expand")) {
            withAnimation(Theme.Motion.state) { toggleRecentFolded() }
        }
        .accessibilityIdentifier("sidebar-recent-fold")
        if open {
            let shown = recent.map(\.sessionID)
            ForEach(recent) { conversationRow($0, among: shown) }
                .onMove { envModel.moveConversation(in: shown, from: $0, to: $1) }
            if let fold {
                AttentionFoldRow(folded: fold, open: attentionOpenBinding)
            }
        }
    }

    @ViewBuilder private func conversationRow(_ session: Session, among: [String]? = nil) -> some View {
        if envModel.conversationPinsOrthogonal && envModel.assistantLeaderIDs.contains(session.sessionID) {
            let directionName = envModel.directionNames[session.sessionID]
            let displayName = directionName.flatMap { $0.isEmpty ? nil : $0 } ?? session.displayTitle
            let isRowSelected: Bool = {
                if isDuoRegular {
                    if shownDirectionID == session.sessionID { return true }
                    guard shownPlace == nil, shownTodoID == nil, shownAgentKey == nil, shownDirectionID == nil else { return false }
                }
                return session.key == current
            }()
            AssistantSidebarDirection(
                direction: envModel.directionTree?.leader(session.sessionID),
                id: session.sessionID,
                name: displayName,
                isShell: isShellLayout,
                openAgent: openDirectionAgent,
                selected: isRowSelected,
                selectedFill: Self.selectedFill,
                lead: session.key,
                canMove: among != nil,
                regularTreeStyle: isDuoRegular, alignedColumn: alignedColumn,
                activeTodoID: isDuoRegular ? shownTodoID : nil,
                activeAgentKey: isDuoRegular ? shownAgentKey : nil,
                openTodo: isDuoRegular ? openDirectionTodo : nil,
                openTaskAgent: isDuoRegular ? openDirectionTaskAgent : nil
            ) { shades in
                row(session, named: directionName, drawsShade: shades, among: among)
            }
        } else {
            row(session, among: among)
        }
    }

    /// A conversation's title on one line. A 「1101 | 修复 | 主题」 title (docs/assistant/assistant.md「Chat titles」) has its day and
    /// kind in the secondary color: the topic is what the eye finds, and what a narrow drawer cuts at the end.
    @ViewBuilder func titleText(_ title: String, named: Bool) -> some View {
        if named, let t = ConversationTitle(title) {
            Text("\(Text(t.head).foregroundStyle(Color.secondary))\(t.topic)")
                .font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
        } else {
            Text(title).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
        }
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
                openTodoAgentChat(envModel.inHub(target), in: envModel)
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
            if !isShellLayout { ConversationMark(id: entry.id) }
            titleText(named, named: true)
            Spacer(minLength: Theme.Space.xs)
            directionStatus(counts, state: .idle, running: running)
        }
        .padding(.horizontal, rowInset)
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
    func stateWord(_ s: Session, under: Bool = false) -> String? {
        switch s.state {
        case .working: s.isBackgroundWorking || s.waitsInBackground ? s.stateLabel : s.state.label
        case .needsYou, .unread: s.state.label
        default: under ? AgentState.working.label : s.updatedAt.map { WhenText.text(of: $0) }
        }
    }
}
