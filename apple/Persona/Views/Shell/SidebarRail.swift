import SwiftUI
import PersonaWire

extension EnvironmentValues {
    /// True while `DuoLeadingIconRail` is visible beside the detail pane (Duo expanded portrait / collapsed regular
    /// width), so pages do not draw a duplicate Show Sidebar toolbar button.
    @Entry var leadingIconRailShown = false
}

#if os(iOS)
/// Minimal 56 pt collapsed leading sidebar rail for unfolded iPhone Duo and collapsed regular width on iPad.
/// Shows only the top Expand Sidebar button (`leading-rail-expand`) by default so the collapsed edge stays clean
/// and unobstructed while leaving >= 610 pt for the detail pane on Duo expanded portrait (669 pt wide).
struct DuoLeadingIconRail: View {
    let expand: () -> Void

    var body: some View {
        VStack(spacing: Theme.Space.flush) {
            Button {
                Haptics.tap()
                expand()
            } label: {
                ThemedIcon(Theme.Icon.sidebar)
                    .font(Theme.Font.heading)
                    .foregroundStyle(Color.primary)
                    .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(String(localized: "Show Sidebar"))
            .accessibilityShowsLargeContentViewer {
                Label(String(localized: "Show Sidebar"), systemImage: Theme.Icon.sidebar)
            }
            .accessibilityIdentifier("leading-rail-expand")

            Spacer(minLength: Theme.Space.flush)
        }
        .padding(.top, Theme.Space.xs)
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
