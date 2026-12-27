import SwiftUI
import PersonaWire

/// Single reference holder for Duo Wave 2 chat extras (`ChatSearchSheet`, `ContextInspectorSheet`), keeping
/// `ChatView`'s value stack frame small (`MainPagesStackTests`, P3).
@MainActor @Observable final class ChatDuoExtrasUI {
    var showInChatSearch = false
    var showContextInspector = false
}

#if os(iOS)
/// Hosts Duo chat sheets, Send Now 409 alert, `⌘F` shortcut, and debug hooks outside `ChatView.body` so `ChatView`'s
/// main-thread first-render stack stays well below its ceiling (`MainPagesStackTests`).
struct ChatDuoExtrasModifier: ViewModifier {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let shownKey: SessionKey
    let session: Session?
    let store: ChatStore
    let duoExtras: ChatDuoExtrasUI
    @Binding var pane: SessionPane
    let style: ChatStyle

    func body(content: Content) -> some View {
        content
            .sheet(isPresented: Bindable(duoExtras).showInChatSearch) {
                ChatSearchSheet(items: store.items) { itemID in
                    model.messageJump = MessageJump(key: shownKey, item: itemID)
                }
                .presentationDetents([.medium, .large])
                .presentationDragIndicator(.visible)
                .presentationBackground(Theme.groupedPage)
            }
            .stackSegment()
            .sheet(isPresented: Bindable(duoExtras).showContextInspector) {
                let canAssistantCompact = model.canCompact(key)
                let canAgentCompact = session?.assistant != true && session?.canSend == true
                let compactAction: (() -> Void)? = if canAssistantCompact {
                    { Task { await model.compactConversation(key) } }
                } else if canAgentCompact {
                    { Task { _ = await model.send(key, text: "/compact") } }
                } else {
                    nil
                }
                ContextInspectorSheet(
                    usage: ContextUsage(session),
                    items: store.items,
                    isCompacting: session?.compaction?.state == .running || model.compactionRequests[key] != nil,
                    onCompact: compactAction
                ) { itemID in
                    model.messageJump = MessageJump(key: shownKey, item: itemID)
                }
                .presentationDetents([.large])
                .presentationDragIndicator(.visible)
                .presentationBackground(Theme.groupedPage)
            }
            .stackSegment()
            .alert(String(localized: "Stop Background Tasks & Send Now?"), isPresented: Binding(
                get: { model.pendingBackgroundSendNow == key },
                set: { if !$0, model.pendingBackgroundSendNow == key { model.pendingBackgroundSendNow = nil } }
            )) {
                Button(String(localized: "Stop & Send Now"), role: .destructive) {
                    Task { await model.sendQueuedNow(key, stopBackground: true) }
                }
                Button(String(localized: "Cancel"), role: .cancel) { model.pendingBackgroundSendNow = nil }
            } message: {
                Text(String(localized: "Running background tasks are holding the queue. Stop them to deliver your queued messages immediately."))
            }
            .stackSegment()
            .background {
                Button("") { duoExtras.showInChatSearch = true }
                    .keyboardShortcut("f", modifiers: .command)
                    .frame(width: Theme.Space.flush, height: Theme.Space.flush)
                    .opacity(0)
                    .accessibilityHidden(true)
            }
            #if DEBUG
            .task(id: key) {
                let d = UserDefaults.standard
                if let ws = d.string(forKey: "openWorkspacePane"), style == .dev {
                    try? await Task.sleep(for: .milliseconds(600))
                    switch ws {
                    case "files": pane = .files
                    case "git": pane = .git
                    case "terminal": pane = .terminal
                    default: break
                    }
                }
                if d.bool(forKey: "openChatSearch") {
                    try? await Task.sleep(for: .milliseconds(600))
                    duoExtras.showInChatSearch = true
                }
                if d.bool(forKey: "openContextInspector") {
                    try? await Task.sleep(for: .milliseconds(600))
                    duoExtras.showContextInspector = true
                }
            }
            #endif
    }
}
#endif

// MARK: - In-Chat Search Logic (aligned with Web `ChatSearch.tsx` + `chat-search-match.ts`)

nonisolated struct ChatSearchHit: Identifiable, Equatable, Sendable {
    enum Category: String, Sendable {
        case user, assistant, tool, thinking
    }

    let id: String
    let itemID: String
    let category: Category
    let label: String
    let snippet: String
}

nonisolated enum ChatSearchMatcher {
    static func search(_ items: [Item], query: String) -> [ChatSearchHit] {
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !q.isEmpty else { return [] }
        let opts: String.CompareOptions = [.caseInsensitive, .diacriticInsensitive, .widthInsensitive]
        var hits: [ChatSearchHit] = []
        for item in items where item.withdrawn != true {
            let text = searchableText(for: item)
            guard !text.isEmpty, let range = text.range(of: q, options: opts) else { continue }
            let snippet = excerpt(in: text, around: range)
            let (category, label) = describe(item)
            hits.append(ChatSearchHit(id: "\(item.id)-\(item.seq)", itemID: item.id,
                                      category: category, label: label, snippet: snippet))
            if hits.count >= 120 { break }
        }
        return hits.reversed()
    }

    private static func searchableText(for item: Item) -> String {
        var parts: [String] = []
        if let name = item.toolName, !name.isEmpty { parts.append(name) }
        if let text = item.text, !text.isEmpty { parts.append(text) }
        if let input = item.toolInput {
            let raw = input.compactSummary
            if !raw.isEmpty { parts.append(raw) }
        }
        return parts.joined(separator: " ")
    }

    private static func describe(_ item: Item) -> (ChatSearchHit.Category, String) {
        if item.role == "user" { return (.user, "You") }
        if let tool = item.toolName, !tool.isEmpty { return (.tool, tool) }
        if item.kind == .thinking { return (.thinking, "Thinking") }
        return (.assistant, "Reply")
    }

    private static func excerpt(in text: String, around range: Range<String.Index>) -> String {
        let cleaned = text.replacingOccurrences(of: "\n", with: " ")
        guard let cleanRange = cleaned.range(of: String(text[range]), options: [.caseInsensitive, .diacriticInsensitive]) else {
            return String(cleaned.prefix(120))
        }
        let start = cleaned.index(cleanRange.lowerBound, offsetBy: -36, limitedBy: cleaned.startIndex) ?? cleaned.startIndex
        let end = cleaned.index(cleanRange.upperBound, offsetBy: 64, limitedBy: cleaned.endIndex) ?? cleaned.endIndex
        let prefix = start > cleaned.startIndex ? "…" : ""
        let suffix = end < cleaned.endIndex ? "…" : ""
        return prefix + String(cleaned[start..<end]).trimmingCharacters(in: .whitespaces) + suffix
    }
}

private nonisolated extension JSONValue {
    var compactSummary: String {
        switch self {
        case .string(let s): return s
        case .object(let dict):
            return dict.values.compactMap { v -> String? in
                if case .string(let s) = v { return s }
                return nil
            }.joined(separator: " ")
        default: return ""
        }
    }
}

// MARK: - Progressive Context Inspector Logic (aligned with Web `context-inspector.ts`)

nonisolated struct ContextBucket: Identifiable, Equatable, Sendable {
    enum Kind: String, CaseIterable, Sendable {
        case user, assistant, tools, injected
    }

    let kind: Kind
    let itemCount: Int
    let estimatedChars: Int
    var id: String { kind.rawValue }
}

nonisolated struct ContextHeavyItem: Identifiable, Equatable, Sendable {
    let id: String
    let itemID: String
    let kind: ContextBucket.Kind
    let title: String
    let estimatedChars: Int
    let preview: String
}

nonisolated struct ContextBreakdown: Equatable, Sendable {
    let buckets: [ContextBucket]
    let totalChars: Int
    let heaviest: [ContextHeavyItem]

    static func analyze(_ items: [Item]) -> ContextBreakdown {
        var counts: [ContextBucket.Kind: Int] = [:]
        var chars: [ContextBucket.Kind: Int] = [:]
        var heavy: [ContextHeavyItem] = []

        for item in items where item.withdrawn != true {
            let kind: ContextBucket.Kind
            if item.injected != nil {
                kind = .injected
            } else if item.toolName != nil || item.kind == .toolUse || item.kind == .toolResult {
                kind = .tools
            } else if item.role == "user" {
                kind = .user
            } else {
                kind = .assistant
            }
            let text = item.text ?? ""
            let inputLen = item.toolInput?.compactSummary.count ?? 0
            let len = text.count + inputLen
            guard len > 0 else { continue }
            counts[kind, default: 0] += 1
            chars[kind, default: 0] += len
            let title = item.toolName ?? (kind == .user
                ? String(localized: "User message [Context Inspector]", defaultValue: "User message")
                : kind == .injected
                    ? String(localized: "Injected context [Context Inspector]", defaultValue: "Injected context")
                    : String(localized: "Assistant reply [Context Inspector]", defaultValue: "Assistant reply"))
            heavy.append(ContextHeavyItem(
                id: "\(item.id)-\(item.seq)",
                itemID: item.id,
                kind: kind,
                title: title,
                estimatedChars: len,
                preview: String(text.prefix(240)).trimmingCharacters(in: .whitespacesAndNewlines)
            ))
        }

        let total = chars.values.reduce(0, +)
        let buckets = ContextBucket.Kind.allCases.compactMap { k -> ContextBucket? in
            let c = chars[k, default: 0]
            guard c > 0 else { return nil }
            return ContextBucket(kind: k, itemCount: counts[k, default: 0], estimatedChars: c)
        }.sorted { $0.estimatedChars > $1.estimatedChars }

        let top = heavy.sorted { $0.estimatedChars > $1.estimatedChars }.prefix(12)
        return ContextBreakdown(buckets: buckets, totalChars: total, heaviest: Array(top))
    }
}

// MARK: - Turn Web Sources Extractor (aligned with Web `turn-sources.ts`, respects Super Rule 2)

nonisolated struct TurnWebSource: Identifiable, Hashable, Sendable {
    let url: URL
    let host: String
    var id: String { url.absoluteString }
}

nonisolated enum TurnSourcesExtractor {
    private static let pattern = try! NSRegularExpression(pattern: #"https?://[^\s<>")\]']+"#)

    static func extract(from items: [Item]) -> [TurnWebSource] {
        var seen: Set<String> = []
        var out: [TurnWebSource] = []
        for item in items {
            guard item.kind == .toolUse || item.kind == .toolResult else { continue }
            let tool = (item.toolName ?? "").lowercased()
            let isWebTool = tool.contains("web") || tool.contains("search") || tool.contains("fetch") || tool.contains("browse")
            guard isWebTool else { continue }
            let hay = [item.text ?? "", item.toolInput?.compactSummary ?? ""].joined(separator: " ")
            let ns = hay as NSString
            for match in pattern.matches(in: hay, range: NSRange(location: 0, length: ns.length)) {
                let raw = ns.substring(with: match.range).trimmingCharacters(in: CharacterSet(charactersIn: ".,;:!?"))
                guard let url = URL(string: raw), let host = url.host, !host.isEmpty else { continue }
                let normalized = url.absoluteString
                if seen.insert(normalized).inserted {
                    out.append(TurnWebSource(url: url, host: host.replacingOccurrences(of: "^www\\.", with: "", options: .regularExpression)))
                }
                if out.count >= 8 { return out }
            }
        }
        return out
    }

    /// Maps each completed turn's answer item ID to deduplicated web sources referenced by that turn's tool calls.
    /// Keeps tool execution collapsed (Super Rule 2) while surfacing clickable source chips under completed replies.
    static func sourcesByAnswerID(from blocks: [ChatBlock], excludingLiveTurnID: String? = nil) -> [String: [TurnWebSource]] {
        var result: [String: [TurnWebSource]] = [:]
        for block in blocks {
            guard case .turn(let turn) = block,
                  turn.id != excludingLiveTurnID,
                  let answerID = turn.answer?.answerItem?.id,
                  !turn.process.isEmpty else { continue }
            let toolItems = turn.process.flatMap(\.items)
            let sources = extract(from: toolItems)
            if !sources.isEmpty {
                result[answerID] = sources
            }
        }
        return result
    }
}

#if os(iOS)
// MARK: - Duo Side-by-Side Workspace Split (aligned with Web `SidePanel.tsx` + `WorkspaceTabs.tsx`)

/// Duo-safe side-by-side split hosting the live chat column alongside a trailing Workspace panel (Files / Git / Terminal)
/// whenever regular-width available space is ≥ 660 pt (Duo expanded landscape, Duo expanded portrait, iPad).
/// Avoids SwiftUI `.inspector` crashes inside `NavigationStack(path:)` (`SessionOverviewSheet.swift:1044`) and
/// seamlessly collapses back to single-pane presentation when folding to the cover screen.
struct ChatWorkspaceSplit<Chat: View, ChatHeader: View, Workspace: View>: View {
    @Binding var pane: SessionPane
    let availablePanes: [SessionPane]
    let canTerminal: Bool
    /// Readable width applied to single-pane chat while the side-by-side workspace panel is closed.
    var chatMaxWidth: CGFloat = .infinity
    /// Top inset applied to the floating workspace header when `ChatView` pins the column top under vertical side bars.
    var workspaceTopInset: CGFloat = 0
    @ViewBuilder var chat: () -> Chat
    @ViewBuilder var chatHeader: () -> ChatHeader
    @ViewBuilder var workspace: (SessionPane, Bool) -> Workspace

    /// Minimum width for side-by-side chat + workspace panel (Duo expanded portrait is 669 pt, landscape is 631–951 pt).
    nonisolated static var minSplitWidth: CGFloat { 620 }
    /// Clearance reserved at the top of the workspace column for the floating Liquid Glass segmented pill + close button.
    static var workspaceHeaderHeight: CGFloat { Theme.Size.tapTarget + Theme.Space.s }
    @State private var containerWidth: CGFloat = 0

    var body: some View {
        let isSplit = pane != .chat && containerWidth >= Self.minSplitWidth
        Group {
            if isSplit {
                let panelWidth = min(max(containerWidth * 0.44, 280), 440)
                HStack(spacing: Theme.Space.flush) {
                    chat()
                        .environment(\.composerNarrowColumn, true)
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .overlay(alignment: .top) { chatHeader() }
                    Rectangle()
                        .fill(Theme.cardStroke)
                        .frame(width: Theme.Size.hairline)
                        .ignoresSafeArea(edges: [.top, .bottom])
                    workspace(pane, true)
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .safeAreaPadding(.top, Self.workspaceHeaderHeight + workspaceTopInset)
                        .overlay(alignment: .top) { workspaceHeader }
                        .frame(width: panelWidth)
                        .background { Theme.pageBackground.ignoresSafeArea() }
                }
                .accessibilityIdentifier("chat-workspace-split")
            } else if pane == .chat {
                // Keep the ScrollView container full-width so dragging anywhere (including outer margins) scrolls smoothly;
                // `ChatView` applies the readable reading measure inside the transcript and footer content.
                chat()
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                workspace(pane, false)
                    .frame(maxWidth: chatMaxWidth)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .overlay(alignment: .top) { chatHeader() }
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .onGeometryChange(for: CGFloat.self, of: \.size.width) { w in
            if abs(w - containerWidth) >= 1 { containerWidth = w }
        }
    }

    private var workspaceHeader: some View {
        HStack(spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.xxs) {
                ForEach(tabPanes) { tab in
                    let active = pane == tab
                    Button {
                        Haptics.tap()
                        withAnimation(Theme.Motion.standard) { pane = tab }
                    } label: {
                        Label(tab.title, systemImage: tab.symbol)
                            .font(Theme.Font.captionStrong)
                            .lineLimit(1)
                            .padding(.horizontal, Theme.Space.m)
                            .scaledFrame(height: Theme.Size.well)
                            .foregroundStyle(active ? Color.primary : Color.secondary)
                            .background {
                                if active {
                                    Capsule().fill(Theme.Fill.chip)
                                }
                            }
                            .contentShape(.capsule)
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("workspace-tab-\(tab.rawValue)")
                }
            }
            .padding(Theme.Space.xxs)
            .surface(interactive: true, in: .capsule)
            Spacer(minLength: Theme.Space.xs)
            GlassGroup {
                DuoGlassCircleButton(
                    symbol: Theme.Icon.close,
                    label: String(localized: "Close Workspace"),
                    id: "workspace-split-close",
                    action: close
                )
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.top, workspaceTopInset + AssistantTopBar.topInset)
        .padding(.bottom, Theme.Space.xs)
        .frame(minHeight: Self.workspaceHeaderHeight + workspaceTopInset, alignment: .top)
        .background(alignment: .top) {
            DuoColumnTopFog(surfaceColor: Theme.pageBackground, solid: nil, fade: Theme.Space.l, opaqueSolid: true)
        }
        .accessibilityIdentifier("workspace-split-header")
    }

    private func close() {
        withAnimation(Theme.Motion.standard) { pane = .chat }
    }

    private var tabPanes: [SessionPane] {
        var list = availablePanes.filter { $0 == .files || $0 == .git }
        if canTerminal && !list.contains(.terminal) { list.append(.terminal) }
        return list
    }
}

// MARK: - Streamlined Agent Action Strip above Composer (deduplicated against unified top bar & side rail)

struct ChatAgentStatusBar: View {
    /// Current session key, used to resolve any backing direction to-do for 1-tap return in the main canvas.
    var sessionKey: SessionKey? = nil
    let isWorking: Bool
    /// Compact chip layout when the chat column is narrowed beside an open workspace split (P0-2 #2).
    var compactPanes: Bool = false
    /// Nil when steer toggle is unavailable; true = Steer (interrupt/deliver now), false = Queue.
    let steerMode: Bool?
    let onToggleSteer: (() -> Void)?
    @Environment(\.unifiedSidebar) private var unified
    @Environment(\.padRouter) private var padRouter

    /// Pure visibility gate: hides the entire bar (zero vertical height) when neither a backing to-do link
    /// nor an active working Steer/Queue toggle is available. Workspace panes and permission modes live in the
    /// top header / side rail / More menu and are never duplicated above the composer.
    nonisolated static func shouldShow(
        hasBackingTodo: Bool,
        isWorking: Bool,
        hasSteerToggle: Bool
    ) -> Bool {
        hasBackingTodo || (isWorking && hasSteerToggle)
    }

    private var resolvedBackingTodo: (id: String, title: String, directionID: String?)? {
        guard let sessionKey else { return nil }
        if let ctx = unified?.chatBackingTodo, ctx.key == sessionKey, !ctx.todoID.isEmpty {
            let liveTitle = TodoStore.shared.todo(id: ctx.todoID)?.title
            let title = (liveTitle?.isEmpty == false ? liveTitle! : ctx.title)
            return (ctx.todoID, title, ctx.directionID)
        }
        if let todo = TodoStore.shared.todos.first(where: {
            $0.agents.contains(where: { $0.machineID == sessionKey.machineID && $0.sessionID == sessionKey.sessionID })
        }) {
            return (todo.id, todo.title, unified?.activeDirectionID)
        }
        return nil
    }

    var body: some View {
        let backingTodo = resolvedBackingTodo
        let showsBackingTodo = backingTodo != nil && padRouter != nil
        let showsSteer = isWorking && steerMode != nil && onToggleSteer != nil
        let hasContent = Self.shouldShow(
            hasBackingTodo: showsBackingTodo,
            isWorking: isWorking,
            hasSteerToggle: steerMode != nil && onToggleSteer != nil
        )
        if hasContent {
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: compactPanes ? Theme.Space.xs : Theme.Space.s) {
                    if let backingTodo, let padRouter {
                        Button {
                            Haptics.tap()
                            padRouter.openDirectionTodo(backingTodo.id, directionID: backingTodo.directionID)
                        } label: {
                            HStack(spacing: Theme.Space.xs) {
                                ThemedIcon(Theme.Icon.todo)
                                    .font(Theme.Font.label)
                                if !compactPanes {
                                    Text(backingTodo.title)
                                        .lineLimit(1)
                                        .truncationMode(.tail)
                                        .frame(maxWidth: Theme.Size.box180, alignment: .leading)
                                    ThemedIcon(Theme.Icon.forward)
                                        .font(Theme.Font.label)
                                }
                            }
                            .font(Theme.Font.labelMedium)
                            .foregroundStyle(Theme.accent)
                            .padding(.horizontal, Theme.Space.s)
                            .padding(.vertical, Theme.Space.xxs)
                            .background(Theme.accentTint, in: Capsule())
                        }
                        .buttonStyle(.plain)
                        .fixedSize(horizontal: true, vertical: false)
                        .accessibilityLabel(String(localized: "Back to to-do \(backingTodo.title) [Direction Tree]"))
                        .accessibilityIdentifier("chat-backing-todo-chip")
                    }
                    if showsSteer, let steerMode, let onToggleSteer {
                        steerChip(steerMode: steerMode, action: onToggleSteer)
                    }
                }
                .padding(.leading, Theme.Space.m)
                .padding(.trailing, Theme.Space.xl)
                .padding(.vertical, Theme.Space.xxs)
            }
            .edgeFade()
            .accessibilityIdentifier("chat-agent-status-bar")
        }
    }

    private func steerChip(steerMode: Bool, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            HStack(spacing: Theme.Space.xxs) {
                ThemedIcon(steerMode ? Theme.Icon.sendMail : Theme.Icon.time)
                Text(steerMode ? String(localized: "Steer") : String(localized: "Queue"))
                    .lineLimit(1)
                    .fixedSize(horizontal: true, vertical: false)
            }
            .font(Theme.Font.labelStrong)
            .padding(.horizontal, Theme.Space.s)
            .padding(.vertical, Theme.Space.xxs)
            .foregroundStyle(steerMode ? Color.white : Theme.accent)
            .background(steerMode ? AnyShapeStyle(Theme.accent) : AnyShapeStyle(Theme.accentTint), in: Capsule())
        }
        .buttonStyle(.plain)
        .fixedSize(horizontal: true, vertical: false)
        .accessibilityIdentifier("status-bar-steer-toggle")
    }
}

// MARK: - In-Chat Find Sheet

struct ChatSearchSheet: View {
    let items: [Item]
    let onJump: (String) -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var query = ""
    @FocusState private var focused: Bool

    var body: some View {
        let hits = ChatSearchMatcher.search(items, query: query)
        NavigationStack {
            List {
                if query.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    Section {
                        Text(String(localized: "Search messages, tool calls, and output in this conversation."))
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                } else if hits.isEmpty {
                    Section {
                        Text(String(localized: "No matches in loaded messages."))
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                } else {
                    Section(String(localized: "\(hits.count) Matches")) {
                        ForEach(hits) { hit in
                            Button {
                                dismiss()
                                onJump(hit.itemID)
                            } label: {
                                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                    HStack(spacing: Theme.Space.xs) {
                                        Text(hit.label)
                                            .font(Theme.Font.captionStrong)
                                            .foregroundStyle(tint(hit.category))
                                        Spacer(minLength: 0)
                                    }
                                    Text(hit.snippet)
                                        .font(Theme.Font.secondary)
                                        .foregroundStyle(Color.primary)
                                        .lineLimit(3)
                                }
                                .contentShape(.rect)
                            }
                            .buttonStyle(.plain)
                            .accessibilityIdentifier("chat-search-hit")
                        }
                    }
                }
            }
            .searchable(text: $query, prompt: Text(String(localized: "Find in conversation")))
            .navigationTitle(String(localized: "Find in Chat"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { dismiss() }
            }
        }
        .presentationBackground(Theme.groupedPage)
        .accessibilityIdentifier("chat-search-sheet")
    }

    private func tint(_ category: ChatSearchHit.Category) -> Color {
        switch category {
        case .user: Theme.accent
        case .assistant: Theme.Hue.green
        case .tool: Theme.Hue.purple
        case .thinking: Theme.Hue.amber
        }
    }
}

// MARK: - Progressive Context Inspector Sheet

struct ContextInspectorSheet: View {
    let usage: ContextUsage?
    let items: [Item]
    let isCompacting: Bool
    let onCompact: (() -> Void)?
    let onJump: (String) -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var expandedItemID: String?

    var body: some View {
        let breakdown = ContextBreakdown.analyze(items)
        NavigationStack {
            List {
                if let usage {
                    Section(String(localized: "Context Window")) {
                        ContextUsageRow(usage: usage)
                        LabeledContent(String(localized: "Tokens [Context Inspector]"), value: usage.detail)
                            .font(Theme.Font.secondary)
                        if let onCompact {
                            Button {
                                dismiss()
                                onCompact()
                            } label: {
                                Label(
                                    isCompacting ? String(localized: "Compacting Context…") : String(localized: "Compact context"),
                                    systemImage: Theme.Icon.compactContext
                                )
                                .foregroundStyle(Theme.accent)
                            }
                            .disabled(isCompacting)
                            .accessibilityIdentifier("context-inspector-compact")
                        }
                    }
                } else if let onCompact {
                    Section(String(localized: "Context Window")) {
                        Button {
                            dismiss()
                            onCompact()
                        } label: {
                            Label(
                                isCompacting ? String(localized: "Compacting Context…") : String(localized: "Compact context"),
                                systemImage: Theme.Icon.compactContext
                            )
                            .foregroundStyle(Theme.accent)
                        }
                        .disabled(isCompacting)
                        .accessibilityIdentifier("context-inspector-compact")
                    }
                }
                Section {
                    if breakdown.buckets.isEmpty {
                        Text(String(localized: "No loaded transcript items yet."))
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    } else {
                        ForEach(breakdown.buckets) { bucket in
                            let share = breakdown.totalChars > 0 ? Double(bucket.estimatedChars) / Double(breakdown.totalChars) : 0
                            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                HStack {
                                    Circle().fill(bucketColor(bucket.kind)).frame(width: Theme.Size.dot, height: Theme.Size.dot)
                                    Text(bucketTitle(bucket.kind)).font(Theme.Font.secondaryStrong)
                                    Spacer()
                                    Text("\(Int((share * 100).rounded()))% · \(bucket.itemCount)")
                                        .font(Theme.Font.label.monospacedDigit())
                                        .foregroundStyle(.secondary)
                                }
                                ProgressView(value: share)
                                    .tint(bucketColor(bucket.kind))
                            }
                        }
                    }
                } header: {
                    Text(String(localized: "Loaded Transcript Estimate"))
                } footer: {
                    Text(String(localized: "Estimated from loaded messages only. Runtime system prompts and cache boundaries are not exposed by the server."))
                }

                if !breakdown.heaviest.isEmpty {
                    Section(String(localized: "Largest Loaded Entries")) {
                        ForEach(breakdown.heaviest) { entry in
                            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                HStack {
                                    Text(entry.title).font(Theme.Font.secondaryStrong).lineLimit(1)
                                    Spacer()
                                    Text("~\(TokenFormat.count(max(1, entry.estimatedChars / 4))) tok")
                                        .font(Theme.Font.label.monospacedDigit())
                                        .foregroundStyle(.secondary)
                                }
                                if expandedItemID == entry.id, !entry.preview.isEmpty {
                                    Text(entry.preview)
                                        .font(Theme.Font.code)
                                        .foregroundStyle(.secondary)
                                        .lineLimit(6)
                                    Button(String(localized: "Jump to Message")) {
                                        dismiss()
                                        onJump(entry.itemID)
                                    }
                                    .font(Theme.Font.labelStrong)
                                    .foregroundStyle(Theme.accent)
                                    .buttonStyle(.plain)
                                }
                            }
                            .contentShape(.rect)
                            .onTapGesture {
                                toggleExpanded(entry.id)
                            }
                        }
                    }
                }
            }
            .navigationTitle(String(localized: "Context Details [Context Inspector]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { dismiss() }
            }
        }
        .presentationBackground(Theme.groupedPage)
        .accessibilityIdentifier("context-inspector-sheet")
    }

    private func toggleExpanded(_ id: String) {
        withAnimation(Theme.Motion.standard) {
            expandedItemID = expandedItemID == id ? nil : id
        }
    }

    private func bucketTitle(_ kind: ContextBucket.Kind) -> String {
        switch kind {
        case .user: String(localized: "Your Messages")
        case .assistant: String(localized: "Assistant Replies")
        case .tools: String(localized: "Tools & Outputs")
        case .injected: String(localized: "Injected Context")
        }
    }

    private func bucketColor(_ kind: ContextBucket.Kind) -> Color {
        switch kind {
        case .user: Theme.accent
        case .assistant: Theme.Hue.green
        case .tools: Theme.Hue.purple
        case .injected: Theme.Hue.amber
        }
    }
}

// MARK: - Turn Web Sources Row

struct TurnSourcesRow: View {
    let sources: [TurnWebSource]
    let onOpenURL: (URL) -> Void
    @State private var showAll = false

    var body: some View {
        if !sources.isEmpty {
            let shown = showAll ? sources : Array(sources.prefix(3))
            ScrollView(.horizontal) {
                HStack(spacing: Theme.Space.xs) {
                    ForEach(shown) { source in
                        Button {
                            Haptics.tap()
                            onOpenURL(source.url)
                        } label: {
                            HStack(spacing: Theme.Space.xxs) {
                                ThemedIcon(Theme.Icon.link).font(Theme.Font.label)
                                Text(source.host).font(Theme.Font.label).lineLimit(1)
                            }
                            .foregroundStyle(.secondary)
                            .padding(.horizontal, Theme.Space.s)
                            .padding(.vertical, Theme.Space.xs)
                            .background(Theme.Fill.chip, in: .capsule)
                        }
                        .buttonStyle(.plain)
                        .accessibilityIdentifier("turn-source-chip")
                    }
                    if !showAll && sources.count > 3 {
                        Button("+\(sources.count - 3)") {
                            withAnimation(Theme.Motion.standard) { showAll = true }
                        }
                        .font(Theme.Font.labelStrong)
                        .foregroundStyle(.secondary)
                        .padding(.horizontal, Theme.Space.s)
                        .padding(.vertical, Theme.Space.xs)
                        .background(Theme.Fill.chip, in: .capsule)
                        .buttonStyle(.plain)
                    }
                }
            }
            .scrollIndicators(.hidden)
            .accessibilityIdentifier("turn-sources-row")
        }
    }
}
#endif
