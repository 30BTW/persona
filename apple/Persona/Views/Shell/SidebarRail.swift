import SwiftUI
import PersonaWire

/// A place in the Sidebar layout's collapsed leading icon rail on unfolded iPhone Duo / iPad (`DuoLeadingIconRail`).
nonisolated enum SidebarRailPlace: String, CaseIterable, Identifiable, Sendable {
    case main, inbox, todos, knowledge, agents

    /// Places shown in the leading collapsed icon rail on Duo expanded portrait (951 pt tall) and collapsed regular width.
    static let leadingShown: [SidebarRailPlace] = [.main, .inbox, .todos, .knowledge, .agents]

    var id: String { rawValue }

    var title: String {
        switch self {
        case .main: String(localized: "Main Chat")
        case .inbox: String(localized: "Inbox")
        case .todos: String(localized: "Tasks [Tasks Kernel]")
        case .knowledge: String(localized: "Knowledge")
        case .agents: String(localized: "Agents")
        }
    }

    var symbol: String {
        switch self {
        case .main: Theme.Icon.home
        case .inbox: Theme.Icon.inbox
        case .todos: Theme.Icon.goal
        case .knowledge: Theme.Icon.knowledge
        case .agents: Theme.Icon.agents
        }
    }

    /// Accent hue matching `AssistantSidebar` and Web's `BUILTIN_PAGE_COLORS`.
    @MainActor var tint: Color {
        switch self {
        case .main: Theme.accent
        case .inbox: Theme.Hue.blue
        case .todos: Theme.Hue.purple
        case .knowledge: Theme.Hue.teal
        case .agents: Theme.Hue.indigo
        }
    }
}

extension EnvironmentValues {
    /// True while `DuoLeadingIconRail` is visible beside the detail pane (Duo expanded portrait / collapsed regular
    /// width), so pages do not draw a duplicate Show Sidebar toolbar button.
    @Entry var leadingIconRailShown = false
}

#if os(iOS)
/// Web-aligned 56 pt collapsed leading icon rail for Duo expanded portrait and collapsed regular width. Keeps 1-tap
/// navigation, waiting counts, Search, New Chat, Quota status and Settings visible while leaving ≥ 610 pt for the
/// detail pane on Duo expanded portrait (669 pt wide).
struct DuoLeadingIconRail: View {
    @Environment(AppModel.self) private var model
    @Environment(\.padRouter) private var router
    @Environment(\.duoTrailingActionRailShown) private var trailingActionRailShown
    let state: UnifiedSidebar
    let expand: () -> Void
    @State private var showQuotaPopover = false

    var body: some View {
        VStack(spacing: Theme.Space.s) {
            // Top: Expand sidebar, plus Search + New Chat when the trailing edge rail is not active.
            railButton(symbol: Theme.Icon.sidebar, label: String(localized: "Show Sidebar"),
                       id: "leading-rail-expand", action: expand)
            if !trailingActionRailShown {
                railButton(symbol: Theme.Icon.search, label: String(localized: "Search"),
                           id: "leading-rail-search") {
                    state.ui.fullSearch = true
                }
                railButton(symbol: Theme.Icon.compose, label: String(localized: "New Chat [Quick Actions ea4b29]"),
                           id: "leading-rail-new") {
                    router?.show(.newConversation)
                }
            }

            Divider()
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Space.xxs)

            // Primary places with colored icons and live waiting/unread counts.
            ForEach(SidebarRailPlace.leadingShown) { place in
                placeButton(place)
            }

            Spacer(minLength: Theme.Space.s)

            // Bottom: Quota/Resources popover, plus Settings when the trailing edge rail is not active.
            railButton(symbol: Theme.Icon.machines, label: String(localized: "Resources"),
                       tint: quotaTint, id: "leading-rail-resources") {
                showQuotaPopover = true
            }
            .popover(isPresented: $showQuotaPopover) {
                UsagePopoverSheet { router?.show(.machines) }
                    .frame(minWidth: Theme.Size.box380, idealWidth: Theme.Size.box380,
                           minHeight: Theme.Size.box380, idealHeight: Theme.Size.readable)
                    .presentationSizing(.form)
            }
            if !trailingActionRailShown {
                railButton(symbol: Theme.Icon.settings, label: String(localized: "Settings"),
                           id: "leading-rail-settings") {
                    model.selectedTab = .settings
                }
            }
        }
        .padding(.top, Theme.Space.s)
        .padding(.bottom, Theme.Space.m)
        .frame(width: Theme.Shell.tabBarItemWidth)
        .frame(maxHeight: .infinity)
        .background { UnifiedSidebar.columnColor.ignoresSafeArea() }
        .overlay(alignment: .trailing) {
            Rectangle()
                .fill(Theme.cardStroke)
                .frame(width: Theme.Size.hairline)
                .ignoresSafeArea()
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("duo-leading-icon-rail")
    }

    private var quotaTint: Color {
        let attention = UsageWindows.live(UsageWindowsStore.shared.accounts).filter(UsageWindows.needsAttention)
        if let first = UsageWindows.top(attention).first {
            switch UsageWindows.tone(first) {
            case .danger: return Theme.Hue.red
            case .caution: return Theme.Hue.amber
            case .calm: return Theme.Hue.indigo
            }
        }
        return Theme.Hue.indigo
    }

    private func railButton(symbol: String, label: String, tint: Color = .primary, id: String,
                            action: @escaping () -> Void) -> some View {
        Button {
            Haptics.tap()
            action()
        } label: {
            ThemedIcon(symbol)
                .font(Theme.Font.heading)
                .foregroundStyle(tint)
                .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(label)
        .accessibilityShowsLargeContentViewer { Label(label, systemImage: symbol) }
        .accessibilityIdentifier(id)
    }

    private func placeButton(_ place: SidebarRailPlace) -> some View {
        let selected = isSelected(place)
        return Button {
            if !selected { Haptics.tap() }
            pick(place)
        } label: {
            ThemedIcon(place.symbol)
                .font(Theme.Font.heading)
                .foregroundStyle(selected ? Color.white : place.tint)
                .frame(width: Theme.Size.well, height: Theme.Size.well)
                .background { if selected { Circle().fill(Theme.accent) } }
                .overlay(alignment: .topTrailing) { badge(place) }
                .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(place.title)
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityShowsLargeContentViewer { Label(place.title, systemImage: place.symbol) }
        .accessibilityIdentifier("leading-rail-\(place.rawValue)")
    }

    private func isSelected(_ place: SidebarRailPlace) -> Bool {
        switch place {
        case .main: state.atRoot && model.assistantMain != nil && model.assistantCurrent == model.assistantMain
        case .inbox: state.shownPlace == .inbox
        case .todos: state.shownPlace == .todos
        case .knowledge: state.shownPlace == .knowledge
        case .agents: state.shownAgent != nil
        }
    }

    @ViewBuilder private func badge(_ place: SidebarRailPlace) -> some View {
        let count: Int? = switch place {
        case .main: model.badges.assistant
        case .inbox: InboxStore.shared.unreadCount
        case .todos: model.todoNavigationCount
        case .knowledge: nil
        case .agents: model.agentsWaiting
        }
        if let count, count > 0 {
            TabBarCount(count: count)
                .tabBarBadgeSpot()
                .allowsHitTesting(false)
        }
    }

    private func pick(_ place: SidebarRailPlace) {
        switch place {
        case .main:
            if let main = model.assistantMain { model.pickAssistantConversation(main) }
            router?.show(.conversation)
        case .inbox: router?.show(.inbox)
        case .todos: router?.show(.todos)
        case .knowledge: router?.show(.knowledge)
        case .agents:
            expand()
            state.scrollToAgents?()
        }
    }
}

/// Device-local preference for moving New Chat, Search, and Settings from the left sidebar footer into the trailing
/// vertical edge rail on unfolded iPhone Duo landscape (#48627).
/// Off by default so unfolded Duo keeps the standard left sidebar footer unless the user opts in.
nonisolated enum DuoTrailingActionRailPrefs {
    static let enabledKey = "duo.trailingActionRail"
    static let enabledByDefault = false
}

/// Posture and preference gating plus geometry for `DuoTrailingActionRail` (#48627).
/// Active strictly when `isEnabled` is true (opt-in; off by default) on unfolded iPhone Duo in landscape Merged layout
/// (`SidebarRoot`, `unified.part == .whole`) where iOS reserves the trailing vertical edge column under the clock and
/// battery ring. Returns `nil` when disabled or on unfolded Duo portrait (no vertical status-bar strip), folded Duo
/// outer display, compact iPhones, Separate (`RootTabs`) layout, iPad, macOS, and visionOS so those postures stay 100%
/// unchanged.
nonisolated enum DuoTrailingActionRailLayout {
    static func edge(
        isEnabled: Bool,
        isPhone: Bool,
        isRegularWidth: Bool,
        sideBarEdge: HorizontalEdge?,
        rootsSwap: Bool,
        sidebarPart: UnifiedSidebar.Part?
    ) -> HorizontalEdge? {
        guard isEnabled, isPhone, isRegularWidth, rootsSwap, sidebarPart == .whole, let sideBarEdge else { return nil }
        return sideBarEdge
    }

    static func isActive(
        isEnabled: Bool,
        isPhone: Bool,
        isRegularWidth: Bool,
        sideBarEdge: HorizontalEdge?,
        rootsSwap: Bool,
        sidebarPart: UnifiedSidebar.Part?
    ) -> Bool {
        edge(
            isEnabled: isEnabled,
            isPhone: isPhone,
            isRegularWidth: isRegularWidth,
            sideBarEdge: sideBarEdge,
            rootsSwap: rootsSwap,
            sidebarPart: sidebarPart
        ) != nil
    }

    /// Column width centered on the system status bar and vertical toolbar capsule (`TabSwitchLayout.sideColumn`).
    static func columnWidth(inset: CGFloat) -> CGFloat {
        TabSwitchLayout.sideColumn(inset: inset)
    }

    /// Distance from the physical screen edge to the rail column, matching `ShellSideRail`.
    static func outerEdgePadding(inset: CGFloat) -> CGFloat {
        max(0, inset - columnWidth(inset: inset))
    }

    /// Minimum top clearance below the status bar clock and battery ring on the inner Duo display.
    static func topClearance(windowWidth: CGFloat) -> CGFloat {
        TabSwitchLayout.systemBarTop(windowWidth: windowWidth)
    }

    /// Whether the left sidebar omits its bottom action footer (`New Chat` + `Search | Settings`) because
    /// `DuoTrailingActionRail` owns those entries in the trailing edge column.
    static func hidesSidebarFooter(isRegularColumn: Bool, trailingActionRailShown: Bool) -> Bool {
        isRegularColumn && trailingActionRailShown
    }
}

/// Vertical right-thumb edge rail hosting New Chat, Search, and Settings in unfolded iPhone Duo landscape's trailing
/// system column below the status bar clock/battery ring (#48627).
///
/// Positioned inside the system's 84 pt horizontal safe-area inset (using the same double-`GeometryReader` measurement as
/// `ShellSideRail`) so it never overlaps the chat transcript, top capsule bar, or bottom composer, and reports its top
/// edge to `SideColumn` so Agent chat system toolbar items (`sideBarItems`) stay clear above it.
struct DuoTrailingActionRail: View {
    private nonisolated static let columnSpace = "duo-trailing-action-rail.column"
    private static let sideColumnID = UUID()

    @Environment(AppModel.self) private var model
    @Environment(\.padRouter) private var router
    @Environment(\.sideColumn) private var sideColumn
    let edge: HorizontalEdge
    let state: UnifiedSidebar
    let bottomClearance: CGFloat

    var body: some View {
        let edgeSet: Edge.Set = edge == .trailing ? [.trailing, .bottom] : [.leading, .bottom]
        GeometryReader { inside in
            GeometryReader { whole in
                let inset = max(0, whole.size.width - inside.size.width)
                let column = DuoTrailingActionRailLayout.columnWidth(inset: inset)
                let outerPad = DuoTrailingActionRailLayout.outerEdgePadding(inset: inset)
                let topMin = DuoTrailingActionRailLayout.topClearance(windowWidth: whole.size.width)
                railStack
                    .dynamicTypeSize(Theme.Shell.switchTypeSize)
                    .onGeometryChange(for: CGFloat.self) { $0.frame(in: .named(Self.columnSpace)).minY } action: { top in
                        sideColumn?.report(Self.sideColumnID, top: top, windowWidth: whole.size.width)
                    }
                    .onDisappear { sideColumn?.report(Self.sideColumnID, top: nil, windowWidth: whole.size.width) }
                    .frame(width: column)
                    .padding(.top, topMin)
                    .padding(edge == .trailing ? .trailing : .leading, outerPad)
                    .padding(.bottom, bottomClearance)
                    .frame(maxWidth: .infinity, maxHeight: .infinity,
                           alignment: edge == .trailing ? .bottomTrailing : .bottomLeading)
            }
            .coordinateSpace(.named(Self.columnSpace))
            .ignoresSafeArea(.container, edges: edgeSet)
        }
    }

    private var railStack: some View {
        AssistantSidebar(
            current: nil,
            open: { _ in },
            openDirectionAgent: { _ in },
            newConversation: startNewConversation,
            openProfile: {},
            openRoutines: {},
            openKnowledge: {},
            openSettings: openSettings,
            drawer: nil,
            onOpenExtension: { router?.show(.extensionPage($0)) },
            shownAgentKey: state.shownAgent ?? state.directionAgent,
            part: .footer,
            footerAxis: .vertical,
            shared: state.ui
        )
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("duo-trailing-action-rail")
    }

    private func startNewConversation() {
        Haptics.tap()
        if state.part == .agents, model.selectedTabNow != .assistant { model.selectedTab = .assistant }
        router?.show(.newConversation)
    }

    private func openSettings() {
        Haptics.tap()
        model.shellSettings = true
    }
}
#endif
