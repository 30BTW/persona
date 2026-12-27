import SwiftUI
import PersonaWire

#if os(iOS)
/// Search over the whole window, the open iPhone Duo's (#3705), as ChatGPT's there: the field at the window's foot, over
/// the keyboard, × beside it; the conversations above, the latest first, and what matches as it is typed. A row opens its
/// conversation. The Sidebar layout's one search (#4206, the owner), from its foot's Search at every width: two scopes,
/// Persona's chats and the Agents, starting on the one in front. The shell's drawer and the Separate layout's iPad keep
/// the sidebar's own search, its field at the sidebar's top.
struct AssistantFullSearch: View {
    /// What it looks through.
    enum Scope: Hashable {
        case chats, agents, places
    }

    struct QuickPlace: Identifiable {
        let id: String
        let title: String
        let subtitle: String
        let symbol: String
        let tint: Color
        let page: ShellPage
    }

    var open: (SessionKey) -> Void
    /// Opens an Agent's chat; nil: Persona's chats only, no scopes.
    /// Not `openAgent`: a stored property's name stays in the Release binary, and that is a DEBUG launch switch
    /// (scripts/test/test_apple_release_switch_names.py, #8306).
    var onOpenAgent: ((SessionKey) -> Void)? = nil
    /// Opens a sidebar place/page or domain space directly from Quick Switcher (`⌘K`).
    var onOpenPlace: ((ShellPage) -> Void)? = nil
    /// Opens Settings after dismissing the full-screen search cover to avoid `.fullScreenCover` transition races (P0-8 #1).
    var onOpenSettings: (() -> Void)? = nil
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var query = ""
    @State private var scope: Scope
    /// Where the system puts its bars down the side (the open iPhone Duo on its side): nothing is above the page there.
    @State private var barEdge: HorizontalEdge?
    @FocusState private var focused: Bool
    /// What was said in the chats, found by the manager (#6284): merged into the title / last-message matches.
    @State private var chatSearch: AssistantChatSearch? // made on the first query (P3: no work in the initial value)
    @State private var rankedAgents: RankedAgents?

    private struct RankedAgents {
        var query: String
        var rowsByGroup: [String: [Session]]
    }

    /// `query`: words to start with (the To-dos list's "Search Chats for …"); none from anywhere else.
    init(scope: Scope = .chats, query: String = "", open: @escaping (SessionKey) -> Void,
         onOpenAgent: ((SessionKey) -> Void)? = nil, onOpenPlace: ((ShellPage) -> Void)? = nil,
         onOpenSettings: (() -> Void)? = nil) {
        self.open = open
        self.onOpenAgent = onOpenAgent
        self.onOpenPlace = onOpenPlace
        self.onOpenSettings = onOpenSettings
        _scope = State(initialValue: onOpenAgent == nil ? .chats : scope)
        _query = State(initialValue: query)
    }

    /// The sidebar's conversations (the latest first), read here: the sidebar under the cover is off the window, and what
    /// it handed in would not follow a conversation that comes or is renamed meanwhile.
    private var hits: [AssistantSearchMerge.Row] {
        let local = AssistantSidebarSearch.filter(model.assistantConversations, query)
        guard let answer = chatSearch?.answer(for: query) else { return local.map { AssistantSearchMerge.Row(session: $0) } }
        return AssistantSearchMerge.rows(local: local, answer: answer, known: model.assistantConversations + model.archivedConversations)
    }

    private var agentQuery: String { scope == .agents ? AssistantChatSearch.trimmed(query) : "" }
    private var chatQuery: String { scope == .chats ? query : "" }

    /// Hub-ranked matches may include history absent from the local list. Recents and a hub's results while its search
    /// is unavailable or pending come from the active rows already on the phone.
    private var agentHits: [Session] {
        let ranked = rankedAgents?.query == agentQuery ? rankedAgents?.rowsByGroup ?? [:] : [:]
        let remote = model.groupIDs.flatMap { ranked[$0] ?? [] }
        let terms = AgentParsedQuery.parse(query).terms
        let local = model.allSessions
            .filter { ranked[$0.group] == nil && !$0.assistant && $0.isSubagent != true && $0.archived != true
                && (terms.isEmpty || $0.matchesScope(.all, terms: terms)) }
            .sorted { $0.sortDate > $1.sortDate }
        return Array((remote + local).prefix(Self.agentsShown))
    }

    private func searchAgents(_ query: String) async {
        rankedAgents = nil
        guard !query.isEmpty else { return }
        try? await Task.sleep(for: AssistantChatSearch.settle)
        guard !Task.isCancelled else { return }
        let clients = model.groupIDs.compactMap { model.api($0) }
        await HubFanOut.run(clients, fetch: { try await $0.searchAgentSessions(query, limit: Self.agentsShown) }) { client, result in
            guard !Task.isCancelled, case .success(let rows?) = result else { return }
            var matches = rankedAgents ?? RankedAgents(query: query, rowsByGroup: [:])
            matches.rowsByGroup[client.group] = rows
            rankedAgents = matches
        }
    }

    /// How many Agents it lists at most: the latest, a screen or two.
    nonisolated private static let agentsShown = 50

    /// Pages, domain spaces, and settings matching the query for Web `⌘K`-style quick jumping.
    private var placeHits: [QuickPlace] {
        var items: [QuickPlace] = [
            QuickPlace(id: "main", title: String(localized: "Main Chat"), subtitle: String(localized: "Assistant"),
                       symbol: Theme.Icon.home, tint: Theme.accent, page: .conversation),
            QuickPlace(id: "overview", title: String(localized: "Overview [Sidebar]", defaultValue: "Overview", comment: "Quick switcher entry for Overview"),
                       subtitle: String(localized: "Daily briefing"), symbol: Theme.Icon.overview, tint: Theme.Hue.blue, page: .overview),
            QuickPlace(id: "inbox", title: String(localized: "Inbox"), subtitle: String(localized: "Messages and triage"),
                       symbol: Theme.Icon.inbox, tint: Theme.Hue.blue, page: .inbox),
            QuickPlace(id: "todos", title: String(localized: "Tasks [Tasks Kernel]"), subtitle: String(localized: "Tasks and blockers"),
                       symbol: Theme.Icon.goal, tint: Theme.Hue.purple, page: .todos),
            QuickPlace(id: "routines", title: String(localized: "Scheduled Tasks"), subtitle: String(localized: "Recurring jobs"),
                       symbol: Theme.Icon.schedule, tint: Theme.Hue.orange, page: .routines),
            QuickPlace(id: "knowledge", title: String(localized: "Knowledge"), subtitle: String(localized: "Projects, people, notes"),
                       symbol: Theme.Icon.knowledge, tint: Theme.Hue.teal, page: .knowledge),
        ]
        if model.showsHealthDestination {
            items.append(QuickPlace(id: "health", title: String(localized: "Health"), subtitle: String(localized: "Health and reports"),
                                    symbol: Theme.Icon.health, tint: Theme.Hue.pink, page: .health))
        }
        items.append(contentsOf: [
            QuickPlace(id: "resources", title: String(localized: "Resources"), subtitle: String(localized: "Computers and quota"),
                       symbol: Theme.Icon.machines, tint: Theme.Hue.indigo, page: .machines),
            QuickPlace(id: "new-chat", title: String(localized: "New Chat [Quick Actions ea4b29]"), subtitle: String(localized: "Start a fresh conversation"),
                       symbol: Theme.Icon.compose, tint: Theme.accent, page: .newConversation),
        ])
        for space in SpaceStore.shared.sidebar {
            items.append(QuickPlace(id: "space-\(space.id)", title: space.name, subtitle: String(localized: "Space"),
                                    symbol: Theme.Icon.folder, tint: Theme.Hue.teal, page: .space(space.id)))
        }
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !q.isEmpty else { return items }
        let opts: String.CompareOptions = [.caseInsensitive, .diacriticInsensitive, .widthInsensitive]
        return items.filter { $0.title.range(of: q, options: opts) != nil || $0.subtitle.range(of: q, options: opts) != nil }
    }

    private var showsSettingsQuickRow: Bool {
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !q.isEmpty else { return true }
        let title = String(localized: "Settings")
        let subtitle = String(localized: "Preferences, models, devices")
        let opts: String.CompareOptions = [.caseInsensitive, .diacriticInsensitive, .widthInsensitive]
        return title.range(of: q, options: opts) != nil || subtitle.range(of: q, options: opts) != nil
    }

    var body: some View {
        let agents = scope == .agents ? agentHits : []
        let places = scope == .places ? placeHits : []
        List {
            switch scope {
            case .chats:
                Section {
                    ForEach(hits) { row($0.session, said: $0.hit) }
                } header: {
                    heading(query.isEmpty ? String(localized: "Recent") : String(localized: "\(hits.count) Chats [Assistant Sidebar a72a2a]"))
                }
                .listRowSeparator(.hidden)
                .listRowBackground(Color.clear)
            case .agents:
                Section {
                    ForEach(agents) { agentRow($0) }
                } header: {
                    heading(query.isEmpty ? String(localized: "Recent") : String(localized: "\(agents.count) Agents [Full Search]"))
                }
                .listRowSeparator(.hidden)
                .listRowBackground(Color.clear)
            case .places:
                Section {
                    ForEach(places) { placeRow($0) }
                    settingsQuickRow
                } header: {
                    heading(String(localized: "Pages & Spaces"))
                }
                .listRowSeparator(.hidden)
                .listRowBackground(Color.clear)
            }
        }
        .listStyle(.plain)
        .scrollContentBackground(.hidden)
        .contentMargins(.bottom, Theme.Size.box64, for: .scrollContent)
        .scrollDismissesKeyboard(.interactively)
        .accessibilityIdentifier("full-search") // the list's own: on the whole page it named the bar's field and × too
        .overlay {
            let empty = switch scope {
            case .chats: hits.isEmpty
            case .agents: agents.isEmpty
            case .places: places.isEmpty && !showsSettingsQuickRow
            }
            if !query.isEmpty, empty {
                VStack(spacing: Theme.Space.sm) {
                    ThemedIcon(Theme.Icon.search).font(Theme.Font.title).foregroundStyle(.tertiary)
                    Text("No Results for “\(query)”").font(Theme.Font.secondary).foregroundStyle(.secondary)
                }
            }
        }
        // Which to look through, at the top (#4206); only where Agents can be opened from here.
        .safeAreaInset(edge: .top, spacing: 0) { if onOpenAgent != nil { scopes } }
        .readsVerticalBarEdge($barEdge)
        // At the foot, over the keyboard (the inset rides on it), as ChatGPT's.
        .safeAreaInset(edge: .bottom, spacing: 0) {
            VStack(spacing: 0) {
                Divider()
                bar
            }
            .background(Theme.pageBackground)
        }
        .background(Theme.pageBackground.ignoresSafeArea())
        .onAppear { focused = true }
        .onChange(of: chatQuery, initial: true) { _, q in
            if chatSearch == nil, !q.isEmpty { chatSearch = AssistantChatSearch() }
            chatSearch?.search(q, api: model.api, on: model.features(model.hub?.group ?? "").contains(AssistantChatSearch.feature))
        }
        .task(id: agentQuery) { await searchAgents(agentQuery) }
        .accessibilityAction(.escape) { dismiss() } // VoiceOver's scrub, as on a sheet
    }

    private var bar: some View {
        HStack(spacing: Theme.Space.m) {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.search).foregroundStyle(.secondary)
                let placeholder = switch scope {
                case .chats: String(localized: "Search Chats [Assistant Sidebar 55c9e4]")
                case .agents: String(localized: "Search Agents [Full Search]")
                case .places: String(localized: "Jump to Page or Space…")
                }
                TextField(placeholder, text: $query)
                    .font(Theme.Font.body)
                    .focused($focused)
                    .submitLabel(.search)
                    .autocorrectionDisabled()
                    .accessibilityIdentifier("full-search-field")
                if !query.isEmpty {
                    // Hit as a finger-sized square over the field's end, the glyph where it was (#6577).
                    Button { query = "" } label: { ThemedIcon(Theme.Icon.clear).foregroundStyle(.tertiary).tapTargetOutset(.all) }
                        .buttonStyle(.plain)
                        .accessibilityLabel("Clear Search")
                        .accessibilityIdentifier("full-search-clear")
                }
            }
            .padding(.horizontal, Theme.Space.l)
            .scaledFrame(minHeight: Theme.Size.tapTarget)
            .modifier(ComposerSurface())
            Button { dismiss() } label: {
                ThemedIcon(Theme.Icon.close)
                    .font(Theme.Font.heading)
                    .foregroundStyle(Color.primary)
                    .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .modifier(ComposerSurface())
            }
            .buttonStyle(.plain)
            .keyboardShortcut(.cancelAction) // Esc: a cover has no swipe down
            .accessibilityLabel("Close")
            .accessibilityIdentifier("full-search-close")
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.top, Theme.Space.s)
        .padding(.bottom, Theme.Space.m)
        .background {
            LinearGradient(
                colors: [Theme.pageBackground.opacity(0), Theme.pageBackground.opacity(0.95), Theme.pageBackground],
                startPoint: .top,
                endPoint: .bottom
            )
            .ignoresSafeArea(edges: .bottom)
        }
    }

    /// Chats | Agents | Pages, the scope's segments.
    private var scopes: some View {
        var options: [(value: Scope, label: String)] = [
            (value: Scope.chats, label: String(localized: "Chats")),
            (value: Scope.agents, label: String(localized: "Agents")),
        ]
        if onOpenPlace != nil {
            options.append((value: Scope.places, label: String(localized: "Pages")))
        }
        return SegmentedChoice(String(localized: "Search In [Full Search]"), options, selection: $scope)
            .accessibilityIdentifier("full-search-scope")
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.s)
            // Under side bars nothing is above it: off the display's edge, as the sidebar's columns there (#4853).
            .padding(.top, barEdge == nil ? Theme.Space.flush : Theme.Space.s)
    }

    private func placeRow(_ item: QuickPlace) -> some View {
        Button {
            Haptics.tap()
            onOpenPlace?(item.page)
        } label: {
            HStack(spacing: Theme.Space.m) {
                ThemedIcon(item.symbol)
                    .font(Theme.Font.body)
                    .foregroundStyle(item.tint)
                    .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .background(RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous).fill(Theme.Fill.well))
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(item.title).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
                    Text(item.subtitle).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(1)
                }
                Spacer(minLength: 0)
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("full-search-place-\(item.id)")
    }

    @ViewBuilder private var settingsQuickRow: some View {
        let title = String(localized: "Settings")
        if showsSettingsQuickRow {
            Button(action: openSettings) {
                HStack(spacing: Theme.Space.m) {
                    ThemedIcon(Theme.Icon.settings)
                        .font(Theme.Font.body)
                        .foregroundStyle(.secondary)
                        .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                        .background(RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous).fill(Theme.Fill.well))
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(title).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
                        Text(String(localized: "Preferences, models, devices")).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(1)
                    }
                    Spacer(minLength: 0)
                }
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("full-search-place-settings")
        }
    }

    private func openSettings() {
        Haptics.tap()
        if let onOpenSettings {
            onOpenSettings()
        } else {
            dismiss()
            model.selectedTab = .settings
        }
    }

    private func heading(_ text: String) -> some View {
        Text(text)
            .font(Theme.Font.secondaryMedium)
            .foregroundStyle(Color.primary)
            .textCase(nil)
    }

    /// An Agent found: its mark in its state's color, its title, and where the words were found (else its state and
    /// computer, as the Agents list says them). Opens its chat.
    private func agentRow(_ s: Session) -> some View {
        let snippet = query.isEmpty ? nil : s.evidenceSnippet(query: query)
        let machine = model.machine(s.machineRef)
        let preferTab = model.prefersHerdrTabName(for: s)
        let title = s.fullSearchTitle(preferTab: preferTab)
        return Button {
            onOpenAgent?(s.key)
        } label: {
            HStack(spacing: Theme.Space.m) {
                SessionAvatar(machine: machine, state: s.countedState, size: Theme.Size.tapTarget)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    HStack(spacing: Theme.Space.xs) {
                        Text(title).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
                        if s.isBot { SessionBotMark() }
                        if s.isArchivedAgent { Chip(text: String(localized: "Archived"), compact: true) }
                    }
                    Group {
                        if let snippet, snippet.role != .title {
                            Text(snippet.before) + Text(snippet.match).bold() + Text(snippet.after)
                        } else {
                            Text(s.fullSearchSubtitle(stateLabel: s.countedState.label, machine: machine?.name, preferTab: preferTab))
                        }
                    }
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                }
                Spacer(minLength: 0)
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("full-search-agent")
    }

    /// `said`: the message a search found it by (#6284): its sentence in place of the last message, and opened at.
    private func row(_ s: Session, said: AssistantSearchAnswer.Hit? = nil) -> some View {
        let isMain = s.key == model.assistantMain
        let title = isMain ? String(localized: "Main Chat")
            : s.title.isEmpty || s.title == "Claude Code" ? String(localized: "New Chat [Quick Actions ea4b29]") : s.title
        let preview = s.lastText.map { Fmt.plain($0).replacingOccurrences(of: "\n", with: " ") } ?? ""
        return Button {
            if let said { model.messageJump = MessageJump(key: s.key, item: said.itemID) }
            open(s.key)
        } label: {
            HStack(spacing: Theme.Space.m) {
                ThemedIcon(isMain ? Theme.Icon.home : Theme.Icon.conversation) // the main conversation's own, as its sidebar row (#9973)
                    .font(Theme.Font.body)
                    .foregroundStyle(.secondary)
                    .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .background(RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous).fill(Theme.Fill.well))
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(title).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
                    if let said {
                        SearchSaidLine(hit: said)
                    } else if !preview.isEmpty {
                        Text(preview).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(1)
                    }
                }
                Spacer(minLength: 0)
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("full-search-row")
    }
}
#endif
