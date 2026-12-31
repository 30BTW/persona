import PersonaKit
import PersonaModuleAPI
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit
#endif

#if DEBUG
@MainActor enum ChatFooterDebugHooks {
    static var onMainFooterBody: ((SessionKey) -> Void)?
}
#endif

/// Flat child `struct View` hierarchy for the `ChatView` footer stack.
/// Separating each footer branch and slot into small concrete `View` structs keeps SwiftUI's Debug stack frames
/// shallow (`MainPagesStackTests`) without boxing branches in `AnyView`, while deferring active-footer evaluation
/// until after read-only/hidden early returns (`backgroundActivity`, `viewedAgent`, `viewingHistory`, `unlisted`,
/// `isArchivedAgent`) so those paths never observe active-footer state (P5).
struct ChatFooterStack<ActiveFooter: View>: View {
    let backgroundActivity: Bool
    let viewedAgent: () -> Subagent?
    let viewingHistory: () -> Bool
    let session: () -> Session?
    let floatsComposer: Bool
    let leaveSubagent: () -> Void
    let returnToCurrentHistory: () -> Void
    let activeFooter: (Session?) -> ActiveFooter

    var body: some View {
        if backgroundActivity {
            EmptyView()
        } else if let a = viewedAgent() {
            SubagentFooter(agent: a) { leaveSubagent() }
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Space.s)
        } else if viewingHistory() {
            HistoryReadOnlyComposer { returnToCurrentHistory() }
        } else {
            let currentSession = session()
            if currentSession?.unlisted == true {
                ChatFooterMissingReasonView(
                    reason: String(localized: "This session is view-only"),
                    floatsComposer: floatsComposer
                )
            } else if currentSession?.isArchivedAgent == true {
                if let currentSession {
                    ArchivedAgentNotice(session: currentSession)
                        .padding(.horizontal, Theme.Space.m)
                        .padding(.bottom, Theme.Space.s)
                }
            } else {
                activeFooter(currentSession)
            }
        }
    }
}

struct ChatActiveFooterStack<SourceReason: View>: View {
    let session: Session?
    let isRegularWidth: Bool
    let key: SessionKey
    let style: ChatStyle
    let pane: SessionPane
    let status: SessionStatus
    let viewing: Subagent?
    let usesShellComposer: Bool
    let layout: ChatLayout
    let floatsComposer: Bool
    let composerTyping: Bool
    let duoLandscapeBottomClearance: CGFloat?
    let footerRoom: FooterRoom
    let cardSources: CardSources
    let dock: QuestionDockState
    let itemManager: String?
    let computerActivity: ComputerActivity?
    let cardsDocked: Bool
    let pendingCards: [PendingCards.Card]
    let dockCards: [DockCard]
    let nextNeedsYouSession: Session?
    let pendingStrip: [PendingMessage]
    let footerPlan: ChatPlan?
    let showsFooterModeBar: Bool
    let canAutoResumeStopped: Bool
    let store: ChatStore
    let missingSessionReason: String?
    let composer: () -> Composer
    @Binding var mentionOpen: Bool
    @Binding var offeredNext: SessionKey?
    let planOpen: Binding<Bool>
    #if os(iOS)
    let takeoverCoordinator: CodexTakeoverCoordinator
    #endif
    let findCardSources: () -> Void
    let openNext: (Session) -> Void
    let requestMode: (String) -> Void
    let openTerminal: () -> Void
    let resumeHere: (() -> Void)?
    let adoptSession: (Session) -> Void
    let dismissPendingRecap: () -> Void
    @ViewBuilder let sourceReason: (Session, String) -> SourceReason

    var body: some View {
        // No room of its own above: the list's margin at its newest end is the room over its first row (`newestGap`).
        #if os(iOS)
        if isRegularWidth {
            VStack(spacing: 0) {
                ChatDuoStatusBarView(
                    key: key,
                    style: style,
                    pane: pane,
                    status: status,
                    session: session
                )
                mainFooterView
            }
        } else {
            mainFooterView
        }
        #else
        mainFooterView
        #endif
    }

    private var mainFooterView: some View {
        #if os(iOS)
        ChatMainFooterView(
            key: key,
            style: style,
            status: status,
            session: session,
            viewing: viewing,
            usesShellComposer: usesShellComposer,
            layout: layout,
            floatsComposer: floatsComposer,
            composerTyping: composerTyping,
            duoLandscapeBottomClearance: duoLandscapeBottomClearance,
            footerRoom: footerRoom,
            cardSources: cardSources,
            dock: dock,
            itemManager: itemManager,
            computerActivity: computerActivity,
            cardsDocked: cardsDocked,
            pendingCards: pendingCards,
            dockCards: dockCards,
            nextNeedsYouSession: nextNeedsYouSession,
            pendingStrip: pendingStrip,
            footerPlan: footerPlan,
            showsFooterModeBar: showsFooterModeBar,
            canAutoResumeStopped: canAutoResumeStopped,
            store: store,
            missingSessionReason: missingSessionReason,
            composer: composer,
            mentionOpen: $mentionOpen,
            offeredNext: $offeredNext,
            planOpen: planOpen,
            takeoverCoordinator: takeoverCoordinator,
            findCardSources: findCardSources,
            openNext: openNext,
            requestMode: requestMode,
            openTerminal: openTerminal,
            resumeHere: resumeHere,
            adoptSession: adoptSession,
            dismissPendingRecap: dismissPendingRecap,
            sourceReason: sourceReason
        )
        #else
        ChatMainFooterView(
            key: key,
            style: style,
            status: status,
            session: session,
            viewing: viewing,
            usesShellComposer: usesShellComposer,
            layout: layout,
            floatsComposer: floatsComposer,
            composerTyping: composerTyping,
            duoLandscapeBottomClearance: duoLandscapeBottomClearance,
            footerRoom: footerRoom,
            cardSources: cardSources,
            dock: dock,
            itemManager: itemManager,
            computerActivity: computerActivity,
            cardsDocked: cardsDocked,
            pendingCards: pendingCards,
            dockCards: dockCards,
            nextNeedsYouSession: nextNeedsYouSession,
            pendingStrip: pendingStrip,
            footerPlan: footerPlan,
            showsFooterModeBar: showsFooterModeBar,
            canAutoResumeStopped: canAutoResumeStopped,
            store: store,
            missingSessionReason: missingSessionReason,
            composer: composer,
            mentionOpen: $mentionOpen,
            offeredNext: $offeredNext,
            planOpen: planOpen,
            findCardSources: findCardSources,
            openNext: openNext,
            requestMode: requestMode,
            openTerminal: openTerminal,
            resumeHere: resumeHere,
            adoptSession: adoptSession,
            dismissPendingRecap: dismissPendingRecap,
            sourceReason: sourceReason
        )
        #endif
    }
}

#if os(iOS)
/// Renders only non-duplicated interactive controls (backing direction to-do link and active working Steer/Queue
/// toggle); hides completely (`EmptyView`) when neither applies.
private struct ChatDuoStatusBarView: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let style: ChatStyle
    let pane: SessionPane
    let status: SessionStatus
    let session: Session?

    var body: some View {
        // On Assistant chats, the Steer/Queue toggle is merged directly into `AssistantActionBar`'s single horizontal
        // row so status controls never stack into two rows above the composer.
        if style == .dev {
            let steerPref: Bool? = session.flatMap { s in
                guard s.steersQueue else { return nil }
                return model.followUpPreference(for: s) ?? false
            }
            ChatAgentStatusBar(
                sessionKey: key,
                isWorking: status.isActive,
                compactPanes: pane != .chat,
                steerMode: steerPref,
                onToggleSteer: steerPref == nil ? nil : {
                    guard let current = steerPref else { return }
                    Haptics.tap()
                    Task { await model.setInterjectBackground(!current) }
                }
            )
        }
    }
}
#endif

private struct ChatFooterMissingReasonView: View {
    let reason: String
    let floatsComposer: Bool

    var body: some View {
        Text(reason).font(Theme.Font.caption).foregroundStyle(.secondary)
            .background(floatsComposer ? Theme.pageBackground : .clear)
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

private struct ChatMainFooterView<SourceReason: View>: View {
    let key: SessionKey
    let style: ChatStyle
    let status: SessionStatus
    let session: Session?
    let viewing: Subagent?
    let usesShellComposer: Bool
    let layout: ChatLayout
    let floatsComposer: Bool
    let composerTyping: Bool
    let duoLandscapeBottomClearance: CGFloat?
    let footerRoom: FooterRoom
    let cardSources: CardSources
    let dock: QuestionDockState
    let itemManager: String?
    let computerActivity: ComputerActivity?
    let cardsDocked: Bool
    let pendingCards: [PendingCards.Card]
    let dockCards: [DockCard]
    let nextNeedsYouSession: Session?
    let pendingStrip: [PendingMessage]
    let footerPlan: ChatPlan?
    let showsFooterModeBar: Bool
    let canAutoResumeStopped: Bool
    let store: ChatStore
    let missingSessionReason: String?
    let composer: () -> Composer
    @Binding var mentionOpen: Bool
    @Binding var offeredNext: SessionKey?
    let planOpen: Binding<Bool>
    #if os(iOS)
    let takeoverCoordinator: CodexTakeoverCoordinator
    #endif
    let findCardSources: () -> Void
    let openNext: (Session) -> Void
    let requestMode: (String) -> Void
    let openTerminal: () -> Void
    let resumeHere: (() -> Void)?
    let adoptSession: (Session) -> Void
    let dismissPendingRecap: () -> Void
    @ViewBuilder let sourceReason: (Session, String) -> SourceReason

    var body: some View {
        #if DEBUG
        let _ = ChatFooterDebugHooks.onMainFooterBody?(key)
        #endif
        #if os(iOS)
        ChatMainFooterContentView(
            key: key,
            style: style,
            status: status,
            session: session,
            viewing: viewing,
            usesShellComposer: usesShellComposer,
            layout: layout,
            floatsComposer: floatsComposer,
            composerTyping: composerTyping,
            footerRoom: footerRoom,
            cardSources: cardSources,
            dock: dock,
            itemManager: itemManager,
            computerActivity: computerActivity,
            cardsDocked: cardsDocked,
            pendingCards: pendingCards,
            dockCards: dockCards,
            nextNeedsYouSession: nextNeedsYouSession,
            pendingStrip: pendingStrip,
            footerPlan: footerPlan,
            showsFooterModeBar: showsFooterModeBar,
            canAutoResumeStopped: canAutoResumeStopped,
            store: store,
            missingSessionReason: missingSessionReason,
            composer: composer,
            mentionOpen: $mentionOpen,
            planOpen: planOpen,
            takeoverCoordinator: takeoverCoordinator,
            findCardSources: findCardSources,
            openNext: openNext,
            requestMode: requestMode,
            openTerminal: openTerminal,
            resumeHere: resumeHere,
            adoptSession: adoptSession,
            sourceReason: sourceReason
        )
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, layout.reading ? Theme.PhoneChats.inset : Theme.Space.m)
        .padding(.bottom, DuoExpandedBottomLayout.chatFooterBottomPadding(
            duoLandscapeClearance: duoLandscapeBottomClearance,
            composerTyping: composerTyping && !layout.reading
        ))
        .modifier(ChatMainFooterObserversModifier(
            key: key,
            status: status,
            offeredNext: $offeredNext,
            dismissPendingRecap: dismissPendingRecap
        ))
        #else
        ChatMainFooterContentView(
            key: key,
            style: style,
            status: status,
            session: session,
            viewing: viewing,
            usesShellComposer: usesShellComposer,
            layout: layout,
            floatsComposer: floatsComposer,
            composerTyping: composerTyping,
            footerRoom: footerRoom,
            cardSources: cardSources,
            dock: dock,
            itemManager: itemManager,
            computerActivity: computerActivity,
            cardsDocked: cardsDocked,
            pendingCards: pendingCards,
            dockCards: dockCards,
            nextNeedsYouSession: nextNeedsYouSession,
            pendingStrip: pendingStrip,
            footerPlan: footerPlan,
            showsFooterModeBar: showsFooterModeBar,
            canAutoResumeStopped: canAutoResumeStopped,
            store: store,
            missingSessionReason: missingSessionReason,
            composer: composer,
            mentionOpen: $mentionOpen,
            planOpen: planOpen,
            findCardSources: findCardSources,
            openNext: openNext,
            requestMode: requestMode,
            openTerminal: openTerminal,
            resumeHere: resumeHere,
            adoptSession: adoptSession,
            sourceReason: sourceReason
        )
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, layout.reading ? Theme.PhoneChats.inset : Theme.Space.m)
        .padding(.bottom, DuoExpandedBottomLayout.chatFooterBottomPadding(
            duoLandscapeClearance: duoLandscapeBottomClearance,
            composerTyping: composerTyping && !layout.reading
        ))
        .modifier(ChatMainFooterObserversModifier(
            key: key,
            status: status,
            offeredNext: $offeredNext,
            dismissPendingRecap: dismissPendingRecap
        ))
        #endif
    }
}

private struct ChatMainFooterObserversModifier: ViewModifier {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let status: SessionStatus
    @Binding var offeredNext: SessionKey?
    let dismissPendingRecap: () -> Void

    func body(content: Content) -> some View {
        let interactionIDs = model.interactions(for: key).map(\.id)
        content
            .animation(Theme.Motion.standard, value: status)
            .animation(Theme.Motion.standard, value: interactionIDs)
            // The last card answered: offer the next conversation that needs you; a new card takes the entry back (#4348).
            // Key and ids are one observed value: on an in-place chat switch the ids flip for a different conversation,
            // and SwiftUI does not order this against onChange(of: key), so a cross-key change is ignored here on purpose.
            .onChange(of: NextNeedsYouTrigger(key: key, ids: interactionIDs)) { old, new in
                guard new.key == old.key else { return } // a different chat shown in place: onChange(of: key) clears it
                if new.ids.isEmpty, !old.ids.isEmpty {
                    offeredNext = NextNeedsYou.next(after: key, in: model.sessionsNow,
                                                    muted: { model.isMuted($0) || model.isQuiet($0) })
                } else if !new.ids.isEmpty {
                    offeredNext = nil
                }
            }
            .background {
                DraftEmptyWatcher(key: key) { empty in
                    if !empty { dismissPendingRecap() } // typing closes it
                }
            }
    }
}

private struct ChatMainFooterContentView<SourceReason: View>: View {
    let key: SessionKey
    let style: ChatStyle
    let status: SessionStatus
    let session: Session?
    let viewing: Subagent?
    let usesShellComposer: Bool
    let layout: ChatLayout
    let floatsComposer: Bool
    let composerTyping: Bool
    let footerRoom: FooterRoom
    let cardSources: CardSources
    let dock: QuestionDockState
    let itemManager: String?
    let computerActivity: ComputerActivity?
    let cardsDocked: Bool
    let pendingCards: [PendingCards.Card]
    let dockCards: [DockCard]
    let nextNeedsYouSession: Session?
    let pendingStrip: [PendingMessage]
    let footerPlan: ChatPlan?
    let showsFooterModeBar: Bool
    let canAutoResumeStopped: Bool
    let store: ChatStore
    let missingSessionReason: String?
    let composer: () -> Composer
    @Binding var mentionOpen: Bool
    let planOpen: Binding<Bool>
    #if os(iOS)
    let takeoverCoordinator: CodexTakeoverCoordinator
    #endif
    let findCardSources: () -> Void
    let openNext: (Session) -> Void
    let requestMode: (String) -> Void
    let openTerminal: () -> Void
    let resumeHere: (() -> Void)?
    let adoptSession: (Session) -> Void
    @ViewBuilder let sourceReason: (Session, String) -> SourceReason

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            // Kept outside the spaced inner stack so an empty action bar (0 non-zero chips or hidden while typing)
            // contributes strictly 0 pt height and zero extra gap above the composer.
            if style == .assistant, viewing == nil {
                ChatAssistantTaskFooterView(
                    key: key,
                    status: status,
                    session: session,
                    usesShellComposer: usesShellComposer,
                    layout: layout,
                    composerTyping: composerTyping,
                    mentionOpen: mentionOpen,
                    footerRoom: footerRoom,
                    cardSources: cardSources,
                    dock: dock,
                    dockCards: dockCards,
                    itemManager: itemManager,
                    computerActivity: computerActivity,
                    store: store,
                    findCardSources: findCardSources
                )
            }
            #if os(iOS)
            ChatMainFooterInnerStack(
                key: key,
                style: style,
                session: session,
                viewing: viewing,
                usesShellComposer: usesShellComposer,
                layout: layout,
                floatsComposer: floatsComposer,
                composerTyping: composerTyping,
                footerRoom: footerRoom,
                cardSources: cardSources,
                computerActivity: computerActivity,
                cardsDocked: cardsDocked,
                pendingCards: pendingCards,
                nextNeedsYouSession: nextNeedsYouSession,
                pendingStrip: pendingStrip,
                footerPlan: footerPlan,
                showsFooterModeBar: showsFooterModeBar,
                canAutoResumeStopped: canAutoResumeStopped,
                store: store,
                missingSessionReason: missingSessionReason,
                composer: composer,
                mentionOpen: $mentionOpen,
                planOpen: planOpen,
                takeoverCoordinator: takeoverCoordinator,
                findCardSources: findCardSources,
                openNext: openNext,
                requestMode: requestMode,
                openTerminal: openTerminal,
                resumeHere: resumeHere,
                adoptSession: adoptSession,
                sourceReason: sourceReason
            )
            #else
            ChatMainFooterInnerStack(
                key: key,
                style: style,
                session: session,
                viewing: viewing,
                usesShellComposer: usesShellComposer,
                layout: layout,
                floatsComposer: floatsComposer,
                composerTyping: composerTyping,
                footerRoom: footerRoom,
                cardSources: cardSources,
                computerActivity: computerActivity,
                cardsDocked: cardsDocked,
                pendingCards: pendingCards,
                nextNeedsYouSession: nextNeedsYouSession,
                pendingStrip: pendingStrip,
                footerPlan: footerPlan,
                showsFooterModeBar: showsFooterModeBar,
                canAutoResumeStopped: canAutoResumeStopped,
                store: store,
                missingSessionReason: missingSessionReason,
                composer: composer,
                mentionOpen: $mentionOpen,
                planOpen: planOpen,
                findCardSources: findCardSources,
                openNext: openNext,
                requestMode: requestMode,
                openTerminal: openTerminal,
                resumeHere: resumeHere,
                adoptSession: adoptSession,
                sourceReason: sourceReason
            )
            #endif
        }
    }
}

private struct ChatMainFooterInnerStack<SourceReason: View>: View {
    let key: SessionKey
    let style: ChatStyle
    let session: Session?
    let viewing: Subagent?
    let usesShellComposer: Bool
    let layout: ChatLayout
    let floatsComposer: Bool
    let composerTyping: Bool
    let footerRoom: FooterRoom
    let cardSources: CardSources
    let computerActivity: ComputerActivity?
    let cardsDocked: Bool
    let pendingCards: [PendingCards.Card]
    let nextNeedsYouSession: Session?
    let pendingStrip: [PendingMessage]
    let footerPlan: ChatPlan?
    let showsFooterModeBar: Bool
    let canAutoResumeStopped: Bool
    let store: ChatStore
    let missingSessionReason: String?
    let composer: () -> Composer
    @Binding var mentionOpen: Bool
    let planOpen: Binding<Bool>
    #if os(iOS)
    let takeoverCoordinator: CodexTakeoverCoordinator
    #endif
    let findCardSources: () -> Void
    let openNext: (Session) -> Void
    let requestMode: (String) -> Void
    let openTerminal: () -> Void
    let resumeHere: (() -> Void)?
    let adoptSession: (Session) -> Void
    @ViewBuilder let sourceReason: (Session, String) -> SourceReason

    var body: some View {
        let autoResumeStopped = session?.isStopped == true && canAutoResumeStopped
        VStack(alignment: .leading, spacing: composerTyping ? Theme.Space.xs : Theme.Space.s) {
            ChatFooterCardsSectionView(
                key: key,
                style: style,
                viewing: viewing,
                computerActivity: computerActivity,
                cardsDocked: cardsDocked,
                pendingCards: pendingCards,
                mentionOpen: mentionOpen,
                footerRoom: footerRoom,
                cardSources: cardSources,
                store: store,
                nextNeedsYouSession: nextNeedsYouSession,
                findCardSources: findCardSources,
                openNext: openNext
            )
            ChatFooterControlsSectionView(
                key: key,
                style: style,
                session: session,
                viewing: viewing,
                usesShellComposer: usesShellComposer,
                pendingStrip: pendingStrip,
                footerPlan: footerPlan,
                showsFooterModeBar: showsFooterModeBar,
                planOpen: planOpen,
                requestMode: requestMode
            )
            #if os(iOS)
            ChatFooterStatusBannerView(
                session: session,
                autoResumeStopped: autoResumeStopped,
                missingSessionReason: missingSessionReason,
                floatsComposer: floatsComposer,
                takeoverCoordinator: takeoverCoordinator,
                openTerminal: openTerminal,
                resumeHere: resumeHere,
                adoptSession: adoptSession,
                sourceReason: sourceReason
            )
            #else
            ChatFooterStatusBannerView(
                session: session,
                autoResumeStopped: autoResumeStopped,
                missingSessionReason: missingSessionReason,
                floatsComposer: floatsComposer,
                openTerminal: openTerminal,
                resumeHere: resumeHere,
                adoptSession: adoptSession,
                sourceReason: sourceReason
            )
            #endif
            ChatFooterComposerSectionView(
                key: key,
                canShowComposer: session?.isStopped != true || autoResumeStopped,
                autoResumeStopped: autoResumeStopped,
                stalledSince: viewing == nil ? session?.backgroundCommandStallSince : nil,
                floatsComposer: floatsComposer,
                usesShellComposer: usesShellComposer,
                layout: layout,
                viewing: viewing,
                inSpace: session?.inSpace == true,
                footerRoom: footerRoom,
                mentionOpen: $mentionOpen,
                composer: composer
            )
        }
    }
}

private struct ChatFooterCardsSectionView: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let style: ChatStyle
    let viewing: Subagent?
    let computerActivity: ComputerActivity?
    let cardsDocked: Bool
    let pendingCards: [PendingCards.Card]
    let mentionOpen: Bool
    let footerRoom: FooterRoom
    let cardSources: CardSources
    let store: ChatStore
    let nextNeedsYouSession: Session?
    let findCardSources: () -> Void
    let openNext: (Session) -> Void

    var body: some View {
        // An agent operating a Mac (its own Cua Driver): with its running work, over the box (#1343).
        if style == .dev, viewing == nil, ModuleViews.any(.chatFooter, .init(from: key, activity: computerActivity)) {
            ModuleViews(place: .chatFooter, context: .init(from: key, activity: computerActivity))
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        if !cardsDocked, !pendingCards.isEmpty, !mentionOpen {
            ChatFooterPendingCardsView(
                pendingCards: pendingCards,
                footerRoom: footerRoom,
                cardSources: cardSources,
                store: store,
                findCardSources: findCardSources
            )
        }
        // The latest question the assistant answered here (#544), until put away; Session Info lists them all.
        if let answered = model.delegated(for: key).last {
            DelegatedCard(answer: answered)
        }
        // The last card was answered: one low-key entry to the next conversation that needs you (#4348).
        if let next = nextNeedsYouSession {
            NextNeedsYouStrip(title: next.assistant ? (next.title.isEmpty ? model.assistantShownName : next.title) : next.displayTitle(preferTab: model.prefersHerdrTabName(for: next))) {
                openNext(next)
            }
        }
    }
}

private struct ChatFooterControlsSectionView: View {
    let key: SessionKey
    let style: ChatStyle
    let session: Session?
    let viewing: Subagent?
    let usesShellComposer: Bool
    let pendingStrip: [PendingMessage]
    let footerPlan: ChatPlan?
    let showsFooterModeBar: Bool
    let planOpen: Binding<Bool>
    let requestMode: (String) -> Void

    var body: some View {
        let assistantTopSlot = style == .assistant && viewing == nil && usesShellComposer && session?.isStopped != true
        if !assistantTopSlot {
            let queued = session?.queued ?? []
            if !queued.isEmpty || !pendingStrip.isEmpty, style == .dev || session?.assistant == true {
                ChatFooterQueueStripView(
                    key: key,
                    session: session,
                    queued: queued,
                    sending: pendingStrip,
                    viewing: viewing
                )
            }
        }
        // The newest plan while its line is out of view (#5602): which step of how many; tap, the whole plan.
        // Folded while a card asks something (#2970): it sat over the card's buttons.
        if let plan = footerPlan {
            PlanPill(plan: plan) { planOpen.wrappedValue = true }
        }
        // The assistant takes modes on Codex too (the node maps them to Codex's sandbox / approvals); a Codex thread
        // on its app-server takes its effort alone (setsEffortOnly).
        // In the shell the modes are in the composer's model menu (ShellComposerBar, #1091).
        if showsFooterModeBar {
            SessionModeBar(key: key, session: session, pick: requestMode)
                .padding(.leading, Theme.Space.xs)
        }
    }
}

private struct ChatFooterStatusBannerView<SourceReason: View>: View {
    let session: Session?
    let autoResumeStopped: Bool
    let missingSessionReason: String?
    let floatsComposer: Bool
    #if os(iOS)
    let takeoverCoordinator: CodexTakeoverCoordinator
    #endif
    let openTerminal: () -> Void
    let resumeHere: (() -> Void)?
    let adoptSession: (Session) -> Void
    @ViewBuilder let sourceReason: (Session, String) -> SourceReason

    var body: some View {
        if let s = session, s.isStopped, !autoResumeStopped {
            #if os(iOS)
            ChatFooterStoppedBarView(
                session: s,
                takeoverCoordinator: takeoverCoordinator,
                openTerminal: openTerminal,
                resumeHere: resumeHere,
                adoptSession: adoptSession
            )
            #else
            ChatFooterStoppedBarView(
                session: s,
                openTerminal: openTerminal,
                resumeHere: resumeHere,
                adoptSession: adoptSession
            )
            #endif
        } else if session?.isTerminalOnly == true {
            // No reader for its conversation here: the terminal is the view, one tap instead of title › ⋯ › Terminal (#6170).
            TerminalOnlyBar(openTerminal: openTerminal)
        } else if let s = session, !s.canSend, !autoResumeStopped, let reason = s.sourceSubtitle {
            sourceReason(s, reason)
        } else if session == nil, let reason = missingSessionReason {
            // Opened outside the current manager's filtered list and the hub could not supply the row (#8748).
            ChatFooterMissingReasonView(reason: reason, floatsComposer: floatsComposer)
        }
    }
}

private struct ChatFooterComposerSectionView: View {
    let key: SessionKey
    let canShowComposer: Bool
    let autoResumeStopped: Bool
    let stalledSince: Date?
    let floatsComposer: Bool
    let usesShellComposer: Bool
    let layout: ChatLayout
    let viewing: Subagent?
    let inSpace: Bool
    let footerRoom: FooterRoom
    @Binding var mentionOpen: Bool
    let composer: () -> Composer

    var body: some View {
        if canShowComposer { // a stopped Agent that cannot auto-resume takes no messages (#4754)
            if autoResumeStopped {
                StoppedAgentResumeStatusNote(key: key)
            }
            if let stalledSince {
                BackgroundStallLine(since: stalledSince)
                    .background(floatsComposer ? Theme.pageBackground : .clear)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            ChatFooterComposerView(
                usesShellComposer: usesShellComposer,
                layout: layout,
                viewing: viewing,
                inSpace: inSpace,
                footerRoom: footerRoom,
                mentionOpen: $mentionOpen,
                composer: composer
            )
        }
    }
}

/// Above the assistant's composer (docs/assistant/unified-entry.md): what the conversation's tasks ask, the @ list while
/// a mention is typed, the action bar (#3393), and the route chip.
private struct ChatAssistantTaskFooterView: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let status: SessionStatus
    let session: Session?
    let usesShellComposer: Bool
    let layout: ChatLayout
    let composerTyping: Bool
    let mentionOpen: Bool
    let footerRoom: FooterRoom
    let cardSources: CardSources
    let dock: QuestionDockState
    let dockCards: [DockCard]
    let itemManager: String?
    let computerActivity: ComputerActivity?
    let store: ChatStore
    let findCardSources: () -> Void

    var body: some View {
        let conversation = key.sessionID
        let tasks = TasksStore.shared
        // What waits for the owner, one card at a time behind To Decide (#12831): the conversation's own cards and its tasks'.
        if !mentionOpen {
            QuestionDock(own: dockCards, conversation: conversation, key: key, itemManager: itemManager, room: footerRoom, state: dock, inCall: model.voice?.isLive(on: key) ?? false)
                .environment(\.cardSources, cardSources)
                .background {
                    if !dockCards.isEmpty {
                        ChatCardSourcesTaskView(
                            store: store,
                            cardIDs: dockCards.map(\.id),
                            findCardSources: findCardSources
                        )
                    }
                }
                .transition(.opacity)
        }
        // The shell's composer has its @ list right over it and the tasks lead it (`ComposerMentionMenu`); a composer with no
        // list of its own (visionOS's) keeps this one, the same compact list.
        if !usesShellComposer {
            DraftReader(key: key) { typed in
                if let range = TaskMentionList.mention(in: typed) {
                    TaskMentionList(conversation: conversation, key: key, itemManager: itemManager, query: String(typed[range].dropFirst())) { todo in
                        withAnimation(Theme.Motion.state) {
                            var draft = model.drafts[key] ?? ""
                            draft.removeSubrange(range)
                            model.drafts[key] = draft
                            tasks.routes[conversation] = todo.id
                        }
                    }
                }
            }
        }
        // Out of the way of a voice call (docs/assistant/voice.md 6.2「During call」), back when it ends.
        HiddenDuringCall(key: key) {
            // Needs You (always visible), In Progress and neutral Wrap Up in one row (#3393, #16165); Finished opens
            // from the tray header instead of staying persistent on the collapsed bar.
            if !NativeTemplateStore.shared.plainMainChat || layout.reading {
                // It steps aside with the cards while the @ list is open: above the keyboard they do not fit together.
                if !mentionOpen {
                    let assistantSteer: Bool? = if status.isActive, let s = session, s.steersQueue {
                        model.followUpPreference(for: s) ?? false
                    } else {
                        nil
                    }
                    AssistantActionBar(
                        conversation: conversation,
                        key: key,
                        itemManager: itemManager,
                        computer: computerActivity,
                        dock: dock,
                        dockOwn: dockCards,
                        steerMode: assistantSteer,
                        onToggleSteer: assistantSteer == nil ? nil : {
                            guard let current = assistantSteer else { return }
                            Haptics.tap()
                            Task { await model.setInterjectBackground(!current) }
                        },
                        composerTyping: composerTyping
                    )
                    .transition(.opacity)
                }
                // When using `ShellComposerBar`, task routing lives in `ComposerTopSlot` fused to the composer's top edge.
                if !usesShellComposer { RouteChip(conversation: conversation) }
            }
        }
    }
}

/// Leaf task observer that isolates `store.items` tracking to active card-source resolution so streaming item
/// mutations do not invalidate `ChatFooter`, `ChatFooterStack`, `ChatMainFooterView`, or sibling chrome (P5).
private struct ChatCardSourcesTaskView: View {
    let store: ChatStore
    let cardIDs: [String]
    let findCardSources: () -> Void

    var body: some View {
        Color.clear
            .task(id: CardSourceInputs(cards: cardIDs, count: store.items.count, last: store.items.last?.id)) {
                findCardSources()
            }
    }
}

private struct ChatFooterPendingCardsView: View {
    let pendingCards: [PendingCards.Card]
    let footerRoom: FooterRoom
    let cardSources: CardSources
    let store: ChatStore
    let findCardSources: () -> Void

    var body: some View {
        PendingCards(cards: pendingCards, room: footerRoom)
            .environment(\.cardSources, cardSources)
            .background {
                ChatCardSourcesTaskView(
                    store: store,
                    cardIDs: pendingCards.map(\.id),
                    findCardSources: findCardSources
                )
            }
    }
}

private struct ChatFooterStoppedBarView: View {
    let session: Session
    #if os(iOS)
    let takeoverCoordinator: CodexTakeoverCoordinator
    #endif
    let openTerminal: () -> Void
    let resumeHere: (() -> Void)?
    let adoptSession: (Session) -> Void

    var body: some View {
        #if os(iOS)
        StoppedAgentBar(session: session, coordinator: takeoverCoordinator, openTerminal: openTerminal, resume: resumeHere) { adopted in
            adoptSession(adopted)
        } // Resume here opens the terminal page and resumes there (#5521)
        #else
        StoppedAgentBar(openTerminal: openTerminal) // read-only: its terminal page has the shell and Resume (#4754)
        #endif
    }
}

private struct ChatFooterQueueStripView: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let session: Session?
    let queued: [String]
    let sending: [PendingMessage]
    let viewing: Subagent?

    var body: some View {
        QueueStrip(key: key, queued: queued, own: session?.ownQueuedCount ?? queued.count,
                   unconfirmed: session?.unconfirmedQueuedPositions ?? [], sending: sending,
                   photoMarks: model.chat(key).queuePhotoMarks,
                   sendsNow: session?.steersQueue == true, reorders: session?.reordersQueue == true,
                   edits: session?.canEditQueue == true,
                   canDeliverRelays: viewing == nil && model.canDeliverQueuedRelays(key),
                   persona: session?.assistant == true ? model.assistantShownName : nil,
                   agentName: session?.agentLabel ?? "Claude")
    }
}

private struct ChatFooterComposerView: View {
    @Environment(\.shellChat) private var shellChat
    let usesShellComposer: Bool
    let layout: ChatLayout
    let viewing: Subagent?
    let inSpace: Bool
    let footerRoom: FooterRoom
    @Binding var mentionOpen: Bool
    let composer: () -> Composer

    var body: some View {
        composer()
            // The shell's expanding field stays in the page's layout graph; so does BeautifulUI's prompt bar,
            // whose menus hang above it: an island's hosting view takes no touches outside its bounds.
            .layoutIsland(enabled: !usesShellComposer && StyleSpec.current.components != .beautiful)
            .environment(\.phoneChatComposer, layout.reading && shellChat && viewing == nil && !inSpace)
            // The page's height for the @ list, which takes at most 40% of it (the object, read only by the open list).
            .environment(\.mentionRoom, footerRoom)
            .onPreferenceChange(MentionMenuOpen.self) { open in
                guard open != mentionOpen else { return }
                withAnimation(Theme.Motion.standard) { mentionOpen = open }
            }
    }
}

extension ChatView {
    /// A released choice may not be in the two-turn tail yet. Load contiguous, folded pages only on that choice.
    func buildFooter() -> some View {
        ChatFooterStack(
            backgroundActivity: backgroundActivity,
            viewedAgent: { viewedAgent },
            viewingHistory: { editBranches.viewingHistory },
            session: { session },
            floatsComposer: floatsComposer,
            leaveSubagent: {
                if let host { host.leave() } else { view(nil) }
            },
            returnToCurrentHistory: {
                invalidateScrollWork()
                editBranches.returnToCurrent()
            },
            activeFooter: { currentSession in
                buildActiveFooter(currentSession: currentSession)
            }
        )
    }

    @inline(never) private func buildActiveFooter(currentSession: Session?) -> some View {
        let currentPending = pendingCards
        let currentDockCards: [DockCard] = (style == .assistant && viewing == nil) ? currentPending.map {
            DockCard(interaction: $0.interaction, enabled: $0.enabled, localOnly: $0.localOnly, blocked: $0.blocked, from: $0.from)
        } : []
        let openModel = openAssistantModel
        #if os(iOS)
        return ChatActiveFooterStack(
            session: currentSession,
            isRegularWidth: horizontalSizeClass == .regular,
            key: key,
            style: style,
            pane: pane,
            status: status,
            viewing: viewing,
            usesShellComposer: usesShellComposer,
            layout: layout,
            floatsComposer: floatsComposer,
            composerTyping: composerTyping,
            duoLandscapeBottomClearance: duoLandscapeBottomClearance,
            footerRoom: footerRoom,
            cardSources: cardSources,
            dock: dock,
            itemManager: itemManager,
            computerActivity: computerActivity,
            cardsDocked: cardsDocked,
            pendingCards: currentPending,
            dockCards: currentDockCards,
            nextNeedsYouSession: nextNeedsYouSession,
            pendingStrip: pendingPlacement.strip,
            footerPlan: footerPlan,
            showsFooterModeBar: showsFooterModeBar(),
            canAutoResumeStopped: canAutoResumeStopped(),
            store: store,
            missingSessionReason: currentSession == nil ? model.missingSessionReason(key) : nil,
            composer: { composerField(openAssistantModel: openModel) },
            mentionOpen: $mentionOpen,
            offeredNext: $offeredNext,
            planOpen: $planOpen,
            takeoverCoordinator: takeoverCoordinator,
            findCardSources: findCardSources,
            openNext: openNext,
            requestMode: requestMode,
            openTerminal: openTerminal,
            resumeHere: resumeHere,
            adoptSession: { adopted in
                model.adopt(adopted)
                switchTo(adopted.key)
            },
            dismissPendingRecap: {
                if let recap = pendingRecap { dismissRecap(recap) }
            },
            sourceReason: { s, reason in footerSourceReason(s, reason) }
        )
        #else
        return ChatActiveFooterStack(
            session: currentSession,
            isRegularWidth: false,
            key: key,
            style: style,
            pane: pane,
            status: status,
            viewing: viewing,
            usesShellComposer: usesShellComposer,
            layout: layout,
            floatsComposer: floatsComposer,
            composerTyping: composerTyping,
            duoLandscapeBottomClearance: duoLandscapeBottomClearance,
            footerRoom: footerRoom,
            cardSources: cardSources,
            dock: dock,
            itemManager: itemManager,
            computerActivity: computerActivity,
            cardsDocked: cardsDocked,
            pendingCards: currentPending,
            dockCards: currentDockCards,
            nextNeedsYouSession: nextNeedsYouSession,
            pendingStrip: pendingPlacement.strip,
            footerPlan: footerPlan,
            showsFooterModeBar: showsFooterModeBar(),
            canAutoResumeStopped: canAutoResumeStopped(),
            store: store,
            missingSessionReason: currentSession == nil ? model.missingSessionReason(key) : nil,
            composer: { composerField(openAssistantModel: openModel) },
            mentionOpen: $mentionOpen,
            offeredNext: $offeredNext,
            planOpen: $planOpen,
            findCardSources: findCardSources,
            openNext: openNext,
            requestMode: requestMode,
            openTerminal: openTerminal,
            resumeHere: resumeHere,
            adoptSession: { adopted in
                model.adopt(adopted)
                switchTo(adopted.key)
            },
            dismissPendingRecap: {
                if let recap = pendingRecap { dismissRecap(recap) }
            },
            sourceReason: { s, reason in footerSourceReason(s, reason) }
        )
        #endif
    }

    var showsArchivedNotice: Bool { session?.isArchivedAgent == true }

    /// The conversation's own cards as the assistant's pager takes them (#12831).
    var dockCards: [DockCard] {
        pendingCards.map { DockCard(interaction: $0.interaction, enabled: $0.enabled, localOnly: $0.localOnly, blocked: $0.blocked, from: $0.from) }
    }

    /// The assistant's pager holds the conversation's own cards (#12831): the stack under the entries is only an Agent's.
    var cardsDocked: Bool {
        ConversationEssentialControls.decisionHost(
            hasPendingDecisions: true,
            viewingHistory: viewing != nil,
            isAssistant: style == .assistant
        ) == .assistant
    }

    /// The agent's pending cards, and in DEBUG the sample ones the screenshot switches add (`-showSampleQuestion YES`…).
    var pendingCards: [PendingCards.Card] {
        let parentPage = style == .dev && host == nil
        var cards = model.interactions(for: key).compactMap { ix -> PendingCards.Card? in
            // A stopped Agent's work card stays open for putting it off or dismissing it, which send the Agent nothing (#6839).
            let answerable = model.canAnswer(ix)
            let localOnly = !answerable && ix.isManagerWork
            let blocked = answerable ? nil : model.answerBlock(ix)
            let enabled = answerable || localOnly || blocked == nil
            // A side session's card (#7944), here by its `folded_under` as every folded child's: "From Side Session ·
            // <title>", and not while that side's own page is the one shown, which has it.
            if parentPage, ix.sessionKey != key, let side = model.sideChat(of: ix) {
                guard side != sideUI.shown else { return nil }
                return PendingCards.Card(
                    interaction: ix, enabled: enabled, localOnly: localOnly, blocked: blocked,
                    from: Self.sideCardSource(side, ix, model))
            }
            if style == .assistant, ix.sessionKey != key,
               ix.isConversationReplyFallback || model.session(ix.sessionKey)?.assistant == true {
                return PendingCards.Card(
                    interaction: ix, enabled: enabled, localOnly: localOnly, blocked: blocked,
                    from: Self.conversationCardSource(ix, model))
            }
            return PendingCards.Card(interaction: ix, enabled: enabled, localOnly: localOnly, blocked: blocked)
        }
        // A card answered in a terminal dialog of several questions stays, greyed, until the next one comes (#2970).
        if let move = model.screenMoves[key], !cards.contains(where: { $0.interaction.kind == .screen }) {
            cards.append(PendingCards.Card(interaction: move.card, enabled: false))
        }
        #if DEBUG
        let samples: [(String, (SessionKey) -> Interaction?)] = [
            ("showSampleQuestion", Interaction.sampleQuestion), ("showSampleScreen", Interaction.sampleScreen),
            ("showSamplePermission", Interaction.samplePermission), ("showSampleCodexApproval", Interaction.sampleCodexApproval),
            ("showSampleCodexQuestion", Interaction.sampleCodexQuestion),
            ("showSampleMarkdownPermission", Interaction.sampleMarkdownPermission), ("showSampleRawScreen", Interaction.sampleRawScreen),
        ]
        for (flag, sample) in samples where UserDefaults.standard.bool(forKey: flag) {
            if let ix = sample(key) { cards.append(PendingCards.Card(interaction: ix, enabled: true)) }
        }
        // `-showSampleStoppedWork YES`: a manager work card on an Agent that has stopped (#6839).
        if UserDefaults.standard.bool(forKey: "showSampleStoppedWork"), let ix = Interaction.sampleStoppedWork(key) {
            cards.append(PendingCards.Card(interaction: ix, enabled: true, localOnly: true))
        }
        // `-showVoiceSample asking|approval|plan_feedback`: the card the voice asks about or points to.
        cards += (model.voice?.sampleCards(key) ?? []).map { PendingCards.Card(interaction: $0, enabled: true) }
        // `-showSideSessions …`: the sample side's question, in its own chat and in its parent's.
        if let parent = model.sideParent(of: key), let ix = SideSessionSamples.card(for: key, parent: parent) {
            cards.append(PendingCards.Card(interaction: ix, enabled: true))
        }
        for row in sides.rows where row.key != sideUI.shown {
            if let ix = SideSessionSamples.card(for: row.key, parent: key) {
                cards.append(PendingCards.Card(interaction: ix, enabled: true, from: Self.sideCardSource(row.key, ix, model)))
            }
        }
        #endif
        return cards
    }

    /// "From Side Session · <its title>": the line a side session's card carries in its parent's chat (#7944).
    static func sideCardSource(_ side: SessionKey, _ ix: Interaction, _ model: AppModel) -> String {
        let title = model.session(side)?.displayTitle ?? ix.sessionTitle ?? ""
        return String(localized: "From Side Session · \(title)")
    }

    /// "From conversation “<title>”": the line a cross-conversation card carries when folded under Main.
    static func conversationCardSource(_ ix: Interaction, _ model: AppModel) -> String? {
        let title = (model.session(ix.sessionKey)?.displayTitle ?? ix.sessionTitle ?? "")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        guard !title.isEmpty else { return nil }
        return String(localized: "From conversation “\(title)” [Message Source]")
    }

    /// The conversation the post-resolution entry points at: another one, still needing you, not muted or quiet (#4348).
    /// `pendingCards.isEmpty` is the display-side half of "a new card takes the entry back": it is evaluated on every
    /// render, so a card that arrives while mainFooter is removed (viewing a subagent transcript) still hides the strip
    /// when the footer comes back — the onChange observer is not attached then to clear offeredNext.
    var nextNeedsYouSession: Session? {
        guard pendingCards.isEmpty, let k = offeredNext, k != key, let s = model.session(k), s.state == .needsYou,
              !model.isMuted(s), !model.isQuiet(s) else { return nil }
        return s
    }

    /// Opens it: another agent in place (like the sibling menu), anything else through the model.
    func openNext(_ s: Session) {
        offeredNext = nil
        if style == .dev, !s.assistant { switchTo(s.key) } else { Haptics.tap(); model.open(s.key) }
    }

    /// Keep the pill and its backdrop in sync when the plan row scrolls into view or a question arrives.
    var footerPlan: ChatPlan? {
        guard viewing == nil, let plan = latestPlan, visiblePlanCallID != plan.callID,
              pendingCards.isEmpty || !ScreenStepsLogic.enabled else { return nil }
        return plan
    }

    @inline(never) func showsFooterModeBar() -> Bool {
        guard viewing == nil, !usesShellComposer else { return false }
        guard let s = session else { return false }
        if s.canSend {
            #if canImport(PersonaAgentSwitch)
            let canSwitchBar = AgentSwitchAdapter.isEligible(s, hubFeatures: model.features(key.group))
            #else
            let canSwitchBar = false
            #endif
            return s.canChangeModes || s.setsEffortOnly || canSwitchBar
        }
        return model.canEditStoppedClaudeModes(s, readOnly: backgroundActivity || editBranches.viewingHistory)
    }

    @inline(never) func canAutoResumeStopped() -> Bool {
        #if os(iOS)
        return model.canAutoResumeStoppedAgent(key, readOnly: viewing != nil || backgroundActivity || editBranches.viewingHistory)
        #else
        return false
        #endif
    }

    @inline(never) func composerField(openAssistantModel: (() -> Void)?) -> Composer {
        var composer = Composer(key: key, status: status, placeholder: style == .assistant ? String(localized: "Ask \(model.assistantShownName)…") : String(localized: "Message \(session?.agentLabel ?? "Claude") [Chat View c6f021]"),
                                covered: link != nil, assistantChrome: style == .assistant && viewing == nil, itemManager: itemManager,
                                onCleared: { switchTo($0) }, onOpenSession: { switchTo($0) }, onFocus: { focused in
                                    if composerFocus.typing != focused { composerFocus.typing = focused }
                                    #if os(iOS)
                                    if !focused { settleCompactFloatingIfIdle() }
                                    #endif
                                }, pickMode: { requestMode($0) },
                                openAssistantModel: openAssistantModel, pickAgyAccount: { account in
                                    exhaustedAccount = account
                                    showAssistantModel = true
                                })
        #if os(iOS)
        composer.floatingController = compactFloatingActive ? floatingChrome : nil
        #endif
        return composer
    }
}
