import SwiftUI

/// Destination decoration style applied to routes registered by `AgentRouteDestinations`.
enum AgentRouteDestinationStyle {
    /// Plain destinations for the classic Assistant stack.
    case plain
    /// Shell destinations carrying inbox/Feishu environment closures.
    case shell(chat: ((InboxChatRoute) -> Void)?, openFeishu: ((FeishuRoute) -> Void)?)
    /// Split-detail pages inside the Agents stack (where `ChatView` owns its back control).
    case splitDetail
}

/// Unified `navigationDestination` registry shared across `ShellDestinations`, `AgentsDestinations`, and the classic
/// Assistant stack so every stack stays in sync on the 7 core cross-stack routes (`SessionKey`, `TodoDetailRoute`,
/// `MachineListRoute`, `MachineDetailRoute`, `MachineUsageMapRoute`, `TerminalsRoute`, `HomeTerminalRoute`).
struct AgentRouteDestinations: ViewModifier {
    @Binding var path: NavigationPath
    var enabled: Bool = true
    var style: AgentRouteDestinationStyle = .plain
    /// Registers `AssistantProfileRootRoute` and `AssistantProfileRoute` (classic Assistant stack).
    var includesAssistantProfile: Bool = false
    /// Registers Agents-catalog routes (`SpaceRoute`, `MachineRoute`, `ArchivedAgentsRoute`, `PersonalAgentsRoute`,
    /// `PersonalAgentSession`).
    var includesAgentsCatalog: Bool = false

    /// Canonical list of core cross-stack routes registered by every enabled `AgentRouteDestinations` instance.
    nonisolated static let coreRouteNames: [String] = [
        "SessionKey",
        "TodoDetailRoute",
        "MachineListRoute",
        "MachineDetailRoute",
        "MachineUsageMapRoute",
        "TerminalsRoute",
        "HomeTerminalRoute",
    ]

    func body(content: Content) -> some View {
        if enabled {
            content
                .modifier(CoreRoutes(path: $path, style: style))
                .modifier(AssistantProfileRoutes(enabled: includesAssistantProfile))
                .modifier(AgentsCatalogRoutes(path: $path, enabled: includesAgentsCatalog))
        } else {
            content
        }
    }

    private struct CoreRoutes: ViewModifier {
        @Binding var path: NavigationPath
        let style: AgentRouteDestinationStyle

        func body(content: Content) -> some View {
            content
                .navigationDestination(for: SessionKey.self) { key in
                    decorate(ChatView(key: key).id(key), ownsBack: true)
                }
                .navigationDestination(for: TodoDetailRoute.self) { r in
                    decorate(TodoDetailView(todoID: r.id, openDetail: { (route: TodoDetailRoute) in path.append(route) }))
                }
                .navigationDestination(for: MachineListRoute.self) { r in
                    decorate(MachinesView(initialSection: r.section))
                }
                .navigationDestination(for: MachineDetailRoute.self) { r in
                    decorate(MachineDetailView(ref: r.ref))
                }
                .navigationDestination(for: MachineUsageMapRoute.self) { r in
                    decorate(UsageMapView(route: r))
                }
                .navigationDestination(for: TerminalsRoute.self) { r in
                    decorate(TerminalsView(only: r.machine))
                }
                .navigationDestination(for: HomeTerminalRoute.self) { r in
                    decorate(HomeTerminalView(initialMachine: r.machine, initialTerminal: r.terminal))
                }
        }

        @ViewBuilder
        private func decorate<V: View>(_ view: V, ownsBack: Bool = false) -> some View {
            switch style {
            case .plain:
                view
            case .shell(let chat, let openFeishu):
                view.modifier(InboxDestinationEnvironment(chat: chat, openFeishu: openFeishu))
            case .splitDetail:
                view.splitDetailPage(ownsBack: ownsBack)
            }
        }
    }

    private struct AssistantProfileRoutes: ViewModifier {
        let enabled: Bool

        func body(content: Content) -> some View {
            if enabled {
                content
                    .navigationDestination(for: AssistantProfileRootRoute.self) { _ in AssistantProfileView() }
                    .navigationDestination(for: AssistantProfileRoute.self) { $0.destination }
            } else {
                content
            }
        }
    }

    private struct AgentsCatalogRoutes: ViewModifier {
        @Binding var path: NavigationPath
        let enabled: Bool

        func body(content: Content) -> some View {
            if enabled {
                content
                    .navigationDestination(for: SpaceRoute.self) { r in SpaceView(spaceKey: r.id).splitDetailPage() }
                    .navigationDestination(for: MachineRoute.self) { r in MachineSpacesView(ref: r.ref).splitDetailPage() }
                    .navigationDestination(for: ArchivedAgentsRoute.self) { _ in
                        ArchivedAgentsView(deps: .shared) { path.append($0) }.splitDetailPage()
                    }
                    .navigationDestination(for: PersonalAgentsRoute.self) { _ in PersonalAgentListView().splitDetailPage() }
                    .navigationDestination(for: PersonalAgentSession.self) { s in PersonalAgentSessionView(session: s).id(s.id).splitDetailPage() }
            } else {
                content
            }
        }
    }
}
