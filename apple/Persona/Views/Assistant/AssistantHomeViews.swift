import BeautifulUI
#if os(iOS)
import PersonaModuleAPI
import PersonaWire
#endif
import SwiftUI

struct PendingStart: Equatable {
    var text: String
    var imageCount: Int
    /// A start that failed (#1368): drawn as the chat's failed bubble, with Resend and Delete, and no typing line.
    var failed: FailedStart.Message? = nil
    /// Which invocation owns the sending bubble; a late completion never clears a newer send's.
    var op: UUID? = nil
}

/// The first message of a new conversation while it spins up, laid out as the chat will lay it out the moment it takes
/// over: the day, the message in the chat's own bubble, then a typing line, at the bottom over the composer, in the
/// chat's margins. It used to sit at the top of the new-conversation page and jump to the bottom when the chat came in
/// (#1911). `bottom`: the space the chat leaves between its newest row and the composer.
struct FirstMessagePending: View {
    var pending: PendingStart
    var name: String
    var shell: Bool
    /// Its Resend can go now: not while another start holds the page (`AssistantStarts`).
    var resendable = true
    /// A failed one's Resend and Delete (#1368).
    var resend: () -> Void = {}
    var delete: () -> Void = {}

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.l) { // the chat's rows' spacing
            if let failed = pending.failed {
                // As the chat keeps a message that did not go: the red mark's menu sends it again or deletes it.
                DayLine(date: failed.at)
                PendingBubble(msg: PendingMessage(id: failed.op, text: failed.text, images: failed.images, state: .failed, createdAt: failed.at),
                              retry: resend, discard: delete, canRetry: resendable)
                    .chatMark("chat.outbox.failed.\(failed.op.uuidString)")
            } else {
                DayLine(date: .now)
                VStack(alignment: .trailing, spacing: Theme.Space.sm) {
                    if pending.imageCount > 0 {
                        Label("\(pending.imageCount) images", systemImage: Theme.Icon.photo).font(Theme.Font.label).foregroundStyle(.secondary)
                    }
                    HStack {
                        Spacer(minLength: 48)
                        UserBubbleBody(quotes: [], text: pending.text)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .trailing)
                .chatMark("chat.outbox.sending.start")
                TypingIndicator(text: String(localized: "Sending…"))
            }
        }
        .padding(.horizontal, Theme.Space.l) // the chat's list margins
        .frame(maxWidth: ChatView.readableWidth)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .bottom)
    }
}

/// A new conversation outside the compact shell and a phone's split (the iPad, the Mac, Apple Vision Pro):
/// shares `NewConversationHome` with `ShellHome` while preserving non-`padCard` effort/model controls on platforms
/// that use the legacy chip strip.
struct AssistantHome: View {
    @Environment(AppModel.self) private var model
    var pending: PendingStart?
    var error: String?
    /// Clear context (#5100): the same composer, an empty middle. Not the centered new-chat page.
    var cleared = false
    @Binding var launcher: String?
    /// The model picked under `launcher` (#11472): the iPad's model menu sets it; the Mac's launcher chip leaves it nil.
    @Binding var launcherModel: String?
    @Binding var mode: String
    @Binding var effort: String
    var onTokenUsage: (() -> Void)? = nil
    var resend: () -> Void = {}
    var delete: () -> Void = {}
    /// The composer's phone icon opens the conversation for a call (docs/assistant/voice.md 6.14).
    var call: StarterCall? = nil
    var send: (String, [ImagePayload]) -> Void
    @State private var starterModels = AssistantStarterModels()

    private var starting: Bool { model.assistantStarts.busy(model.api?.group ?? "") }

    private var starterMachine: MachineRef { model.hubRef(model.assistantConfig?.machineID ?? model.hubMachineID) }
    private var starterManager: String? { model.api(starterMachine.group)?.currentAssistantSettings().managerID }
    private var effortSource: String {
        AssistantStarterModels.source(starterMachine, launcher: launcher, model: launcherModel, fallback: model.starterLauncherSetting,
                                      manager: starterManager, revision: model.assistantLauncherRequestRevision)
    }

    private func sendChecked(_ text: String, _ images: [ImagePayload]) {
        if !ChatComposerKind.padCard { effort = starterModels.retained(effort, source: effortSource) }
        send(text, images)
    }

    var body: some View {
        let openingLineVisible = StarterOpeningLine.shows(starting: starting, pending: pending != nil, call: call, voice: model.voice)
        NewConversationHome(
            layout: .assistant,
            pending: pending,
            error: error,
            cleared: cleared,
            launcher: $launcher,
            launcherModel: $launcherModel,
            mode: $mode,
            effort: $effort,
            onTokenUsage: onTokenUsage,
            resend: resend,
            delete: delete,
            call: call,
            send: send,
            welcomeSend: sendChecked,
            showsOpeningLine: openingLineVisible,
            useFallbackComposer: !ChatComposerKind.padCard
        ) { blocked, gate in
            #if !os(iOS)
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: Theme.Space.s) {
                    // The BeautifulUI style picks the launcher in the prompt bar's model menu.
                    if StyleSpec.current.components != .beautiful { StarterModelChip(launcher: $launcher) }
                    NewSessionModePicker(mode: $mode, effort: $effort, modes: SessionModes.assistantModes,
                                         efforts: starterModels.options(for: effortSource))
                }
                .padding(.horizontal, Theme.Space.xs)
            }
            StarterComposerDeck.fallback(disabled: blocked, launcher: $launcher, gate: gate,
                                         offersClear: cleared && pending == nil, send: sendChecked)
            #else
            EmptyView()
            #endif
        }
        .task(id: effortSource) {
            guard !ChatComposerKind.padCard else { return }
            if await starterModels.load(starterMachine, launcher: launcher, model: launcherModel, fallback: model.starterLauncherSetting,
                                        manager: starterManager, revision: model.assistantLauncherRequestRevision) {
                effort = starterModels.retained(effort, source: effortSource)
            }
        }
        .onChange(of: launcher) { old, new in if old != new { effort = "" } }
    }
}

/// What a new conversation opens on, in both layouts (2026-11-02 the user wanted it back in the shell, which had shown
/// only the composer): a greeting, what Persona can reach, one-tap things to ask.
struct AssistantWelcome: View {
    @Environment(AppModel.self) private var model
    var send: (String, [ImagePayload]) -> Void
    /// Opens local help for a readiness example question that is `local` (never sent to the model).
    var openHelp: ((String) -> Void)? = nil
    /// Opens Resources scrolled to the Token Usage section (#21802), pushed by value on the host stack.
    var onTokenUsage: (() -> Void)? = nil
    /// The cards' rows at most (the shell: two, the page ends at their bottom, with no third row peeking out under the
    /// fade over Needs You, #5648); every suggestion when nil.
    var cardRows: Int? = nil
    /// The token calendar's days (#9506) and its page.
    @State private var usage = TokenUsageModel()
    @State private var showUsage = false
    #if DEBUG
    @State private var openedTokenUsageForShot = false
    #endif
    @Environment(\.horizontalSizeClass) private var sizeClass

    /// A thing to ask: sent as `prompt`, or (`local`) opening help on this device; `needs`: the phone data it reads.
    struct Suggestion {
        var symbol: String
        var title: String
        var prompt: String
        var local: String? = nil
        var needs: [String] = []
    }

    /// The hub's example questions when it has readiness (in `setup` only the two that open help here), else this
    /// app's own (an older hub).
    private var suggestions: [Suggestion] {
        guard let list = model.readiness.current?.suggestions, !list.isEmpty else {
            return Self.builtIn.map { Suggestion(symbol: $0.symbol, title: $0.title, prompt: $0.prompt) }
        }
        return list.map { s in
            Suggestion(symbol: Self.symbol(s.id), title: s.title, prompt: s.prompt ?? s.title,
                       local: s.local == true ? s.id : nil, needs: s.needs ?? [])
        }
    }

    private static func symbol(_ id: String) -> String {
        switch id {
        case "what_can_you_do": Theme.Icon.help
        case "how_to_connect_model": Theme.Icon.model
        case "largest_folders": Theme.Icon.folder
        case "today": Theme.Icon.pluginCalendar
        case "connect_mail": Theme.Icon.mailAccounts
        default: Theme.Icon.ai
        }
    }

    /// Before a question that reads phone data goes out: which permission the system is about to ask for.
    private func ask(_ s: Suggestion) {
        Haptics.tap()
        if let local = s.local {
            openHelp?(ReadinessRoute.helpTopics.contains(local) ? local : "what_can_you_do")
            return
        }
        if s.needs.contains(where: { $0.hasPrefix("phone_calendar") }) {
            model.toast = Toast(String(localized: "Next, your iPhone will ask you to let Persona read your calendar"))
        } else if !s.needs.isEmpty {
            model.toast = Toast(String(localized: "Next, your iPhone will ask whether Persona may read this data"))
        }
        send(s.prompt, [])
    }

    private static let builtIn: [(symbol: String, title: String, prompt: String)] = [
        ("calendar", String(localized: "Today's Schedule"), String(localized: "Check my schedule for today: look at both my iPhone calendar and Lark calendar, merge them, and list everything by time.")),
        (Theme.Icon.mailAccounts, String(localized: "Emails to Handle"), String(localized: "Which recent emails in my inbox need me to act or reply? Just the important ones.")),
        (Theme.Icon.machines, String(localized: "What My Computers Are Doing"), String(localized: "What are the agents on my computers doing right now? Which are waiting on me, and which finished but I haven't looked at yet?")),
        (Theme.Icon.feishuChats, String(localized: "Lark Messages"), String(localized: "Summarize the important messages I got on Lark today and which ones need a reply from me.")),
        (Theme.Icon.meeting, String(localized: "Meeting Prep"), String(localized: "Look at my remaining meetings today, pick the most important one, and help me prepare: agenda, related docs, last meeting's notes, and open to-dos.")),
        ("heart.text.square", String(localized: "This Week's Health"), String(localized: "Using the health data on my iPhone, summarize my steps, sleep, and workouts this week.")),
    ]

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xl) {
            header
            // An offline manager takes nothing: no things to ask, which would send.
            if model.assistantManagerOffline == nil { things }
        }
        .coordinateSpace(.named(WelcomeFold.space))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("assistant-welcome")
        // Read when the page shows and when the app comes back to the front: no timer (the home stays still).
        .tabActiveTask(id: sizeClass == .regular) {
            await usage.loadDays(sizeClass == .regular ? TokenUsageModel.yearDays : TokenUsageModel.phoneDays)
        }
        .navigationDestination(isPresented: $showUsage) { MachinesView(initialSection: .tokens) }
        #if DEBUG
        .onAppear {
            if !openedTokenUsageForShot, UserDefaults.standard.bool(forKey: "openTokenUsage") {
                openedTokenUsageForShot = true
                if let onTokenUsage { onTokenUsage() } else { showUsage = true }
            }
        } // screenshots
        #endif
    }

    @ViewBuilder private var things: some View {
        StyleAdaptiveView {
            // BeautifulUI's list card: one row per thing to ask, its mark, what it is and how it is put.
            BUIListSection(String(localized: "Things to Ask")) {
                ForEach(suggestions, id: \.title) { s in
                    Button {
                        ask(s)
                    } label: {
                        BUIListRow(s.title, detail: s.local == nil ? s.prompt : nil, accessory: .disclosure, detailLines: 1) {
                            IconTile(s.symbol, tint: Theme.accent)
                        }
                    }
                    .buttonStyle(.plain)
                    .modifier(WelcomeFold.Mark(first: s.title == suggestions.first?.title))
                }
            }
        } plain: {
            if let cardRows {
                // The shell's few cards are all made, wherever they are (#4073): a lazy grid never makes the ones below the
                // page, and at the largest text sizes the greeting already fills it, so the fold was never measured and
                // Needs You took every row it had over the composer.
                Grid(horizontalSpacing: 12, verticalSpacing: 12) {
                    let shown = Array(suggestions.prefix(cardRows * 2))
                    let rows = stride(from: 0, to: shown.count, by: 2).map { Array(shown[$0..<min($0 + 2, shown.count)]) }
                    ForEach(rows, id: \.[0].title) { row in
                        GridRow {
                            ForEach(row, id: \.title) { card($0) }
                        }
                    }
                }
            } else {
                LazyVGrid(columns: [GridItem(.flexible(), spacing: 12), GridItem(.flexible(), spacing: 12)], spacing: 12) {
                    ForEach(suggestions, id: \.title) { card($0) }
                }
            }
        }
    }

    private func card(_ s: Suggestion) -> some View {
        Button {
            ask(s)
        } label: {
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                ThemedIcon(s.symbol)
                    .font(Theme.Font.title)
                    .foregroundStyle(Theme.accent)
                Text(s.title).font(Theme.Font.heading).foregroundStyle(Color.primary)
            }
            .scaledFrame(maxWidth: .infinity, minHeight: Theme.Size.box72, alignment: .topLeading)
            .card(padding: 14)
        }
        .buttonStyle(.plain)
        // Two cards a row, and the first two rows kept clear of Needs You: the fold is where the tallest of the first
        // four ends (#5648: English and Japanese titles run to two lines, and the second row was half under the fade
        // when the fold was the first row's end).
        .modifier(WelcomeFold.Mark(first: suggestions.prefix(WelcomeFold.cards).contains { $0.title == s.title }))
    }

    private var header: some View {
        VStack(alignment: .leading, spacing: Theme.Space.l) {
            Text(greeting).font(Theme.Font.display).padding(.top, Theme.Space.xl)
            Text(model.assistantMain == nil
                 ? String(localized: "This is your main chat: I'll remember what we talk about here. I can see your computers, iPhone, email, Lark, and organized projects, and I can keep an eye on things and remind you when it's time.")
                 : String(localized: "Start a new side chat. I can see your computers, iPhone, email, Lark, and organized projects, and I can keep an eye on things and remind you when it's time."))
                .font(Theme.Font.secondary).lineHeight(.secondary)
                .foregroundStyle(.secondary)
            // Tokens a day (#9506), where the computers' chips were: labels that did nothing (the connection is in the
            // title). Only once the hub has history with usage in it: an older hub, or one with no computers, shows none.
            if usage.hasUsage, let days = usage.days {
                TokenCalendarCard(days: days) {
                    if let onTokenUsage { onTokenUsage() } else { showUsage = true }
                }
            }
        }
    }

    private var greeting: String {
        switch Calendar.current.component(.hour, from: .now) {
        case 5..<11: String(localized: "Good morning")
        case 11..<13: String(localized: "Good afternoon [Assistant View fceb19]")
        case 13..<18: String(localized: "Good afternoon [Assistant View 552594]")
        default: String(localized: "Good evening")
        }
    }
}

/// Where the welcome's things to ask that must stay in view end (the cards' first two rows, the list's first row), from the
/// welcome's top (so scrolling does not move it): the shell keeps what needs the user over the composer below it (`ShellHome`).
struct WelcomeFold: PreferenceKey {
    static let space = "assistant-welcome"
    /// The cards kept in view: two rows of two.
    static let cards = 4
    static let defaultValue: CGFloat = 0
    static func reduce(value: inout CGFloat, nextValue: () -> CGFloat) { value = max(value, nextValue()) }

    /// On every thing to ask; the ones kept in view say where they end.
    struct Mark: ViewModifier {
        var first: Bool

        func body(content: Content) -> some View {
            content.background {
                GeometryReader { g in
                    Color.clear.preference(key: WelcomeFold.self, value: first ? g.frame(in: .named(WelcomeFold.space)).maxY : 0)
                }
            }
        }
    }
}

struct TypingIndicator: View {
    var text: String
    var compact = false
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var phase = 0.0

    var body: some View {
        if compact { compactStatus } else { StyleAdaptiveView { shimmer } plain: { dots } }
    }

    /// The BeautifulUI style: its thinking header while it works, the sparkle and the words with the shimmer across them.
    private var shimmer: some View {
        HStack(spacing: Theme.Space.sm) {
            BUIIcon(.sparkle, size: 13)
                .foregroundStyle(Theme.ai)
            Text(text)
                .font(Theme.Font.secondary)
                .buiShimmer()
        }
        .accessibilityElement(children: .combine)
    }

    private var dots: some View {
        HStack(spacing: Theme.Space.m) {
            dotRow(phase: phase, ink: Theme.accent)
            Text(text).font(Theme.Font.secondary).foregroundStyle(.secondary).contentTransition(.opacity)
        }
        .onAppear {
            guard !reduceMotion else { return }
            withAnimation(.linear(duration: 1.2).repeatForever(autoreverses: false)) { phase = .pi * 2 }
        }
    }

    private var compactStatus: some View {
        HStack(spacing: Theme.Space.sm) {
            if !reduceMotion {
                ProgressView()
                    .controlSize(.mini)
                    .tint(.secondary)
                    .accessibilityHidden(true)
            }
            Text(text).lineLimit(1)
        }
        .font(Theme.Font.caption)
        .foregroundStyle(.secondary)
        .accessibilityElement(children: .combine)
    }

    private func dotRow(phase: Double?, ink: Color) -> some View {
        HStack(spacing: Theme.Space.xs) {
            ForEach(0..<3) { i in
                Circle()
                    .fill(ink)
                    .scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                    .opacity(phase.map { 0.35 + 0.65 * max(0, sin($0 + Double(i) * 0.9)) } ?? 1)
            }
        }
    }
}

/// Tool activity in the assistant: one quiet line ("Tools 4 · Run 3 · Read 1"), expandable to the steps.
struct AssistantToolsRow: View {
    var steps: [ToolStep]
    @State private var open = false
    @State private var unfold = Unfolding()
    @Environment(\.chatPin) private var pin
    /// The line stays where it is in the chat while its steps open under it, folded ones fetched a moment later (#3757).
    private var pinKey: String { "tools-" + (steps.first?.id ?? "") }

    private func toggle() {
        toggleInPlace(pin, pinKey, animation: Theme.Motion.standard, unfold: $unfold, closing: open) { open.toggle() }
    }

    private var calls: [ToolCall] { steps.compactMap { if case .call(let c) = $0 { c } else { nil } } }

    var body: some View {
        let calls = calls
        let count = steps.reduce(0) { $0 + $1.tools } // a fold counts the calls it stands for
        let running = calls.last.map(\.isRunning) ?? false
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            StyleAdaptiveView {
                // BeautifulUI's chip run, as in an agent's chat: one chip per kind of tool (a spinner while one runs).
                Button(action: toggle) {
                    ToolChipGroup(ToolRunSummary.chips(calls), isOpen: open, isRunning: running)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel("\(count) tool calls: \(sources(calls))")
            } plain: {
                Button(action: toggle) {
                    HStack(spacing: Theme.Space.sm) {
                        if running {
                            ProgressView().controlSize(.mini)
                            if let last = calls.last {
                                Text("\(ToolPresentation.verb(last)) \(ToolPresentation.subject(last))").lineLimit(1)
                            }
                        } else {
                            ThemedIcon(Theme.Icon.unknownTool)
                            Text("Tools \(count)")
                            Text(sources(calls)).foregroundStyle(.tertiary).lineLimit(1)
                        }
                        Spacer(minLength: 0)
                        DisclosureChevron(open: open).font(Theme.Font.labelStrong)
                    }
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.vertical, Theme.Space.s)
                    .background(Theme.Fill.well, in: .capsule)
                }
                .buttonStyle(.plain)
            }
            if open {
                ForEach(steps) { step in
                    switch step {
                    case .call(let c): ToolCallRow(call: c, autoExpand: false)
                    case .folded(let f): FoldedWorkRow(fold: f)
                    case .planResult: EmptyView()
                    case .thought: EmptyView()
                    }
                }
                .unfolding(unfold)
            }
        }
        .chatPinned(pinKey)
    }

    /// Which kinds of data were touched, in plain words.
    private func sources(_ calls: [ToolCall]) -> String {
        var seen: [String] = []
        for c in calls {
            let n = ToolPresentation.baseName(c.name)
            let label: String
            if n.hasPrefix("phone_") { label = "iPhone" }
            else if n.hasPrefix("mail_") { label = String(localized: "Mail [Assistant View 3d708e]") }
            else if n == "Bash" { label = (c.input["command"]?.string ?? "").contains("ssh ") ? String(localized: "Computers") : String(localized: "Commands [Assistant View 928f87]") }
            else if n == "Skill" { label = c.input["skill"]?.string ?? String(localized: "Skill") }
            else if n.hasPrefix("Web") { label = String(localized: "Web Pages") }
            else { label = ToolPresentation.verb(c.name) }
            if !seen.contains(label) { seen.append(label) }
        }
        return seen.prefix(4).joined(separator: String(localized: "、", comment: "Separator between list items"))
    }
}
