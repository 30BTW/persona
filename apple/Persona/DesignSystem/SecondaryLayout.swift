import PersonaModuleAPI
import PersonaWire
import SwiftUI

/// A surface reads only its own region from the paired Hub that provides its content.
struct SecondaryLayout<Action: SecondaryPlacementAction> {
    private let projection: UIPlacementProjection?

    init(_ link: HubLink?) {
        projection = link?.uiPlacementProjection(in: Action.region.id)
    }

    func choice(_ action: Action) -> UIPlacementVisibility? {
        projection?.deviceVisibility(of: action.id)
    }

    var hasPinned: Bool { projection?.pinnedDeviceEntries.isEmpty == false }

    func shows(_ action: Action, at location: UIPlacementVisibility = .pinned,
               native: UIPlacementVisibility = .pinned) -> Bool {
        action.visibility(in: projection, native: native) == location
    }

    /// Menu-only actions have no separate pinned slot: any non-hidden placement keeps them in the menu.
    func isVisible(_ action: Action, native: UIPlacementVisibility = .more) -> Bool {
        action.visibility(in: projection, native: native) != .hidden
    }
}

/// Sidebar conversation row menu placement reader (`core/navigation.sidebar-conversation-menu`).
struct ConversationMenuLayout {
    private let projection: UIPlacementProjection?

    init(_ link: HubLink?) {
        projection = link?.uiPlacementProjection(in: ConversationMenuPlacement.region.id)
    }

    /// `available` preserves the host's existing state/permission gate; placement only hides after it passes.
    func shows(_ action: ConversationMenuPlacement, available: Bool = true) -> Bool {
        action.isShown(in: projection, available: available)
    }

    /// Placement-only visibility for menu rows whose host conditions are gated separately.
    func isVisible(_ action: ConversationMenuPlacement) -> Bool {
        action.shows(in: projection)
    }
}

struct LayoutMore<Content: View>: View {
    @ViewBuilder var content: () -> Content

    var body: some View {
        Menu(content: content) {
            ThemedIcon(Theme.Icon.moreMenu)
        }
        .accessibilityLabel(Text("More Actions"))
    }
}

extension EnvironmentValues {
    @Entry var inboxQuotePlacement: UIPlacementVisibility? = nil
}
