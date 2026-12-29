import BeautifulUI
import PersonaWire
import SwiftUI

/// One agent: its state dot, the title and when, the latest line, then where it runs. Only Needs You is spelled out (in
/// its red, on the last line); the dot says every other state. The tab, the agent kind and the machine are plain
/// words there: a tinted tab chip, a colored state word and an outlined kind tag on one line said the state three times.
nonisolated struct SlotRow: View, Equatable {
    var session: Session
    var pendingTitle: String? = nil
    /// Muted (itself or its space): no state word, a bell-slash — it should not catch the eye.
    var muted = false
    /// Named when the list is grouped by state or machine (otherwise the section is the space).
    var space: String? = nil
    var machine: String? = nil
    /// The host it runs in (botmux…), named when the list mixes hosts (by todo, #1836).
    var host: String? = nil
    /// The section already says the state (grouped by state): no state word on the row.
    var hideState = false
    /// The state dot; off where something beside the row already shows the state in its color (SessionRow's avatar).
    var dot = true
    /// What the BeautifulUI style's row is drawn on.
    var surface: Surface = .none
    /// When it last moved, followed apart from the row (`AgentsFeed.Row.time`); nil: the session's own.
    var time: AgentTime? = nil
    /// Its place in a tab of several agents (#2320): named by its agent, the starter marked; the tab's row above says
    /// which tab, so the row does not.
    var pane: TabPanes.Role? = nil
    /// iOS and visionOS: a row ends in its time, no chevron (its actions are in its long-press menu, #1244, #2530).
    static var endsInTime: Bool {
        true
    }

    /// The Agents list's row style (#2530); nil: the row as it was (Knowledge, a machine's page).
    var rowStyle: AgentRowStyle? = nil
    /// In a regular-width sidebar (an open iPhone Duo, an iPad): style A's latest words take one line.
    var dense = false
    /// Unread folded side session(s) keeping this parent row Unread (#13524); nil leaves the row unchanged.
    var sideUnread: SideFold.UnreadSummary? = nil
    /// Hub setting `use_herdr_tab_name`: promotes the herdr tab name to main title and moves the CLI title to detail (#13899).
    var preferHerdrTabName = false
    /// Optional server-ranked Highlights reason, pin indicator, and duplicate-tag guard (#18803, #18885).
    var highlightReason: String? = nil
    var highlightPinned = false
    var hideTodoTag = false

    var primaryTab: String? { session.displayTabName(preferTab: preferHerdrTabName) }
    var rowTitle: String { pendingTitle ?? session.displayTitle(preferTab: preferHerdrTabName) }
    var titleDetail: String? { session.displayTitleDetail(preferTab: preferHerdrTabName) }

    enum Surface: Equatable {
        /// Bare: a List's row that has its own background and chevron.
        case none
        /// The Agents list's own capsule with its chevron.
        case capsule
        /// A row of a quiet space's card, set in a level under the card's title; `last` ends the card.
        case cardRow(last: Bool)
    }

    private func taskShape<L: View, T: View, D: View>() -> TaskRow<L, T, D>.Shape {
        switch surface {
        case .none: .plain
        case .capsule: .capsule
        case .cardRow(let last): .list(first: false, last: last)
        }
    }

    /// The tag under the time: where it was opened, for an agent (Persona's own conversations carry none).
    var rowSource: SessionSource? { session.assistant ? nil : session.source }

    /// The parent's own preview line, omitted when only folded side sessions are unread so the side line stands in its place (#13524).
    @MainActor var rowPreview: String? { sideUnread?.replacesPreview == true ? nil : session.listPreview(muted: muted) }

    private var indented: Bool { if case .cardRow = surface { true } else { false } }

    /// BeautifulUI's task row: the state's badge, the title over the latest line, where it runs under that; when, and
    /// Needs You as a pill, on the right.
    @MainActor
    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("SlotRow")
        #endif
        StyleAdaptiveView {
            TaskRow(TaskItem(id: session.key.sessionID, title: rowTitle,
                             subtitle: rowPreview, footnote: meta,
                             status: .pending(step: 0)),
                    shape: taskShape(), isOpen: session.leadWorkflow != nil || sideUnread != nil || session.workingRowStalledSince != nil,
                    accessory: surface == .none || Self.endsInTime ? .none : .disclosure, titleLines: 2, subtitleLines: 1) {
                // The badge's column is 24 pt: only the badge goes there (#3004); the source tag is under the time (#3043).
                slotRowStateIndicator(indented: indented)
            } trailing: {
                HStack(alignment: .top, spacing: Theme.Space.s) {
                    VStack(alignment: .trailing, spacing: Theme.Space.xs) {
                        AgentTimeText(time: time, fallback: session.updatedAt, font: Theme.Font.label)
                        if session.isBot { SessionBotMark() }
                        sourceLabel
                        if session.agentView.phase == .needsYou && !muted && !hideState && !pendingCount { BUIPill(AgentViewWords.needsYou, tone: .custom(ink: StatusPalette.needsYou.text, fill: StatusPalette.needsYou.tint)) }
                        if showsReviewWord {
                            let tone = session.stateTone(muted: muted)
                            BUIPill(session.stateLabel(muted: muted), tone: .custom(ink: tone.text, fill: tone.tint))
                        }
                        if waitingWord {
                            let tone = StatusPalette.backgroundWaiting
                            BUIPill(session.stateLabel, tone: .custom(ink: tone.text, fill: tone.tint))
                        }
                        if highlightPinned {
                            ThemedIcon(Theme.Icon.pinned).font(Theme.Font.label).foregroundStyle(Theme.accent).accessibilityLabel(String(localized: "Pinned [Personal Agent List View fb47db]"))
                        }
                        if muted {
                            ThemedIcon(Theme.Icon.muted).font(Theme.Font.label).foregroundStyle(.secondary).accessibilityLabel("Notifications muted")
                        }
                    }
                }
            } detail: {
                if let sideUnread { SideUnreadLine(parent: session.key, summary: sideUnread) }
                if !session.runningWorkflows.isEmpty { WorkflowLine(runs: session.runningWorkflows) }
                RunningChildrenCaption(session: session)
                backgroundStallHint
            }
            // The badge's column holds the state alone (#3004): the agent's mark leads the title (#6390), with
            // ultracode's mark after it while that is on (#1307; the library's row has no slot after the title).
            .titleLeading(session.assistant ? nil : {
                HStack(spacing: Theme.Space.xs) {
                    AgentMark(session)
                    if ultracodeMark { UltracodeMark().transition(.opacity) }
                }
                .animation(UltracodeMark.motion, value: ultracodeMark)
            })
            // Over the room left for it at the row's end (inside the row's inset), centered on the row's height.
        } plain: {
            if let rowStyle {
                // The Agents list's chosen style (#2530): A avatar, B two lines, C state cards.
                styled(rowStyle, dense: dense)
            } else {
                HStack(alignment: .top, spacing: Theme.Space.m) {
                    // The agent's mark before its state (#6390): what runs there, then how it is doing.
                    if dot {
                        HStack(spacing: Theme.Space.s) {
                            if !session.assistant { AgentMark(session) }
                            StatusDot(state: session.state, size: 9, waiting: session.waitsInBackground, justFinished: session.showsJustFinished(muted: muted))
                        }
                        .padding(.top, Theme.Space.xs)
                    }
                    // The words on the left, the time with its source under it on the right (#3043): the title
                    // starts at the row's edge, and the tag takes no room from it nor pushes the preview down. At the
                    // accessibility text sizes the time goes under the words (`TimeBesideOrUnder`, #1658).
                    TimeBesideOrUnder {
                        VStack(alignment: .leading, spacing: Theme.Space.xs) {
                            // Ultracode's mark right after the title's last word while it is on (#1307).
                            UltracodeMark.after(rowTitle, on: ultracodeMark)
                                .font(session.agentView.isUnseen ? Theme.Font.bodyHeavy : Theme.Font.bodyStrong)
                                .lineLimit(2)
                                .fixedSize(horizontal: false, vertical: true)
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .animation(UltracodeMark.motion, value: ultracodeMark)
                            if let last = rowPreview {
                                Text(last).font(Theme.Font.secondary).lineHeight(.secondary).foregroundStyle(.secondary).lineLimit(2)
                            }
                            if let sideUnread { SideUnreadLine(parent: session.key, summary: sideUnread) }
                            // A workflow running in the background (#2935): its name, phase and progress.
                            if !session.runningWorkflows.isEmpty { WorkflowLine(runs: session.runningWorkflows) }
                            RunningChildrenCaption(session: session)
                            backgroundStallHint
                            HStack(spacing: Theme.Space.xs) {
                                if session.isBot { SessionBotMark() }
                                if highlightPinned {
                                    ThemedIcon(Theme.Icon.pinned)
                                        .font(Theme.Font.label)
                                        .foregroundStyle(Theme.accent)
                                        .accessibilityLabel(String(localized: "Pinned [Personal Agent List View fb47db]"))
                                }
                                metaText.lineLimit(1)
                                if !hideTodoTag, let todo = session.todo {
                                    ViewThatFits(in: .horizontal) {
                                        Chip(text: todo.title, symbol: Theme.Icon.todo, look: .outline)
                                        ThemedIcon(Theme.Icon.todo)
                                            .font(Theme.Font.caption)
                                            .foregroundStyle(.secondary)
                                            .help(todo.title)
                                    }
                                }
                                if muted {
                                    ThemedIcon(Theme.Icon.muted).font(Theme.Font.label).accessibilityLabel("Notifications muted")
                                }
                            }
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .padding(.top, 1)
                        }
                    } time: {
                        VStack(alignment: .trailing, spacing: Theme.Space.xs) {
                            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
                                AgentTimeText(time: time, fallback: session.updatedAt, font: Theme.Font.label)
                            }
                            sourceLabel
                        }
                    }
                }
                .padding(.vertical, Theme.Space.xs)
            }
        }
        .opacity(muted ? 0.8 : 1) // quieter than live agents, never fainter than the idle spaces below
    }

    @MainActor @ViewBuilder var backgroundStallHint: some View {
        if let since = session.workingRowStalledSince {
            BackgroundStallLine(since: since, warning: false)
        }
    }

    /// Claude Code's ultracode is on (#1307): its mark beside the title; not on an offline row.
    var ultracodeMark: Bool { Ultracode.rowMark(session) }

    /// Where it was opened, at the start of the row's place line; not for the assistant's own conversation.
    @MainActor @ViewBuilder var sourceLabel: some View {
        if let source = rowSource { SourceLabel(source: source, link: session.externalLink) }
    }

    var pendingCount: Bool {
        false
    }

    /// Awaiting Reply spelled out (#5096), as Needs You is: a seen agent's gray dot does not say it waits on the user.
    /// Not for a muted one (it folds with the idle ones), nor where the section already says it.
    var showsReviewWord: Bool {
        !hideState && (session.awaitsYourReply(muted: muted) || session.showsJustFinished(muted: muted)
            || session.agentView.phase == .error) // an error says which: Model error, Interrupted, Usage limit…
    }
    /// Waiting in the Background spelled out (#6045): its clock alone is a small mark. Not where the section
    /// already says it waits.
    var waitingWord: Bool { session.waitsInBackground && !hideState }

    /// Persona' own row's line: "Needs You · Claude · app › tests · MacBook": the end gives way when the line is short.
    /// Something typed or quoted in its composer and not sent (#4578), as Telegram's and Signal's lists say.
    @MainActor var hasDraft: Bool { AppModel.shared.draftMarks.contains(session.key) }

    @MainActor private var metaText: Text {
        var parts: [Text] = []
        if session.agentView.phase == .needsYou && !muted && !hideState && !pendingCount {
            parts.append(Text(AgentViewWords.needsYou).fontWeight(.semibold).foregroundStyle(StatusPalette.needsYou.text))
        }
        if showsReviewWord {
            parts.append(Text(session.stateLabel(muted: muted)).fontWeight(.semibold).foregroundStyle(session.stateTone(muted: muted).text))
        }
        if waitingWord { parts.append(Text(session.stateLabel).fontWeight(.semibold).foregroundStyle(StatusPalette.backgroundWaiting.text)) }
        if hasDraft { parts.append(Text("Draft").fontWeight(.semibold).foregroundStyle(Theme.needsYou)) }
        if let highlightReason { parts.append(Text(highlightReason).fontWeight(.medium)) }
        if let titleDetail { parts.append(Text(titleDetail)) }
        parts.append(Text(pane?.name ?? session.sourceSubtitle ?? session.agentLabel))
        if pane?.launcher == true { parts.append(Text("Started It").fontWeight(.semibold)) }
        if let host { parts.append(Text(host)) }
        let slot = (pane == nil && primaryTab == nil) ? session.slotLabel : nil
        if let space, !space.isEmpty {
            parts.append(Text(slot.map { space + " › " + $0 } ?? space))
        } else if let slot {
            parts.append(Text(slot))
        }
        if let machine { parts.append(Text(machine)) }
        return parts.dropFirst().reduce(parts[0]) { $0 + Text(" · ") + $1 }
    }

    /// Awaiting Reply and Waiting in the Background (`states`), and Draft, spelled out as the rows before did.
    @MainActor private func stateParts(states: Bool) -> [Text] {
        var parts: [Text] = []
        if states && showsReviewWord {
            parts.append(Text(session.stateLabel(muted: muted)).fontWeight(.semibold).foregroundStyle(session.stateTone(muted: muted).text))
        }
        if states && waitingWord { parts.append(Text(session.stateLabel).fontWeight(.semibold).foregroundStyle(StatusPalette.backgroundWaiting.text)) }
        if hasDraft { parts.append(Text("Draft").fontWeight(.semibold).foregroundStyle(Theme.needsYou)) }
        return parts
    }

    /// Style B's words before the latest line: Awaiting Reply, Waiting in the Background, Draft; nil for none.
    @MainActor var stateWords: Text? {
        let parts = stateParts(states: true)
        guard let first = parts.first else { return nil }
        return parts.dropFirst().reduce(first) { $0 + Text(" · ") + $1 }
    }

    /// Something for the place line to say (style A leaves the line out without it).
    @MainActor var hasPlaceLine: Bool {
        return session.isBot || rowSource != nil || highlightPinned || highlightReason != nil || !placeParts.isEmpty
            || !stateParts(states: true).isEmpty || (!hideTodoTag && session.todo != nil) || muted
    }

    /// The row styles' place line (#2530): Awaiting Reply, Waiting in the Background (`states`: unless the row says its
    /// state itself) and Draft spelled out, then the tab (a pane's name, a source's subtitle: not the agent's kind, which
    /// its mark shows), the host, space › tab, the machine. Needs You is the row's own pill or word. The end gives way
    /// when the line is short.
    @MainActor func placeText(states: Bool = true) -> Text {
        var parts = stateParts(states: states)
        if let highlightReason { parts.append(Text(highlightReason).fontWeight(.medium)) }
        if let titleDetail { parts.append(Text(titleDetail)) }
        if let name = pane?.name ?? session.sourceSubtitle {
            parts.append(Text(name))
            if pane?.launcher == true { parts.append(Text("Started It").fontWeight(.semibold)) }
        }
        if let host { parts.append(Text(host)) }
        let slot = (pane == nil && primaryTab == nil) ? session.slotLabel : nil
        if let space, !space.isEmpty {
            parts.append(Text(slot.map { space + " › " + $0 } ?? space))
        } else if let slot {
            parts.append(Text(slot))
        }
        if let machine { parts.append(Text(machine)) }
        guard let first = parts.first else { return Text(verbatim: "") }
        return parts.dropFirst().reduce(first) { $0 + Text(" · ") + $1 }
    }

    /// The place line in words (style B's second line when there is nothing said yet).
    @MainActor var placeString: String { placeParts.joined(separator: " · ") }

    /// The tab, the host, space › tab and the machine, as the row styles name them.
    private var placeParts: [String] {
        var parts: [String] = []
        if let highlightReason { parts.append(highlightReason) }
        if let titleDetail { parts.append(titleDetail) }
        if let name = pane?.name ?? session.sourceSubtitle { parts.append(name) }
        if let host { parts.append(host) }
        let slot = (pane == nil && primaryTab == nil) ? session.slotLabel : nil
        if let space, !space.isEmpty {
            parts.append(slot.map { space + " › " + $0 } ?? space)
        } else if let slot {
            parts.append(slot)
        }
        if let machine { parts.append(machine) }
        return parts
    }

    /// "Claude · app › tests · MacBook": the end gives way when the line is short.
    @MainActor var meta: String {
        var parts = hasDraft ? [String(localized: "Draft")] : []
        if let highlightReason { parts.append(highlightReason) }
        if let titleDetail { parts.append(titleDetail) }
        parts.append(pane?.name ?? session.sourceSubtitle ?? session.agentLabel)
        if pane?.launcher == true { parts.append(String(localized: "Started It")) }
        if let host { parts.append(host) }
        let slot = (pane == nil && primaryTab == nil) ? session.slotLabel : nil
        if let space, !space.isEmpty {
            parts.append(slot.map { space + " › " + $0 } ?? space)
        } else if let slot {
            parts.append(slot)
        }
        if let machine { parts.append(machine) }
        if !hideTodoTag, let todo = session.todo { parts.append(String(localized: "To-do: \(todo.title)")) }
        return parts.joined(separator: " · ")
    }
}

/// A row's 「3 分钟前」, kept current every 30 s: the one view a step of a working agent draws again (`AgentTime`).
struct AgentTimeText: View {
    let time: AgentTime?
    let fallback: Date?
    let font: Font

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AgentTimeText")
        #endif
        let at = time?.updatedAt ?? fallback
        // No time: nothing, not an empty line the source label under it would sit below (#3043).
        if let at, at.isMeaningful {
            VisibleTimelineView(interval: 30) { now in
                Text(WhenText.text(of: at, now: now)).font(font).foregroundStyle(.secondary).lineLimit(1)
            }
            .fixedSize()
        }
    }
}

/// Compact List: one line per agent — state dot, title and where (the tab, or space › tab when the section is not the space),
/// when on the right (alone there, so the times line up). `CompactList`'s scale.
nonisolated struct CompactSlotRow: View, Equatable {
    var session: Session
    var pendingTitle: String? = nil
    var muted = false
    /// As SlotRow's: the section already says the state (By Status).
    var hideState = false
    var space: String? = nil
    /// As SlotRow's `host`.
    var host: String? = nil
    var time: AgentTime? = nil
    /// As SlotRow's `pane`.
    var pane: TabPanes.Role? = nil
    /// Unread folded side session(s) keeping this parent row Unread (#13524); nil leaves the row unchanged.
    var sideUnread: SideFold.UnreadSummary? = nil
    /// Hub setting `use_herdr_tab_name`: promotes the herdr tab name to main title and moves the CLI title to detail (#13899).
    var preferHerdrTabName = false
    /// Optional server-ranked Highlights reason, pin indicator, and duplicate-tag guard (#18803, #18885).
    var highlightReason: String? = nil
    var highlightPinned = false
    var hideTodoTag = false

    var rowTitle: String { pendingTitle ?? session.displayTitle(preferTab: preferHerdrTabName) }

    @MainActor
    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("CompactSlotRow")
        #endif
        let stalledSince = session.workingRowStalledSince
        Group {
            if sideUnread != nil || stalledSince != nil {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    mainLine
                    if let sideUnread { SideUnreadLine(parent: session.key, summary: sideUnread) }
                    if let stalledSince { BackgroundStallLine(since: stalledSince, warning: false) }
                }
            } else {
                mainLine
            }
        }
        .opacity(muted ? 0.8 : 1)
    }

    @MainActor
    private var mainLine: some View {
        HStack(spacing: CompactList.gap) {
            // The agent's mark before its state (#6390).
            if !session.assistant { AgentMark(session) }
            StyleAdaptiveView {
                compactSlotStateIndicator
            } plain: {
                StatusDot(state: session.state, size: Theme.Size.dot, waiting: session.waitsInBackground, justFinished: session.showsJustFinished(muted: muted))
            }
            .scaledFrame(width: CompactList.mark)
            HStack(alignment: .firstTextBaseline, spacing: CompactList.gap) {
                Text(rowTitle)
                    .font(session.agentView.isUnseen ? CompactList.titleUnread : CompactList.title)
                    .lineLimit(1)
                    .layoutPriority(1)
                if session.isBot { SessionBotMark() }
                // Claude Code's ultracode on (#1307): its mark right after the title, never cut.
                if Ultracode.rowMark(session) { UltracodeMark(font: CompactList.meta).fixedSize().transition(.opacity) }
                // The starter mark stays whole: the line's other words give way to the title.
                if pane?.launcher == true { Text("Started It").font(CompactList.metaStrong).foregroundStyle(.secondary).lineLimit(1).fixedSize() }
                if highlightPinned {
                    ThemedIcon(Theme.Icon.pinned)
                        .font(CompactList.meta)
                        .foregroundStyle(Theme.accent)
                        .accessibilityLabel(String(localized: "Pinned [Personal Agent List View fb47db]"))
                }
                if let place, !place.isEmpty {
                    // Tail: "photo-sy…" still says where; the head cut to "…to-sync › #1".
                    Text(place).font(CompactList.meta).foregroundStyle(.secondary).lineLimit(1)
                }
                if !hideTodoTag, let todo = session.todo {
                    ViewThatFits(in: .horizontal) {
                        Text(todo.title).font(CompactList.meta).foregroundStyle(Theme.accent).lineLimit(1)
                        ThemedIcon(Theme.Icon.todo).font(CompactList.meta).foregroundStyle(Theme.accent).help(todo.title)
                    }
                }
            }
            .animation(UltracodeMark.motion, value: Ultracode.rowMark(session))
            Spacer(minLength: Theme.Space.xs)
            // Awaiting Reply in words (#5096): the dot is a seen agent's gray.
            if !hideState && (session.awaitsYourReply(muted: muted) || session.showsJustFinished(muted: muted)) {
                Text(session.stateLabel(muted: muted)).font(CompactList.metaStrong).foregroundStyle(session.stateTone(muted: muted).text).lineLimit(1).fixedSize()
            }
            if muted { ThemedIcon(Theme.Icon.muted).font(CompactList.meta).foregroundStyle(.secondary).accessibilityLabel("Notifications muted") }
            AgentTimeText(time: time, fallback: session.updatedAt, font: CompactList.meta.monospacedDigit())
        }
    }

    private var pendingCount: Bool {
        false
    }

    @MainActor var place: String? {
        let primaryTab = session.displayTabName(preferTab: preferHerdrTabName)
        let titleDetail = session.displayTitleDetail(preferTab: preferHerdrTabName)
        let slot = (pane == nil && primaryTab == nil) ? session.slotLabel : nil
        let location = space.flatMap { $0.isEmpty ? nil : $0 }.map { name in slot.map { name + " › " + $0 } ?? name } ?? slot
        // The starter mark stands in for its agent's name (one line has no room for both; the web's phone strip does so).
        let name = pane.map { $0.launcher ? nil : $0.name } ?? session.sourceSubtitle
        let parts = [highlightReason, titleDetail, name, host, location].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }
}

/// Where an agent was opened (#2526): Lark Group (botmux; a tap opens its Feishu topic) or In a Tab (a terminal engine's
/// pane), each on its own tint, or Desktop App (an Orca chat, #17056) as a neutral chip. A small chip under the row's
/// time, so the title keeps its whole line (#3043).
struct SourceLabel: View {
    var source: SessionSource
    var link: URL?
    @Environment(\.openURL) var openURL

    private var look: Chip.Look {
        switch source {
        case .feishu: .tint(Theme.sourceFeishu)
        case .terminal: .tint(Theme.sourceTerminal)
        case .desktop: .neutral
        }
    }

    var body: some View {
        let chip = Chip(text: source.label, look: look, compact: true)
        if source == .feishu, let link {
            sourceLinkTrigger(link: link) { chip }
                .accessibilityLabel("Lark group. Opens this topic in Lark.")
                .accessibilityIdentifier("agents.row.source")
        } else {
            chip.accessibilityIdentifier("agents.row.source")
        }
    }
}
