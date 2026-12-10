import PersonaWire

/// The controls the Apple conversation header can take from the placement contract. Module views and
/// protected host actions still come from their existing registrations and controllers.
public enum ConversationHeaderPlacement: String, CaseIterable, Sendable {
    case terminal = "core/conversation.terminal"

    public static let region = UIPlacementRegion(
        id: UIPlacementRegionID("core/conversation.header"),
        entries: Set(allCases.map(\.id))
    )

    public var id: UIPlacementID { UIPlacementID(rawValue) }

    /// This slot controls whether its optional action is offered. Each host owns its native position and label.
    public func shows(in projection: UIPlacementProjection?) -> Bool {
        projection?.entries.first { $0.id == id }?.visibility != .hidden
    }

    public func visibility(in projection: UIPlacementProjection?, on scope: AppleUIPlacementScope) -> UIPlacementVisibility {
        projection?.entries.first { $0.id == id }?.visibility ?? defaultVisibility(on: scope)
    }

    public func defaultVisibility(on scope: AppleUIPlacementScope) -> UIPlacementVisibility {
        scope == .mac ? .pinned : .more
    }
}
