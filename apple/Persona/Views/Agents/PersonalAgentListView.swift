import SwiftUI

/// Opens the Bots page from the Agents tab.
struct PersonalAgentsRoute: Hashable {}

/// The Bots page: the Lark gateway's personal agents (grok_bot, muse, …) and the computers' Orca bots (`PersonalAgentBot`) with
/// a view menu like the Lark gateway's (Group By / Sort By / Display / New Group / Reset to Default / View All), search, and in a
/// row's long-press menu pins, custom sections and Remove from List, with a folded Removed (N) section at the end (#138).
/// Prefs are shared with the web through the hub. Re-pulls on the hub's `agents` events.
struct PersonalAgentListView: View {
    @Environment(AppModel.self) private var model
    @State private var list = PersonalAgentListModel()
    @State private var paginationArmed = false
    private var sessions: [PersonalAgentSession] { (list.page?.rows ?? []).filter { !list.going.contains($0.id) } }
    private var sources: [PersonalAgentSourceStatus] { list.sources }
    private var loaded: Bool { list.page?.loaded == true }
    private var shownError: String? { list.page?.error ?? list.error }
    @State private var query = ""
    @State private var naming = false
    @State private var newSection = ""
    @State private var showRemoved = false
    private var store: PersonalAgentPrefsStore { .shared }
    /// The hub group this page reads through (the hub-level pages' group).
    private var group: String { model.hub?.group ?? "" }

    private var prefs: PersonalAgentPrefs { store.prefs }
    private var listQuery: SessionListQuery {
        SessionListQuery(legacy: AgentListLoadingPolicy.personal(prefs, query: query),
                         state: prefs.view.showMode == .unread ? "unread" : "",
                         provider: prefs.view.providerFilter.count == 1 ? prefs.view.providerFilter[0] : "", text: query)
    }
    /// Why a source lists nothing: its setup state, or its error.
    private var sourceHints: [String] { sources.compactMap { $0.setupHint ?? $0.error } }
    private var groups: [PersonalAgentGroup] { PersonalAgentArrange.arrange(sessions, prefs: prefs, query: list.page?.paged == true ? "" : query) }
    private var allProviders: [String] {
        var seen: [String] = []
        for s in sources.flatMap({ ($0.providers ?? []).map(\.provider) + ($0.accounts ?? []).map(\.provider) }) where !seen.contains(s) { seen.append(s) }
        for s in sessions where !seen.contains(s.provider) { seen.append(s.provider) }
        return seen
    }

    private func update(_ change: (inout PersonalAgentPrefs) -> Void) {
        store.update(model.api, change) { message in
            model.toast = Toast(String(localized: "Couldn't save: \(message)"), style: .error)
        }
    }

    var body: some View {
        List {
            if let error = shownError {
                Section { Label(error, systemImage: Theme.Icon.error).foregroundStyle(Theme.danger) }
            }
            ForEach(sources.flatMap { $0.accounts ?? [] }, id: \.accountId) { a in
                if let e = a.lastError, !e.isEmpty {
                    Section {
                        Label("\(a.displayName ?? a.provider): \(e)", systemImage: Theme.Icon.error)
                            .font(Theme.Font.caption).foregroundStyle(Theme.cautionText)
                    }
                }
            }
            // Sources that list nothing (failing, or not set up) while others list Agents: one notice above those Agents, so the
            // missing ones don't go unnoticed, as on the web (#3098). An empty list shows the same hints on their own, below.
            if loaded && shownError == nil && !sessions.isEmpty && !sourceHints.isEmpty {
                Section {
                    NoticeBanner(text: ([String(localized: "Some bots can't be listed right now")] + sourceHints).joined(separator: "\n"),
                                 lineLimit: nil)
                        .listRowInsets(EdgeInsets())
                        .listRowBackground(Color.clear)
                        .accessibilityIdentifier("personalAgents.sourceNotice")
                }
            }
            ForEach(groups) { g in
                Section {
                    ForEach(g.sessions) { s in
                        // No swipe actions (the owner asked, #138): pin, groups and Remove from List are in the long-press menu.
                        Group {
                            if let chat = s.botChat(group: group) {
                                // Through the path in a split's list column too, where a value link could open nothing further.
                                SettingsListLink(value: chat) { PersonalAgentRow(session: s, pinned: prefs.isPinned(s.id)) }
                            } else {
                                NavigationLink(value: s) { PersonalAgentRow(session: s, pinned: prefs.isPinned(s.id)) }
                            }
                        }
                        .contextMenu { rowMenu(s) }
                    }
                } header: {
                    if !g.label.isEmpty {
                        HStack(spacing: Theme.Space.xs) {
                            if g.id == "pinned" { ThemedIcon(Theme.Icon.pinned).imageScale(.small) }
                            Text(g.label)
                            Spacer()
                            if list.page?.paged != true, g.unread > 0 { Text("\(g.unread)").monospacedDigit() }
                        }
                    }
                }
            }
            if list.page?.hasMore == true {
                ProgressView()
                    .frame(maxWidth: .infinity)
                    .accessibilityIdentifier("personalAgents.nextPage")
                    .task(id: paginationArmed) { if paginationArmed { await list.page?.next() } }
            }
            if loaded && sessions.isEmpty && shownError == nil {
                if sourceHints.isEmpty {
                    Text("No bot chats yet").foregroundStyle(.secondary)
                } else {
                    ForEach(sourceHints, id: \.self) { hint in
                        Label(hint, systemImage: Theme.Icon.info).foregroundStyle(.secondary)
                    }
                }
            } else if loaded && groups.isEmpty && shownError == nil {
                Text("No matching sessions").foregroundStyle(.secondary)
            }
            if !list.removed.isEmpty { removedSection }
        }
        .navigationTitle("Bots")
        .pageSearchable(text: $query, prompt: String(localized: "Search Chats [Personal Agent List View feb955]"))
        .pageToolbar {
            ToolbarItem(placement: .primaryAction) { viewMenu }
        }
        .alert("New Group", isPresented: $naming) {
            TextField(String(localized: "Group name"), text: $newSection)
            Button("Cancel", role: .cancel) { newSection = "" }
            Button("Create") {
                let n = newSection
                update { $0.addSection(n) }
                newSection = ""
            }
        } message: { Text("Long-press a session to move it into this group.") }
        .overlay { if !loaded && shownError == nil { ProgressView() } }
        .refreshable { if let api = model.api { await list.refresh(api, query: listQuery, prefs: store) } }
        .task(id: listQuery) {
            paginationArmed = false
            if !query.isEmpty { try? await Task.sleep(for: .milliseconds(250)) }
            guard !Task.isCancelled, let api = model.api else { return }
            await list.selectQuery(api, query: listQuery, prefs: store)
        }
        .onChange(of: model.api?.config) { _, _ in Task { if let api = model.api { await list.load(api, query: listQuery, prefs: store) } } }
        .onChange(of: model.api?.group) { _, _ in Task { if let api = model.api { await list.load(api, query: listQuery, prefs: store) } } }
        .onScrollPhaseChange { _, phase in if phase != .idle { paginationArmed = true } }
        .task {
            var prefsTask: Task<Void, Never>?
            defer { prefsTask?.cancel() }
            let stream = PersonalAgentSync.shared.changes()
            if list.needsResyncOnAppear, let api = model.api {
                await list.handle(.all, api: api, query: listQuery, prefs: store) { api in
                    prefsTask?.cancel()
                    prefsTask = Task { await store.load(api) }
                }
            }
            for await change in stream {
                guard !Task.isCancelled, let api = model.api else { continue }
                await list.handle(change, api: api, query: listQuery, prefs: store) { api in
                    prefsTask?.cancel()
                    prefsTask = Task { await store.load(api) }
                }
            }
        }
    }

    private var viewMenu: some View {
        Menu {
            Picker(selection: Binding(get: { prefs.view.groupBy }, set: { g in update { $0.view.group = g.rawValue } })) {
                ForEach(AgentGroupBy.allCases, id: \.self) { Text($0.label).tag($0) }
            } label: { Label("Group By [Personal Agent List View 72148c]", systemImage: Theme.Icon.groupBy) }
                .pickerStyle(.menu)
            Picker(selection: Binding(get: { prefs.view.sortBy }, set: { v in update { $0.view.sort = v.rawValue } })) {
                ForEach(AgentSortBy.allCases, id: \.self) { Text($0.label).tag($0) }
            } label: { Label("Sort By", systemImage: Theme.Icon.upDown) }
                .pickerStyle(.menu)
            Menu {
                Picker("Display", selection: Binding(get: { prefs.view.showMode }, set: { v in update { $0.view.show = v.rawValue } })) {
                    ForEach(AgentShow.allCases, id: \.self) { Text($0.label).tag($0) }
                }
                .pickerStyle(.inline)
                if allProviders.count > 1 {
                    Section("Source") {
                        ForEach(allProviders, id: \.self) { p in
                            Toggle(PersonalAgentArrange.providerLabel(p), isOn: Binding(
                                get: { prefs.view.providerFilter.isEmpty || prefs.view.providerFilter.contains(p) },
                                set: { _ in let all = allProviders; update { $0.toggleProvider(p, all: all) } }))
                        }
                    }
                }
            } label: { Label("Display", systemImage: Theme.Icon.view) }
            Divider()
            Button { naming = true } label: { Label("New Group", systemImage: Theme.Icon.newGroup) }
            if !prefs.sections.isEmpty {
                Menu {
                    ForEach(prefs.sections) { sec in
                        Button(role: .destructive) { update { $0.removeSection(sec.id) } } label: { Text(sec.name) }
                    }
                } label: { Label("Delete Group", systemImage: Theme.Icon.deleteGroup) }
            }
            Divider()
            Button { update { $0.resetView() } } label: { Label("Reset to Default", systemImage: Theme.Icon.resetDefaults) }
                .disabled(prefs.view.isDefault)
            Button {
                query = ""
                update { $0.view.show = nil; $0.view.providers = nil }
            } label: { Label("View All", systemImage: Theme.Icon.listView) }
        } label: {
            ThemedIcon(prefs.view.isDefault ? Theme.Icon.filter : Theme.Icon.filterActive)
        }
        .accessibilityLabel("Filter and sort")
    }

    /// Removed (N), folded: what Remove from List took out, each with Restore. A new message brings one back by itself.
    private var removedSection: some View {
        Section {
            DisclosureSection(isExpanded: $showRemoved) {
                ForEach(list.removed) { s in
                    HStack(spacing: Theme.Space.m) {
                        PersonalAgentRow(session: s)
                        Button { restore(s) } label: { Text("Restore").lineLimit(1) }
                            .themedButton()
                            .accessibilityIdentifier("personalAgents.restore")
                    }
                }
            } label: {
                // On the label: on the group it would name every row inside too.
                Label("Removed (\(list.removed.count))", systemImage: Theme.Icon.hide).lineLimit(1)
                    .accessibilityIdentifier("personalAgents.removed")
            }
        } footer: {
            if showRemoved { Text("Removed chats stay with their source and come back on their own when a new message arrives.") }
        }
    }

    @ViewBuilder private func rowMenu(_ s: PersonalAgentSession) -> some View {
        Button { update { $0.togglePin(s.id) } } label: {
            prefs.isPinned(s.id) ? Label("Unpin [Personal Agent List View c92179]", systemImage: Theme.Icon.unpin) : Label("Pin [Personal Agent List View 173f88]", systemImage: Theme.Icon.pin)
        }
        if !prefs.sections.isEmpty {
            Menu {
                ForEach(prefs.sections) { sec in
                    Button { update { $0.assign(s.id, to: prefs.assign[s.id] == sec.id ? nil : sec.id) } } label: {
                        if prefs.assign[s.id] == sec.id { Label(sec.name, systemImage: Theme.Icon.done) } else { Text(sec.name) }
                    }
                }
                if prefs.assign[s.id] != nil {
                    Button("Remove from Group") { update { $0.assign(s.id, to: nil) } }
                }
            } label: { Label("Move to Group", systemImage: Theme.Icon.folder) }
        }
        Divider()
        Button(role: .destructive) { remove(s) } label: { Label("Remove from List", systemImage: Theme.Icon.hide) }
    }

    private static func title(_ s: PersonalAgentSession) -> String { s.title.isEmpty ? s.sessionKey : s.title }

    /// The row goes at once; the toast offers Undo; a refusal brings it back and says why.
    private func remove(_ s: PersonalAgentSession) {
        guard let api = model.api else { return }
        Task {
            do {
                try await list.remove(s, api: api)
                model.toast = Toast(String(localized: "Removed “\(Self.title(s))”. It comes back when it gets a new message."), style: .success,
                                    action: Toast.Action(title: String(localized: "Undo")) { restore(s) })
            } catch {
                model.toast = Toast(String(localized: "Couldn't remove from the list: \(error.localizedDescription)"), style: .error)
            }
        }
    }

    private func restore(_ s: PersonalAgentSession) {
        guard let api = model.api else { return }
        Task {
            do {
                try await list.restore(s, api: api)
                model.toast = Toast(String(localized: "Restored “\(Self.title(s))”"), style: .success)
            } catch {
                model.toast = Toast(String(localized: "Couldn't restore: \(error.localizedDescription)"), style: .error)
            }
        }
    }
}

/// A row says when it was last active: under its name, or beside it for an Orca bot, whose second line is what matters now
/// (`PersonalAgentBot.line`) and whose items that need the user, once there are any, are counted at the end instead.
private struct PersonalAgentRow: View {
    let session: PersonalAgentSession
    var pinned = false
    /// A bot's items that wait for the user: the count at the end is theirs, before the unread one's.
    private var needsYou: Int { session.bot?.needsYou ?? 0 }

    var body: some View {
        if session.bot == nil {
            row
        } else {
            row.accessibilityElement(children: .combine) // name, state and count, read as one
        }
    }

    private var title: some View {
        Text(session.title.isEmpty ? session.sessionKey : session.title).lineLimit(1)
    }

    private var lastActive: some View {
        Text(session.rankTime, format: .relative(presentation: .named))
            .font(Theme.Font.label).foregroundStyle(.secondary)
    }

    private var row: some View {
        HStack(spacing: Theme.Space.m) {
            if pinned { ThemedIcon(Theme.Icon.pinned).imageScale(.small).foregroundStyle(.orange).accessibilityLabel("Pinned [Personal Agent List View fb47db]") }
            PersonalAgentAvatar(session: session, size: 32)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                if let bot = session.bot {
                    HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                        title.layoutPriority(1)
                        if needsYou == 0, session.unreadCount == 0, session.rankTimeMs > 0 {
                            Spacer(minLength: 0)
                            lastActive.lineLimit(1)
                        }
                    }
                    if let line = bot.line(preview: session.previewText) {
                        PersonalAgentBotLine(status: bot.status, text: line)
                    }
                } else {
                    title
                    lastActive
                }
            }
            .padding(.leading, session.parentSessionKey == nil ? 0 : Theme.Space.l)
            .frame(maxWidth: session.bot == nil ? nil : .infinity, alignment: .leading) // so the time stands at the row's end
            if session.bot == nil { // a bot's line says it when its computer can't be reached
                Spacer(minLength: Theme.Space.s)
                if !session.canSend { ThemedIcon(Theme.Icon.locked).foregroundStyle(.secondary) }
            }
            if needsYou > 0 || session.unreadCount > 0 {
                CountBadge(count: needsYou > 0 ? needsYou : session.unreadCount,
                           look: needsYou > 0 ? .needs : .tone(StatusPalette.unread),
                           label: needsYou > 0 ? StateName.count(.needsYou, needsYou) : nil)
            }
        }
    }
}

/// A bot's second line, after its state's mark: the Agents' own for their states, and for a paused bot the pause sign, since
/// no Agent is ever that. At rest the words stand alone. VoiceOver skips the mark: the words say it.
private struct PersonalAgentBotLine: View {
    let status: PersonalAgentBot.Status
    let text: String

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            mark.accessibilityHidden(true)
            Text(text).lineLimit(1)
        }
        .font(Theme.Font.label).foregroundStyle(.secondary)
    }

    @ViewBuilder private var mark: some View {
        switch status {
        case .needsYou: StatusDot(state: .needsYou, size: Theme.Size.dotXS)
        case .working: StatusDot(state: .working, size: Theme.Size.dotXS)
        case .unavailable: StatusDot(state: .offline, size: Theme.Size.dotXS)
        case .paused: ThemedIcon(Theme.Icon.pause).imageScale(.small)
        case .idle: EmptyView()
        }
    }
}
