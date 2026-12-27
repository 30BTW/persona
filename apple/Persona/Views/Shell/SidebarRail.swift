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
    let state: UnifiedSidebar
    let expand: () -> Void
    @State private var showQuotaPopover = false

    var body: some View {
        VStack(spacing: Theme.Space.s) {
            // Top: Expand sidebar + Search + New Chat (matches Web SidebarRail.tsx top cluster).
            railButton(symbol: Theme.Icon.sidebar, label: String(localized: "Show Sidebar"),
                       id: "leading-rail-expand", action: expand)
            railButton(symbol: Theme.Icon.search, label: String(localized: "Search"),
                       id: "leading-rail-search") {
                state.ui.fullSearch = true
            }
            railButton(symbol: Theme.Icon.compose, label: String(localized: "New Chat [Quick Actions ea4b29]"),
                       id: "leading-rail-new") {
                router?.show(.newConversation)
            }

            Divider()
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Space.xxs)

            // Primary places with colored icons and live waiting/unread counts.
            ForEach(SidebarRailPlace.leadingShown) { place in
                placeButton(place)
            }

            Spacer(minLength: Theme.Space.s)

            // Bottom: Quota/Resources popover + Settings (matches Web SidebarRail footer).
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
            railButton(symbol: Theme.Icon.settings, label: String(localized: "Settings"),
                       id: "leading-rail-settings") {
                model.selectedTab = .settings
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
        case .main: state.atRoot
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
            if let main = model.assistantMain { model.assistantCurrent = main }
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
#endif
