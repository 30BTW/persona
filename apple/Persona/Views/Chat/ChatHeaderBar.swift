import PersonaKit
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit
#endif

/// Flat header presentation subviews, subtitle builders, and layout metrics extracted from `ChatView.swift`.
/// All Core UI Governance slot-bound containers, visibility/ordering sources, and control declarations remain in `ChatView.swift`.
#if os(iOS)
/// Second-line metadata inside the unified Agent capsule: status dot + concise state · location/branch ·
/// optional model (omitted when the composer already shows it) · pure context percentage (`89%`).
struct ChatDevCapsuleSubtitle: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let session: Session
    let hasHost: Bool
    let preferHerdrTabName: Bool
    let gitBranch: String?
    let stateWords: (Date) -> String
    let subtitleParts: ([String]) -> [String]

    var body: some View {
        let context = ContextUsage(session)
        let composerShowsModel = session.canSend && SessionModesMenu.title(session, setsModes: false) != nil
        let modelFallback: String? = composerShowsModel ? nil : SessionModes.modelName(session.shownModel)
        let branch = gitBranch?.trimmingCharacters(in: .whitespacesAndNewlines)
        VisibleTimelineView(interval: 30) { now in
            let words = stateWords(now)
            let tabShown = hasHost || !model.siblings(of: key).isEmpty
            let machine = model.namedMachine(session.machineRef)?.title ?? session.machineID
            let rest = session.chatSubtitleParts(machine: machine, tabShown: tabShown, preferTab: preferHerdrTabName)
            let fullParts = subtitleParts(rest.full) + (branch.map { $0.isEmpty ? [] : [$0] } ?? [])
            let shortParts = subtitleParts(rest.short) + (branch.map { $0.isEmpty ? [] : [$0] } ?? [])
            let fullText = ConversationTopBarSubtitle.agent(
                stateWords: words,
                quietState: ChatView.quiet(session.state),
                locationParts: fullParts,
                contextPercent: context?.percentLabel,
                modelName: modelFallback
            )
            let shortText = ConversationTopBarSubtitle.agent(
                stateWords: words,
                quietState: ChatView.quiet(session.state),
                locationParts: shortParts,
                contextPercent: context?.percentLabel,
                modelName: modelFallback
            )
            let toneColor: Color = if session.state == .working || session.state == .needsYou || session.state == .unread {
                session.stateTone.text
            } else if context?.warns == true {
                Theme.cautionText
            } else {
                Color.secondary
            }
            HStack(spacing: Theme.Space.xs) {
                StatusDot(state: session.state, size: Theme.Size.dotS, waiting: session.waitsInBackground)
                FirstFitting {
                    Text(fullText)
                        .font(Theme.Font.caption)
                        .monospacedDigit()
                        .foregroundStyle(toneColor)
                        .lineLimit(1)
                    Text(shortText)
                        .font(Theme.Font.caption)
                        .monospacedDigit()
                        .foregroundStyle(toneColor)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
                .firstFittingText(fullText)
            }
        }
    }
}

/// Flat title/subtitle stack for the unified Agent capsule top bar so `agentCapsuleTitleLabel` avoids type erasure.
struct ChatAgentCapsuleTitleLabel<Connection: Equatable, Badge: View, Subtitle: View>: View {
    let shownTitle: String
    let chevron: Bool
    let connection: Connection
    @ViewBuilder var badge: () -> Badge
    @ViewBuilder var subtitle: () -> Subtitle

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            HStack(spacing: Theme.Space.xs) {
                Text(shownTitle)
                    .font(Theme.Font.bodyStrong)
                    .foregroundStyle(Color.primary)
                    .lineLimit(1)
                    .truncationMode(.tail)
                    .fixedSize(horizontal: false, vertical: true)
                badge()
                if chevron {
                    ThemedIcon(Theme.Icon.expand)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                }
            }
            ZStack(alignment: .leading) {
                subtitle()
            }
            .animation(Theme.Motion.standard, value: connection)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .contentShape(.rect)
        .titleSaysLink()
    }
}

/// Flat wrapper for `TurnSourcesRow` so completed-turn sources do not require `AnyView` boxing.
struct ChatTurnSourcesStrip: View {
    let sources: [TurnWebSource]
    let openURL: (URL) -> Void

    var body: some View {
        if !sources.isEmpty {
            TurnSourcesRow(sources: sources, onOpenURL: openURL)
                .padding(.top, Theme.Space.xs)
        }
    }
}
#endif

/// Isolates `SideSessionsPresentation` onto a flat child view boundary instead of wrapping headers in `AnyView`.
struct ChatSideSessionsHost<Content: View>: View {
    let parent: SessionKey
    let on: Bool
    let ui: SideSessionsUI
    @ViewBuilder var content: () -> Content

    var body: some View {
        content()
            .modifier(SideSessionsPresentation(parent: parent, on: on, ui: ui))
    }
}

extension ChatView {
    /// Where a long code block's title bar stays while the block scrolls under the header (`ReplyCodeBlock`, #25186): under
    /// the Agents header as it is folded now, read where the bar is drawn; under the others' room, which does not fold.
    var codeBarTop: CodeBarTop {
        if backgroundActivity { return .room(0) }
        return style == .dev && !sideBars ? .header : .room(headerRoom)
    }

    /// The custom header's full height (Agents; the assistant's floating bar): the other panes sit below it, the chat
    /// list scrolls under it.
    var headerRoom: CGFloat {
        #if os(iOS)
        if compactFloatingActive {
            return CompactFloatingChromeMetrics.topScrollRoom + (style == .assistant ? topExtra : 0)
        }
        #endif
        // Asked of the whole header, then less what of it stands beside the status bar (`ChatChrome.lift`).
        let lift = style == .dev && !sideBars ? chrome.lift : 0
        return Self.effectiveHeaderRoom(
            style: style,
            backgroundActivity: backgroundActivity,
            sideBars: sideBars,
            // Read only where it counts (side bars): the header's room is read across the page, and reading the field's
            // focus there made focusing it redraw the whole page.
            composerTyping: sideBars && composerTyping,
            sideHeaderHeight: sideHeaderHeight,
            sideTopInset: sideHeaderTopInset,
            chromeHeight: chrome.height + lift,
            assistantRoom: AssistantTopBar.room(railEdge),
            topExtra: topExtra
        ) - lift
    }

    /// Pure clearance calculation for transcript top margins and banners, ensuring the first message always begins
    /// cleanly below the entire header (including `SiblingTabs` / `GoalBar` rows) even before the first layout pass.
    nonisolated static func effectiveHeaderRoom(
        style: ChatStyle,
        backgroundActivity: Bool,
        sideBars: Bool,
        composerTyping: Bool,
        sideHeaderHeight: CGFloat,
        sideTopInset: CGFloat,
        chromeHeight: CGFloat,
        assistantRoom: CGFloat,
        topExtra: CGFloat
    ) -> CGFloat {
        if backgroundActivity { return 0 }
        guard case .dev = style else { return assistantRoom + topExtra }
        if sideBars {
            if composerTyping { return max(sideHeaderHeight, Theme.Space.m) }
            return max(sideHeaderHeight, sideTopInset + AssistantTopBar.height)
        }
        return max(chromeHeight, AssistantTopBar.height)
    }

    /// A hosted header's sign of a loop / background tasks: the count by a neutral gear, or the loop arrows. As the open
    /// header's pill (`ActivityChips`), it says how many, not the state: the title's line says that once (#3719).
    var activityMark: some View {
        let bg = session?.background?.count ?? 0
        return HStack(spacing: Theme.Space.xxs) {
            ThemedIcon(bg > 0 ? ActivityChips.backgroundSymbol : ActivityChips.loopSymbol)
                .font(Theme.Font.labelHeavy)
            if bg > 0 { Text("\(bg)").font(Theme.Font.labelHeavy.monospacedDigit()) }
        }
        .foregroundStyle(bg > 0 ? Color.secondary : Theme.loop)
        .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.wellM)
        .contentShape(.rect)
    }

    #if os(iOS)
    func devCapsuleSubtitle(_ s: Session) -> some View {
        ChatDevCapsuleSubtitle(
            key: key,
            session: s,
            hasHost: host != nil,
            preferHerdrTabName: preferHerdrTabName,
            gitBranch: git?.branch,
            stateWords: { now in stateWords(s, now: now) },
            subtitleParts: { rest in subtitleParts(s, rest) }
        )
    }

    func sideHeaderCapsule() -> some View {
        let isCompact = horizontalSizeClass == .compact || pane != .chat
        let inlineActions = usesExpandedSideHeaderCapsuleOnly
        let standaloneSidebar = showsStandaloneSidebarButton
        return ConversationCapsuleTopBar(compact: isCompact) {
            agentCapsuleSidebarButton()
        } leading: {
            agentCapsuleLeading(includeBack: inlineActions && !standaloneSidebar, compact: isCompact)
        } center: {
            agentCapsuleCenter()
        } trailing: {
            agentCapsuleTrailing(isCompact: isCompact, includePinned: inlineActions)
        }
    }
    #endif

    /// A custom title: tapping it toggles the developer info card (instead of the system scroll-to-top).
    /// While the hub is out of reach the subtitle turns into a spinner and Connecting… (Telegram keeps the name and
    /// swaps the "online" line the same way); a tap then explains the link instead of opening the session info.
    var titleButton: some View { titleMenu(sessionTitleControl) }

    @ViewBuilder func titleMenu<Content: View>(_ control: Content) -> some View {
        #if os(iOS)
        if style == .dev, let session {
            control.contextMenu {
                AgentActionMenuReader(session: session, currentPane: pane, hosted: host != nil, showsSpace: openSpace != nil,
                                      sides: sides, usesHeaderPlacements: true, handlers: agentMenuHandlers)
            }
        } else { control }
        #else
        control
        #endif
    }

    /// Agents: the title's second line — the state (and for how long it has worked this turn), then where it runs.
    /// The state's words take its color; the place stays secondary. The tab's name is left out when the strip below
    /// shows the space's tabs (the selected one is this agent's; 2026-11-01 user request: it said it twice). Short of
    /// room the machine goes; the place always stays (cut short if it must), so the line keeps one shape whatever the state.
    func devSubtitle(_ s: Session) -> some View {
        VisibleTimelineView(interval: 30) { now in
            let words = stateWords(s, now: now)
            // Hosted (one agent's page, #3255) the line is status · machine · project: the tab's name would crowd the machine out.
            let tabShown = host != nil || !model.siblings(of: key).isEmpty
            let machine = model.namedMachine(s.machineRef)?.title ?? s.machineID
            let rest = s.chatSubtitleParts(machine: machine, tabShown: tabShown, preferTab: preferHerdrTabName)
            HStack(spacing: Theme.Space.xs) {
                StatusDot(state: s.state, size: Theme.Size.dotS, waiting: s.waitsInBackground)
                // Not ViewThatFits: that measured both lines again at every width of a window resize (#1337).
                FirstFitting {
                    subtitleLine(s, words, rest.full)
                    subtitleLine(s, words, rest.short) // truncates when it must
                }
                .firstFittingText(subtitleText(s, words, rest.full))
            }
        }
    }

    /// Quiet states (Seen, Not running) say nothing in words (2026-10-31 user request): the dot carries them, the line is where
    /// it runs. Needs You / Working N min / Unread still lead the line.
    func subtitleLine(_ s: Session, _ words: String, _ rest: [String]) -> some View {
        let parts = subtitleParts(s, rest)
        if Self.quiet(s.state) {
            return Text(parts.isEmpty ? words : parts.joined(separator: " · ")).foregroundStyle(.secondary).lineLimit(1)
        }
        let tail = parts.map { " · " + $0 }.joined()
        return (Text(words).fontWeight(.semibold)
            .foregroundStyle(s.state == .idle || s.state == .offline || s.state == .unknown ? Color.secondary : s.stateTone.text)
            + Text(tail).foregroundStyle(.secondary))
            .lineLimit(1) // FirstFitting picks by the ideal (one-line) width; the last one truncates
    }

    func subtitleParts(_ s: Session, _ rest: [String]) -> [String] {
        ([s.sourceSubtitle].compactMap { $0 } + rest).filter { !$0.isEmpty }
    }

    /// What `subtitleLine` says, as one string.
    func subtitleText(_ s: Session, _ words: String, _ rest: [String]) -> String {
        let parts = subtitleParts(s, rest)
        if Self.quiet(s.state) { return parts.isEmpty ? words : parts.joined(separator: " · ") }
        return ([words] + parts).joined(separator: " · ")
    }

    static func quiet(_ state: AgentState) -> Bool { state == .idle || state == .offline || state == .unknown }

    /// "Working 22 min" while a turn runs (minutes: the work line in the chat has the seconds), else the state's name.
    func stateWords(_ s: Session, now: Date) -> String {
        // Its turn ended and a workflow / background work keeps it going (#2935): 「工作中（后台）」, not the turn's time;
        // or all it runs only waits (#6045): 「后台等待中」.
        if s.isBackgroundWorking || s.waitsInBackground { return s.stateLabel }
        guard s.state == .working, status.isActive, case .turn(let t)? = store.blocks.last, let start = t.startedAt else { return s.state.label }
        let m = Int(now.timeIntervalSince(start)) / 60
        if m < 1 { return s.state.label }
        return s.state.label + " " + (m < 60 ? String(localized: "\(m) min [Chat View a38788]") : String(localized: "\(m / 60) hr \(m % 60) min"))
    }

    var completedTurnSources: [String: [TurnWebSource]] {
        TurnSourcesExtractor.sourcesByAnswerID(from: store.blocks, excludingLiveTurnID: liveTurnID)
    }

    #if os(iOS)
    func turnSourcesStrip(_ answerID: String) -> some View {
        ChatTurnSourcesStrip(sources: completedTurnSources[answerID] ?? []) { url in
            link = LinkTarget(url: url)
        }
    }
    #endif

    /// The slim bar's words: what the session is, as the open header, the web and Android name it (#3631). Where it runs
    /// is a tap away, on the open header's second line and in Session Info; the pane's name only off the chat.
    var shownTitle: String {
        style == .dev ? model.pendingAgentTitle(key) ?? title : title
    }

    var compactTitle: String {
        pane == .chat ? shownTitle : shownTitle + " · " + pane.title
    }

    /// Back: out of files / Git to the chat first, then off the page.
    /// The widest the conversation gets in standard measure on iPad: lines longer than this are hard to read.
    static let readableWidth: CGFloat = 760
    /// Expanded reading measure for unfolded iPhone Duo so collapsed-sidebar landscape uses available width cleanly.
    static let duoReadableWidth: CGFloat = 880

    /// Wide Width (1024 pt) only applies on regular non-phone screens (iPad); iPhone Duo's regular width stays below
    /// `duoReadableWidth` (880 pt), so showing the toggle on phone would be a no-op.
    nonisolated static func showsWideWidthToggle(isRegular: Bool, isPhone: Bool) -> Bool {
        isRegular && !isPhone
    }
    /// Opt-in wide reading measure on unfolded Duo / iPad (matches Web `VisualizationCard.WIDE_MAX`).
    static let wideReadableWidth: CGFloat = 1024
    /// Default direct-row gap. The phone reading layout overrides it for both drawing and measurement.
    nonisolated static let rowSpacing: CGFloat = Theme.Space.m
    /// The list's margin at its newest end (its top: the list is upside down): scrolled to the end, the newest message
    /// stands clearly off the footer, so the end reads as the end (#2016). It scrolls with the rows; a little way up
    /// they reach the footer as before.
    static let endRoom: CGFloat = Theme.Space.xl
    /// From the newest row's bottom to the footer's first row at the end: the rows' spacing (#1108) and `endRoom`; the
    /// end marker takes no room and the footer adds none. The first message of a new conversation is laid out with it
    /// before the chat takes over (`FirstMessagePending`, #1911).
    static let newestGap: CGFloat = newestGap(for: .off)
    static func newestGap(for layout: ChatLayout) -> CGFloat { layout.rowSpacing + endRoom }
    /// From the top of Persona's footer to its composer at the default text size: the capsule row's 8 pt margin, a 28 pt
    /// capsule and the footer's 12 pt (`AssistantActionBar`). Larger text makes the row taller, and the list then ends a
    /// little above the composer, where `FooterFog` is already solid.
    static let underDock: CGFloat = Theme.Space.xxl + Theme.Space.l
    /// The last of it, between the capsules and the composer: solid page in the fog, so nothing shows faintly there.
    static let underDockSolid: CGFloat = Theme.Space.m

    /// List overlap for a nonfloating footer (#3696). In Persona's chats, behind the capsule row over the
    /// composer, so the chat fades out behind the capsules instead of ending in a band of page above them; the newest end
    /// has that much more room, so at rest nothing is behind them. Returns 0 whenever `QuestionDock` or an expanded
    /// action-bar tray is showing (#22140), or where the footer starts with the composer itself (Agents chats, a
    /// subagent's transcript, a voice call), so neither the transcript bottom nor `↓` is occluded by a card.
    static func underFooterHeight(isAssistant: Bool, backgroundActivity: Bool, viewing: Bool,
                                  inVoiceCall: Bool, dockShowing: Bool, trayOpen: Bool) -> CGFloat {
        guard isAssistant, !backgroundActivity, !viewing, !inVoiceCall, !dockShowing, !trayOpen else { return 0 }
        return Self.underDock
    }
}
